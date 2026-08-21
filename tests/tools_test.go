package tests

import (
	"strings"
	"testing"
)

func TestTaskCreateAndRead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	created := callEnvelope(t, cs, "task_create", map[string]any{"subject": "first task"})
	if created["ok"] != true {
		t.Fatalf("task_create not ok: %v", created)
	}
	// JSON numbers decode to float64.
	id, ok := created["task_id"].(float64)
	if !ok || id != 1 {
		t.Fatalf("task_create task_id = %v, want 1", created["task_id"])
	}

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": id})
	if read["ok"] != true {
		t.Fatalf("task_read not ok: %v", read)
	}
	if read["subject"] != "first task" {
		t.Errorf("subject = %v, want %q", read["subject"], "first task")
	}
	if read["status"] != "pending" {
		t.Errorf("status = %v, want %q", read["status"], "pending")
	}
}

func TestTaskCreateRejectsEmptySubject(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "   "})
	if env["ok"] != false {
		t.Fatalf("want ok=false for empty subject, got: %v", env)
	}
	if env["reason"] != "invalid-argument" {
		t.Errorf("reason = %v, want %q", env["reason"], "invalid-argument")
	}
}

func TestTaskReadNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 999})
	if env["ok"] != false {
		t.Fatalf("want ok=false for missing task, got: %v", env)
	}
	if env["reason"] != "not-found" {
		t.Errorf("reason = %v, want %q", env["reason"], "not-found")
	}
}

func TestTaskListEmptyThenPopulated(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	empty := callEnvelope(t, cs, "task_list", map[string]any{})
	if empty["count"].(float64) != 0 {
		t.Fatalf("fresh store count = %v, want 0", empty["count"])
	}

	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one"})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "two"})

	full := callEnvelope(t, cs, "task_list", map[string]any{})
	if full["count"].(float64) != 2 {
		t.Fatalf("count after 2 creates = %v, want 2", full["count"])
	}
	tasks := full["tasks"].([]any)
	if len(tasks) != 2 {
		t.Fatalf("len(tasks) = %d, want 2", len(tasks))
	}
}

func TestTaskListStatusFilter(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "stays pending"})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "gets started"})
	callEnvelope(t, cs, "task_update", map[string]any{"task_id": 2, "status": "in_progress"})

	inProgress := callEnvelope(t, cs, "task_list", map[string]any{"status": "in_progress"})
	if inProgress["count"].(float64) != 1 {
		t.Fatalf("in_progress count = %v, want 1", inProgress["count"])
	}
}

func TestTaskListRejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_list", map[string]any{"status": "bogus"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for bad status filter, got: %v", env)
	}
}

func TestTaskUpdateStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "finish me"})

	// Completion is gated on green plus a shipped review, so walk both first.
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "failing"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "passing"})
	reviewAndShip(t, cs, 1)

	upd := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if upd["ok"] != true {
		t.Fatalf("update not ok: %v", upd)
	}
	if upd["status"] != "completed" {
		t.Errorf("status after update = %v, want %q", upd["status"], "completed")
	}

	// Confirm it persisted via a fresh read.
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["status"] != "completed" {
		t.Errorf("read-back status = %v, want %q", read["status"], "completed")
	}
}

func TestTaskUpdateNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 999, "status": "completed"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("want not-found, got: %v", env)
	}
}

func TestTaskUpdateRejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "bogus"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for bad status, got: %v", env)
	}
}

func TestTaskUpdateRejectsNoFields(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument when no fields given, got: %v", env)
	}
}

func TestTaskStartOpensLane(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "Fix the thing"})

	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if env["ok"] != true {
		t.Fatalf("task_start not ok: %v", env)
	}
	if env["status"] != "in_progress" {
		t.Errorf("status = %v, want in_progress", env["status"])
	}
	branch, _ := env["branch"].(string)
	if !strings.HasPrefix(branch, "mago/1-") {
		t.Errorf("branch = %q, want prefix mago/1-", branch)
	}
	wt, _ := env["worktree_path"].(string)
	// Since task 20, lane artifacts lead with the task's obvious name.
	if !strings.Contains(wt, ".worktrees/1-") {
		t.Errorf("worktree_path = %q, want to contain .worktrees/1-<name>", wt)
	}
	if _, ok := env["worktree_add_command"].(string); !ok {
		t.Error("missing worktree_add_command")
	}
	if watch, _ := env["watch_command"].(string); !strings.Contains(watch, wt) {
		t.Errorf("watch_command %q should reference worktree_path %q", watch, wt)
	}
	if env["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("dashboard_url = %v, want %s/#lane-1", env["dashboard_url"], testDashURL)
	}
}

