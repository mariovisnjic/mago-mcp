package store

import (
	"context"
	"strings"
	"testing"
)

// White-box backstops for task 19: the round is derived at the write, never
// trusted from the caller. A closed round's satisfied state must not be
// replayable by straight SQL — the exact bypass task 16's review found: a
// revise-closed round 1 still has reports, a watermark-matching
// consolidation, and a drift pass at the unchanged head, so a raw round-1
// ship decision passed every older trigger and unlocked completion.

// revisedRound builds a task whose round 1 is fully satisfied and closed
// REVISE with no stage move since — the replayable state.
func revisedRound(t *testing.T) *Store {
	t.Helper()
	st := scopedGreenTask(t) // green + passing drift check
	ctx := context.Background()
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "one finding survives"); err != nil {
		t.Fatalf("record consolidation: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
		t.Fatalf("close revise: %v", err)
	}
	return st
}

func TestDecisionTriggerRefusesReplayedRound(t *testing.T) {
	st := revisedRound(t)
	ctx := context.Background()

	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	// A passing verify so the verify gate (0019) is satisfied and the
	// round-guard trigger is the one under test here.
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	// The replay: a raw round-1 ship over the already-closed round. Every
	// pre-0012 trigger is satisfied by round 1's leftovers; only deriving
	// the round at the write refuses it.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id) VALUES (1, 1, 'ship', 'replay', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "current round") {
		t.Fatalf("replayed round-1 decision: err = %v, want the current-round refusal", err)
	}
}

func TestConsolidationTriggerRefusesReplayedRound(t *testing.T) {
	st := revisedRound(t)
	ctx := context.Background()

	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	var reportsHead int64
	if err := st.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM review_reports WHERE task_id = 1`).Scan(&reportsHead); err != nil {
		t.Fatalf("reports head: %v", err)
	}
	// Same shape one seat earlier: a raw round-1 consolidation (correct head
	// and watermark, so 0009's own triggers pass) into the closed round.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id, reports_head) VALUES (1, 1, 'ship', 'replay', ?, ?)`,
		head, reportsHead)
	if err == nil || !strings.Contains(err.Error(), "current round") {
		t.Fatalf("replayed round-1 consolidation: err = %v, want the current-round refusal", err)
	}
}
