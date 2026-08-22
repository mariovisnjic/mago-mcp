package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Task 154: StartLane (internal/store/store.go) is the one writer to the
// tasks table with no closed-task guard — AdvanceStage, reviewOpenTask (the
// review/drift/verify/consolidation family), OpenDispatch and AmendBrief all
// refuse ErrTaskClosed for a completed or abandoned task; StartLane instead
// runs an unconditional UPDATE that flips status back to 'in_progress' with
// no refusal. Reachable by valid input: task_create -> task_update(status=
// "abandoned") -> task_start silently resurrects the task, because
// task_start's only pre-write guard (WorktreePath != "") checks for an
// ALREADY-OPEN lane, not a closed task.
//
// These tests are written RED, against the pre-fix store: TestStartLaneRefusesClosedTask
// and TestLaneNeedsOpenTaskBackstop must fail until StartLane gains the same
// inline SELECT-status-then-gate idiom AdvanceStage/OpenDispatch/AmendBrief
// already use, and until a trigger backstops the write the way 0007's
// tasks_stage_needs_lane backstops the lane gate. TestStartLaneMissingTaskStillNotFound
// and TestStartLaneStillWorksOnOpenTask pin the happy paths that must stay
// green throughout.

// TestStartLaneRefusesClosedTask: a completed OR abandoned task refuses a new
// lane — StartLane must return ErrTaskClosed, exactly like the other four
// writers, instead of silently flipping status back to in_progress.
func TestStartLaneRefusesClosedTask(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	// Task 1: abandoned via the normal reopen-capable writer (UpdateTask) —
	// the exact repro path from the brief: task_create -> task_update(status=
	// "abandoned") -> task_start.
	if _, err := st.CreateTask(ctx, "abandon me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	abandoned := "abandoned"
	if _, err := st.UpdateTask(ctx, 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-abandon-me", "/tmp/wt/1", ""); !errors.Is(err, ErrTaskClosed) {
		t.Errorf("StartLane on an abandoned task: err = %v, want ErrTaskClosed", err)
	}
	// The write must not have landed: a refused StartLane must leave the task
	// exactly as it was — no silent resurrection, no lane opened.
	task, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Status != "abandoned" {
		t.Errorf("status after a refused StartLane = %q, want abandoned unchanged (silent resurrection)", task.Status)
	}
	if task.WorktreePath != "" {
		t.Errorf("worktree_path after a refused StartLane = %q, want empty (no lane opened)", task.WorktreePath)
	}

	// Task 2: completed, seeded directly via INSERT — an INSERT bypasses the
	// review/drift/verify completion triggers a real green->ship->complete walk
	// would otherwise have to satisfy first; this is fixture setup, not the
	// behavior under test (the design_migration_test.go seeded-completed-row
	// pattern, design_migration_test.go:67).
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO tasks (subject, status, stage) VALUES ('shipped', 'completed', 'green')`); err != nil {
		t.Fatalf("seed completed task: %v", err)
	}
	if _, err := st.StartLane(ctx, 2, "mago/2-shipped", "/tmp/wt/2", ""); !errors.Is(err, ErrTaskClosed) {
		t.Errorf("StartLane on a completed task: err = %v, want ErrTaskClosed", err)
	}
}

// TestStartLaneStillWorksOnOpenTask is the non-regression check: an ordinary
// pending task's StartLane call must keep working unchanged — the new guard
// must not false-positive on the happy path.
func TestStartLaneStillWorksOnOpenTask(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "start me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	task, err := st.StartLane(ctx, 1, "mago/1-start-me", "/tmp/wt/1", "")
	if err != nil {
		t.Fatalf("StartLane on a pending task should succeed: %v", err)
	}
	if task.Status != "in_progress" {
		t.Errorf("status after StartLane = %q, want in_progress", task.Status)
	}
	if task.WorktreePath != "/tmp/wt/1" {
		t.Errorf("worktree_path = %q, want /tmp/wt/1", task.WorktreePath)
	}
}

// TestStartLaneMissingTaskStillNotFound pins that ErrNotFound survives the
// planned SELECT-first refactor (existence will move from a post-UPDATE
// RowsAffected check to the new pre-UPDATE SELECT, same observable error).
func TestStartLaneMissingTaskStillNotFound(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.StartLane(ctx, 999, "mago/999-x", "/tmp/wt/999", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("StartLane on a missing task: err = %v, want ErrNotFound", err)
	}
}

// TestLaneNeedsOpenTaskBackstop is the white-box trigger test, mirroring
// lane_gate_test.go's TestStageMoveNeedsLaneBackstop: the trigger is a
// backstop BEHIND StartLane's own check, so prove the database refuses a
// direct worktree_path write on a closed task even bypassing the Go layer —
// and that the same raw write passes once the task is reopened.
func TestLaneNeedsOpenTaskBackstop(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "gate me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	abandoned := "abandoned"
	if _, err := st.UpdateTask(ctx, 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task: %v", err)
	}

	_, err = st.db.ExecContext(ctx, `UPDATE tasks SET worktree_path = '/tmp/x' WHERE id = 1`)
	if err == nil || !strings.Contains(err.Error(), "closed-task gate") {
		t.Fatalf("direct worktree_path write on a closed task: err = %v, want the closed-task gate refusal", err)
	}

	// Reopen via the deliberate route (task_update status=pending); the same
	// raw write must now pass the trigger.
	pending := "pending"
	if _, err := st.UpdateTask(ctx, 1, nil, &pending, nil, nil); err != nil {
		t.Fatalf("reopen task: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET worktree_path = '/tmp/x' WHERE id = 1`); err != nil {
		t.Fatalf("direct worktree_path write on a reopened task should pass the trigger: %v", err)
	}
}
