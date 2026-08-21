package store

import (
	"context"
	"strings"
	"testing"
)

// White-box on purpose (the pattern of the other gate backstops): the
// consolidation triggers must hold from straight SQL past the app layer.

// TestConsolidationTriggerRefusesMissingReports: a consolidation may only
// land once every required checker reported at the current head — the
// review_consolidations_fresh_reports trigger makes the premature row
// unrepresentable.
func TestConsolidationTriggerRefusesMissingReports(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	// Assert on the trigger's own message — a missing-table error must not
	// pass for a refusal.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id) VALUES (1, 1, 'ship', 'premature', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "required checker") {
		t.Fatalf("consolidation without the round's reports should be refused by the trigger, got: %v", err)
	}
}

// TestDecisionTriggerNeedsConsolidation: a decision may only land once the
// round has a consolidation at the same head — the
// review_decisions_need_consolidation trigger backstops CloseReview.
func TestDecisionTriggerNeedsConsolidation(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}

	// A passing verify so the verify gate (0019) is satisfied and the
	// consolidation trigger is the one under test.
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}

	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', ?)`, head,
	); err == nil {
		t.Fatal("decision without a consolidation should be refused by the trigger")
	}

	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "all reports screened"); err != nil {
		t.Fatalf("consolidation over a satisfied roster should land: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', ?)`, head,
	); err != nil {
		t.Fatalf("decision over a consolidated round should pass the trigger: %v", err)
	}
}

// TestDecisionTriggerRefusesSupersededConsolidation: a report landing after
// the consolidation (same head — reachable via a reduced roster plus an
// extra report) voids it at the decision write, straight past the app layer.
func TestDecisionTriggerRefusesSupersededConsolidation(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	if _, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{}); err != nil {
		t.Fatalf("record small scope: %v", err)
	}
	for _, c := range []string{"security", "validity", "refuter"} {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "both clean"); err != nil {
		t.Fatalf("record consolidation: %v", err)
	}
	// The straggler that the synthesis never read.
	if _, _, err := st.RecordReview(ctx, 1, "coverage", "fail", "case X uncovered"); err != nil {
		t.Fatalf("record late coverage report: %v", err)
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}

	// A passing verify so the verify gate (0019) is satisfied and the
	// superseded-consolidation trigger is the one under test (it covers both
	// the refusal here and the success after re-consolidation — same head).
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id) VALUES (1, 1, 'ship', 'ack', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "consolidator") {
		t.Fatalf("decision over a superseded consolidation: err = %v, want the consolidator refusal", err)
	}

	// A fresh consolidation over the grown pile unlocks the decision again.
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "fail triaged"); err != nil {
		t.Fatalf("re-record consolidation: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id) VALUES (1, 1, 'ship', 'ack', ?)`, head,
	); err != nil {
		t.Fatalf("decision after re-consolidation should pass the trigger: %v", err)
	}
}

// TestConsolidationTriggerRefusesForgedWatermark: the watermark is computed,
// never trusted — an insert claiming a reports_head other than the actual
// MAX(review_reports.id) for the round at that head is unrepresentable.
func TestConsolidationTriggerRefusesForgedWatermark(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id, reports_head) VALUES (1, 1, 'ship', 'forged', ?, 999999)`, head)
	if err == nil || !strings.Contains(err.Error(), "consolidation gate") {
		t.Fatalf("forged watermark: err = %v, want the consolidation-gate refusal", err)
	}
}
