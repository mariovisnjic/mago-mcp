package tests

import (
	"strings"
	"testing"
)

// These tests define the obvious-name surface (task 20): every task carries a
// short human slug — derived from the subject by default, optionally explicit
// at task_create — and every task-facing reply plus the lane artifacts lead
// with it. Written before the implementation, per the workflow.

func TestTaskCreateDerivesName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_create", map[string]any{
		"subject": "Step 13: richer harness functionality"})
	// Task 111: DeriveName now prefers a word boundary over a mid-word cut, so
	// the slug "step-13-richer-harness-functionality" backs up from the mid-word
	// cut "…-fu" to the last hyphen within the 25-char budget. This UPDATES the
	// old expected value ("step-13-richer-harness-fu", the mid-word cut) to the
	// intended new behavior — a fix of the derivation, not a weakening of the
	// test (the same class as the case-#1 update in internal/store/name_test.go).
	if env["name"] != "step-13-richer-harness" {
		t.Errorf("task_create should return the derived name, got %v", env["name"])
	}
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["name"] != "step-13-richer-harness" {
		t.Errorf("task_read should carry the name, got %v", read["name"])
	}
}

func TestTaskCreateExplicitName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_create", map[string]any{
		"subject": "a subject that says nothing short", "name": "Obvious Names"})
	if env["name"] != "obvious-names" {
		t.Errorf("explicit name should be normalized and returned, got %v", env["name"])
	}
}

func TestTaskListRowsCarryName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "name": "listed"})
	list := callEnvelope(t, cs, "task_list", map[string]any{})
	tasks, _ := list["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("want 1 task, got %v", list["tasks"])
	}
	if row, _ := tasks[0].(map[string]any); row["name"] != "listed" {
		t.Errorf("task_list row should carry the name, got %v", tasks[0])
	}
}

func TestLaneArtifactsLeadWithName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "name": "obvious-names"})
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	if env["ok"] != true {
		t.Fatalf("task_start not ok: %v", env)
	}
	if env["name"] != "obvious-names" {
		t.Errorf("task_start reply should carry the name, got %v", env["name"])
	}
	if branch, _ := env["branch"].(string); branch != "mago/1-obvious-names" {
		t.Errorf("branch should be id-name, got %q", branch)
	}
	wt, _ := env["worktree_path"].(string)
	if !strings.HasSuffix(wt, "/1-obvious-names") {
		t.Errorf("worktree path should end in id-name, got %q", wt)
	}

	adv := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	if adv["name"] != "obvious-names" {
		t.Errorf("task_advance reply should carry the name, got %v", adv["name"])
	}
}
