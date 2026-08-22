package store

import (
	"context"
	"testing"
)

// Task 113: a task carries its TARGET repo from creation and can be tagged while
// still pending, stored in the EXISTING repo_path column, so /tasks shows its
// real project instead of "unassigned" before any lane exists. These pin the
// STORE layer: CreateTask writes repo_path at insert, UpdateTask sets it on an
// existing (pending) task, setting it does NOT flip LaneOpen, and StartLane
// accepts a task whose repo_path is already set (it confirms/overwrites the
// lane's repo, never conflicts). The tools layer owns validation/canonicalisation
// (tools/repo_target_test.go); the store stores the value verbatim.
//
// newRepoStore's body was byte-identical to newStore's (helpers_test.go), so
// these tests now call newStore directly, pairing it with a plain
// context.Background() the way newStore's own callers do.

// CreateTask stores the repo at insert, so a brand-new PENDING task already
// carries its target repo (criterion 1).
func TestCreateTaskStoresRepoAtInsert(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	const repo = "/home/mario/Code/Projects/go-torrent"
	task, err := st.CreateTask(ctx, "carries a repo", "", "", repo, "")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if task.RepoPath != repo {
		t.Errorf("new task repo_path = %q, want %q — the repo must be stored at insert", task.RepoPath, repo)
	}
	if task.Status != "pending" {
		t.Errorf("new task status = %q, want pending", task.Status)
	}
	// Read back through GetTask so we know it is DURABLE, not just echoed.
	got, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if got.RepoPath != repo {
		t.Errorf("persisted repo_path = %q, want %q", got.RepoPath, repo)
	}
}

// An empty repo at create stores the empty string — the same "unknown repo"
// value as before the feature (criterion 4: existing behavior untouched).
func TestCreateTaskEmptyRepoStaysEmpty(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	task, err := st.CreateTask(ctx, "no repo", "", "", "", "")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if task.RepoPath != "" {
		t.Errorf("repo_path = %q for a create with no repo, want empty", task.RepoPath)
	}
}

// UpdateTask sets repo_path on an existing pending task, so tasks created before
// this feature can be tagged (criterion 1). repo is nil-tri-state like the
// subject/status pointers: nil leaves it unchanged.
func TestUpdateTaskSetsRepo(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "tag me later", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	repo := "/home/mario/Code/Projects/mago-mcp"
	got, err := st.UpdateTask(ctx, 1, nil, nil, &repo, nil)
	if err != nil {
		t.Fatalf("update task: %v", err)
	}
	if got.RepoPath != repo {
		t.Errorf("updated repo_path = %q, want %q", got.RepoPath, repo)
	}
	// A nil repo leaves it unchanged: update the subject only, repo must survive.
	newSub := "renamed"
	got, err = st.UpdateTask(ctx, 1, &newSub, nil, nil, nil)
	if err != nil {
		t.Fatalf("update subject only: %v", err)
	}
	if got.RepoPath != repo {
		t.Errorf("repo_path = %q after a nil-repo update, want it unchanged (%q)", got.RepoPath, repo)
	}
}

// Setting a pending task's repo must NOT make it look like an open lane
// (criterion 2): LaneOpen requires in_progress + a worktree, and repo_path
// touches neither. The fixture-validity guard (repo_path actually stored) makes
// this the pending-WITH-repo case, not a vacuous pass.
func TestRepoSetPendingIsNotLaneOpen(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	const repo = "/home/mario/Code/Projects/go-torrent"
	task, err := st.CreateTask(ctx, "pending with a repo", "", "", repo, "")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if task.RepoPath == "" {
		t.Fatalf("fixture invalid: repo_path was not stored, so this is not the pending-WITH-repo case")
	}
	if task.Status != "pending" {
		t.Fatalf("fixture invalid: status = %q, want pending", task.Status)
	}
	if task.LaneOpen() {
		t.Error("a pending task with repo_path set reports LaneOpen()=true — repo must not leak into the lane-open predicate")
	}
}

// StartLane accepts a task whose repo_path is ALREADY set (criterion 3): it
// records/confirms the lane's repo, never conflicts or errors, and the task
// becomes an open lane only THEN.
func TestStartLaneAcceptsPresetRepo(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	const repo = "/home/mario/Code/Projects/go-torrent"
	if _, err := st.CreateTask(ctx, "preset then start", "", "", repo, ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	started, err := st.StartLane(ctx, 1, "mago/1-preset-then-start", "/tmp/wt/1", repo)
	if err != nil {
		t.Fatalf("start lane on a task with a preset repo: %v", err)
	}
	if started.RepoPath != repo {
		t.Errorf("repo_path after StartLane = %q, want %q (confirmed)", started.RepoPath, repo)
	}
	if !started.LaneOpen() {
		t.Error("after StartLane the task should be LaneOpen()")
	}
}
