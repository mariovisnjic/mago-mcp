package tools

import (
	"strings"
	"testing"
)

// Task 154: task_start's only pre-write guard (task_start.go:63,
// `if task.WorktreePath != ""`) checks for an ALREADY-OPEN lane, not a
// CLOSED task — so a task abandoned before it ever got a lane sails straight
// through to StartLane, which (pre-fix) has no closed-task guard either. This
// pins the MCP-envelope half of the fix: task_start must map
// store.ErrTaskClosed to a "task-closed" refusal whose `next` names the
// reopen route (task_update status=pending first, deliberately — not
// status=in_progress, the phrasing the other four ErrTaskClosed mappings use,
// because those run on a task that already has a lane; StartLane is the
// FIRST writer, so "pending" is the honest "treat this as fresh" signal) —
// and, the direct regression for the brief's repro, a refused task_start must
// never flip status or open a lane.
//
// TestTaskStartRefusesClosedTask and TestTaskStartClosedTaskDoesNotFlipStatus
// are written RED against the pre-fix tool/store: today task_start silently
// succeeds and flips the abandoned task to in_progress. reuses
// newRepoHandlers/decodeEnv from repo_target_test.go (same package).

// TestTaskStartRefusesClosedTask: task_start on an abandoned task (no lane
// yet) must come back ok:false, reason:"task-closed", with next naming the
// task_update status=pending reopen route.
func TestTaskStartRefusesClosedTask(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	if _, err := h.store.CreateTask(ctx, "abandon me", "", "", "", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	abandoned := "abandoned"
	if _, err := h.store.UpdateTask(ctx, 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task: %v", err)
	}

	res, _, err := h.taskStart(ctx, nil, taskStartInput{TaskID: 1, RepoPath: t.TempDir()})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); ok {
		t.Fatalf("task_start on an abandoned task was NOT refused: %v", env)
	}
	if reason, _ := env["reason"].(string); reason != "task-closed" {
		t.Errorf("reason = %q, want task-closed", reason)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "task_update") || !strings.Contains(next, "pending") {
		t.Errorf("next = %q, want it to name the reopen route (task_update status=pending)", next)
	}
}

// TestTaskStartClosedTaskDoesNotFlipStatus is the direct regression test for
// the brief's repro: task_create -> task_update(status="abandoned") ->
// task_start must never silently resurrect the task. This is the test that
// would have caught the original bug.
func TestTaskStartClosedTaskDoesNotFlipStatus(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	if _, err := h.store.CreateTask(ctx, "abandon me", "", "", "", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	abandoned := "abandoned"
	if _, err := h.store.UpdateTask(ctx, 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task: %v", err)
	}

	if _, _, err := h.taskStart(ctx, nil, taskStartInput{TaskID: 1, RepoPath: t.TempDir()}); err != nil {
		t.Fatalf("tool returned a transport error: %v", err)
	}

	task, err := h.store.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Status != "abandoned" {
		t.Errorf("status after a refused task_start = %q, want abandoned unchanged — silent resurrection", task.Status)
	}
	if task.WorktreePath != "" {
		t.Errorf("worktree_path after a refused task_start = %q, want empty — no lane opened", task.WorktreePath)
	}
}

// TestTaskStartIdempotentBranchIgnoresClosedStatus is the non-regression
// check for the pre-existing idempotent branch (task_start.go:63): a task
// that ALREADY has an open lane never reaches StartLane at all — it hits the
// idempotent return and reports the existing lane, even if the task is now
// closed. This path is out of task 154's scope (it never writes), so it must
// keep succeeding unchanged; this test should already pass pre-fix.
func TestTaskStartIdempotentBranchIgnoresClosedStatus(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	repo := t.TempDir()
	if _, err := h.store.CreateTask(ctx, "already has a lane", "", "", "", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	if _, err := h.store.StartLane(ctx, 1, "mago/1-already-has-a-lane", "/tmp/wt/1", repo); err != nil {
		t.Fatalf("open lane: %v", err)
	}
	abandoned := "abandoned"
	if _, err := h.store.UpdateTask(ctx, 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task: %v", err)
	}

	res, _, err := h.taskStart(ctx, nil, taskStartInput{TaskID: 1, RepoPath: repo})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); !ok {
		t.Fatalf("task_start on a closed task that ALREADY has a lane must still hit the idempotent branch and succeed (out of task 154's scope): %v", env)
	}
	if wt, _ := env["worktree_path"].(string); wt != "/tmp/wt/1" {
		t.Errorf("worktree_path = %q, want the existing lane's /tmp/wt/1", wt)
	}
}
