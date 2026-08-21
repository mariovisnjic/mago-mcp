package tests

import (
	"testing"
)

// These tests close task 23's two gaps: task_update's reply must carry the
// name like every other task envelope, and the repeat (already-open)
// task_start and lane_watch name emissions — untested when task 20 shipped —
// get pinned. Written before the implementation, per the workflow.

func TestTaskUpdateCarriesName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "name": "envelope"})
	env := callEnvelope(t, cs, "task_update", map[string]any{
		"task_id": 1, "subject": "renamed subject"})
	if env["ok"] != true {
		t.Fatalf("task_update not ok: %v", env)
	}
	if env["name"] != "envelope" {
		t.Errorf("task_update reply should carry the name, got %v", env["name"])
	}
}

func TestRepeatStartAndLaneWatchCarryName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "name": "watched"})
	repo := t.TempDir()
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})

	// The idempotent already-open path must still carry the name.
	again := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if again["name"] != "watched" {
		t.Errorf("repeat task_start reply should carry the name, got %v", again["name"])
	}

	watch := callEnvelope(t, cs, "lane_watch", map[string]any{"task_id": 1})
	if watch["name"] != "watched" {
		t.Errorf("lane_watch reply should carry the name, got %v", watch["name"])
	}
}
