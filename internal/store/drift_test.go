package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// White-box on purpose (like TestReviewReportsUniqueBackstop): the drift gate
// trigger is a backstop BEHIND the app-level guard in RecordReview, so the
// only way to prove the database enforces it is to write past the app layer.
func TestReviewInsertNeedsDriftPassBackstop(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "gate me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-lane", "/tmp/lane-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	for _, stage := range []string{"design", "red", "green"} {
		if _, err := st.AdvanceStage(ctx, 1, stage, "evidence: "+stage); err != nil {
			t.Fatalf("advance %s: %v", stage, err)
		}
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}

	// Straight into the table with no drift pass on record: the trigger must
	// refuse what RecordReview would also have refused.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id) VALUES (1, 1, 'security', 'pass', 'r', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "drift") {
		t.Fatalf("insert without drift pass: err = %v, want the drift-gate refusal", err)
	}

	// With a passing drift check at the head, the same insert goes through.
	if _, err := st.RecordDrift(ctx, 1, "pass", "no drift"); err != nil {
		t.Fatalf("record drift pass: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id) VALUES (1, 1, 'security', 'pass', 'r', ?)`, head); err != nil {
		t.Fatalf("insert after drift pass should succeed: %v", err)
	}
}