// TestTaskStartWithoutDashboard covers the degraded wiring: with no dashboard
// URL the envelope must omit the field rather than hand out a dead link.
func TestTaskStartWithoutDashboard(t *testing.T) {
	t.Parallel()
	cs := newTestClientDash(t, "")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "no dash"})
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	if env["ok"] != true {
		t.Fatalf("task_start not ok: %v", env)
	}
	if _, present := env["dashboard_url"]; present {
		t.Errorf("dashboard_url should be omitted without a dashboard, got %v", env["dashboard_url"])
	}
}

func TestTaskStartIdempotent(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "twice"})
	first := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	second := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if second["ok"] != true {
		t.Fatalf("second start not ok: %v", second)
	}
	if first["branch"] != second["branch"] {
		t.Errorf("branch changed on re-start: %v -> %v", first["branch"], second["branch"])
	}
}

func TestTaskStartNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 999, "repo_path": t.TempDir()})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("want not-found, got: %v", env)
	}
}

func TestTaskStartRejectsRelativeRepoPath(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": "relative/path"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for relative repo_path, got: %v", env)
	}
}

// TestTaskStartNextWarnsAboutBase pins the operator reminder: the fresh-lane
// `next` must name the base ref the worktree is cut from and warn that
// prerequisite work has to be committed to that ref first, or it won't be in
// the lane. It must use the actual base value, not a hardcoded "main".
func TestTaskStartNextWarnsAboutBase(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	// Default base (main).
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "default base"})
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	next, _ := env["next"].(string)
	if !strings.Contains(next, "main") {
		t.Errorf("next should name the base ref (main), got %q", next)
	}
	if !strings.Contains(next, "commit") {
		t.Errorf("next should remind to commit prerequisite work, got %q", next)
	}

	// Explicit non-default base must be named, not the literal "main".
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "custom base"})
	env2 := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 2, "repo_path": t.TempDir(), "base_ref": "develop"})
	next2, _ := env2["next"].(string)
	if !strings.Contains(next2, "develop") {
		t.Errorf("next should name the actual base ref (develop), got %q", next2)
	}
}

func TestLaneWatchBeforeStart(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "lane_watch", map[string]any{"task_id": 1})
	if env["ok"] != false || env["reason"] != "no-lane" {
		t.Fatalf("want no-lane before start, got: %v", env)
	}
}

func TestLaneWatchAfterStart(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	env := callEnvelope(t, cs, "lane_watch", map[string]any{"task_id": 1})
	if env["ok"] != true {
		t.Fatalf("lane_watch not ok: %v", env)
	}
	if _, ok := env["watch_command"].(string); !ok {
		t.Error("missing watch_command")
	}
	if env["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("dashboard_url = %v, want %s/#lane-1", env["dashboard_url"], testDashURL)
	}
}

// TestTaskListSurfacesLane pins that the lane fields are still available from
// task_list — behind `lane: true` since task 83. The row is lean by default
// (watch_command alone is a ~250-byte shell one-liner per row, and the full
// list was refused by the client for exceeding its token ceiling); the lean
// default itself is pinned by TestTaskListLeanByDefault.
func TestTaskListSurfacesLane(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})

	list := callEnvelope(t, cs, "task_list", map[string]any{"lane": true})
	first := list["tasks"].([]any)[0].(map[string]any)
	if _, ok := first["watch_command"].(string); !ok {
		t.Errorf("started task in list missing watch_command: %v", first)
	}
	if _, ok := first["branch"].(string); !ok {
		t.Errorf("started task in list missing branch: %v", first)
	}
	if first["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("started task in list dashboard_url = %v, want %s/#lane-1", first["dashboard_url"], testDashURL)
	}
}
