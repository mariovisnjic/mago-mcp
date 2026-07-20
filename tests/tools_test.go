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

func TestTaskListEmptyThenPopulated(t *testing.T) {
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
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_list", map[string]any{"status": "bogus"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for bad status filter, got: %v", env)
	}
}

func TestTaskUpdateStatus(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "finish me"})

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
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 999, "status": "completed"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("want not-found, got: %v", env)
	}
}

func TestTaskUpdateRejectsUnknownStatus(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "bogus"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for bad status, got: %v", env)
	}
}

func TestTaskUpdateRejectsNoFields(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument when no fields given, got: %v", env)
	}
}
