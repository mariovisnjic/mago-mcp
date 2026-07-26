package store

import (
	"context"
	"strings"
	"testing"
)

// White-box backstops for task 18 (the pattern of the other gate tests):
// the drift gate must hold for consolidations and decisions from straight
// SQL past the app layer, exactly as 0006 holds it for reports.

func TestConsolidationTriggerNeedsDriftPass(t *testing.T) {
	st := scopedGreenTask(t) // green + passing drift check
	ctx := context.Background()
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	// The re-run flips the operative verdict to fail before the seat runs.
	if _, err := st.RecordDrift(ctx, 1, "fail", "re-examination found drift"); err != nil {
		t.Fatalf("record drift fail: %v", err)
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	var reportsHead int64
	if err := st.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM review_reports WHERE task_id = 1`).Scan(&reportsHead); err != nil {
		t.Fatalf("reports head: %v", err)
	}

	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id, reports_head) VALUES (1, 1, 'ship', 'r', ?, ?)`,
		head, reportsHead)
	if err == nil || !strings.Contains(err.Error(), "drift") {
		t.Fatalf("consolidation over a drift fail: err = %v, want the drift-gate refusal", err)
	}
}

func TestDecisionTriggerNeedsDriftPass(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	// Consolidate legally (drift still passing), then fail the re-run — the
	// exact late-fail window the decision trigger must close.
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "clean"); err != nil {
		t.Fatalf("record consolidation: %v", err)
	}
	if _, err := st.RecordDrift(ctx, 1, "fail", "late drift fail"); err != nil {
		t.Fatalf("record drift fail: %v", err)
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}

	// A passing verify at the head so the verify gate (0019) is satisfied and
	// the DRIFT trigger is the one under test here.
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}

	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id) VALUES (1, 1, 'ship', 'ack', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "drift") {
		t.Fatalf("decision over a late drift fail: err = %v, want the drift-gate refusal", err)
	}
}
