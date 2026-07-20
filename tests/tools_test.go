package tests

import "testing"

func TestTaskCreateAndRead(t *testing.T) {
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
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 999})
	if env["ok"] != false {
		t.Fatalf("want ok=false for missing task, got: %v", env)
	}
	if env["reason"] != "not-found" {
		t.Errorf("reason = %v, want %q", env["reason"], "not-found")
	}
}
