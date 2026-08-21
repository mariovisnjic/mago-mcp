package store

import (
	"context"
	"path/filepath"
	"testing"
)

// White-box on purpose: the UNIQUE(task_id, round, checker, stage_log_id)
// index is a backstop BEHIND the app-level duplicate check in RecordReview,
// so the only way to prove the database enforces it is to write past the app
// layer.
func TestReviewReportsUniqueBackstop(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "unique me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-lane", "/tmp/lane-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "design", "investigated"); err != nil {
		t.Fatalf("advance design: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "red", "failing"); err != nil {
		t.Fatalf("advance red: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "green", "passing"); err != nil {
		t.Fatalf("advance green: %v", err)
	}
	if _, err := st.RecordDrift(ctx, 1, "pass", "no drift"); err != nil {
		t.Fatalf("record drift: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "security", "pass", "no findings"); err != nil {
		t.Fatalf("record review: %v", err)
	}

	// Same task, round, checker, AND stage head — straight into the table.
	// (A different head is legal: that's a superseding re-report after code
	// moved; only a true duplicate must be refused by the schema.)
	var head int64
	if err := st.db.QueryRowContext(ctx,
		`SELECT stage_log_id FROM review_reports WHERE task_id = 1 AND checker = 'security'`).Scan(&head); err != nil {
		t.Fatalf("read pinned head: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id) VALUES (1, 1, 'security', 'pass', 'dup', ?)`, head,
	); err == nil {
		t.Fatal("duplicate (task, round, checker, stage head) insert should violate the UNIQUE backstop")
	}
}
