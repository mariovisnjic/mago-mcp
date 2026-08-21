package store

import (
	"context"
	"strings"
	"testing"
)

// White-box backstop for task 24 (the pattern of the other gate tests): the
// completion trigger must refuse a shipped task whose newest drift verdict
// at the current head is a fail, from straight SQL past the app layer.
func TestCompletionTriggerNeedsDriftPass(t *testing.T) {
	st := scopedGreenTask(t) // green + passing drift check
	ctx := context.Background()

	// A full, legitimate round: reports, consolidation, ship — all at the
	// unmoved head, drift still passing at close time.
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "clean"); err != nil {
		t.Fatalf("record consolidation: %v", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "all pass", RoundMeta{}); err != nil {
		t.Fatalf("close ship: %v", err)
	}

	// The post-ship drift fail — no stage move, so the ship stays current.
	if _, err := st.RecordDrift(ctx, 1, "fail", "post-ship re-examination"); err != nil {
		t.Fatalf("record post-ship drift fail: %v", err)
	}

	// Straight into the table: completion must be refused on the drift gate.
	_, err := st.db.ExecContext(ctx, `UPDATE tasks SET status = 'completed' WHERE id = 1`)
	if err == nil || !strings.Contains(err.Error(), "drift") {
		t.Fatalf("completion over a post-ship drift fail: err = %v, want the drift-gate refusal", err)
	}

	// A superseding drift pass unblocks it.
	if _, err := st.RecordDrift(ctx, 1, "pass", "re-examined, clean"); err != nil {
		t.Fatalf("record superseding drift pass: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET status = 'completed' WHERE id = 1`); err != nil {
		t.Fatalf("completion after a superseding drift pass should pass the trigger: %v", err)
	}
}
