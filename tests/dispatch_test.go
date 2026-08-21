package tests

import (
	"strings"
	"testing"
)

// These tests define the dispatch tools (roadmap: a store-backed dispatch
// record + dashboard 'agent running' chip). dispatch_open records a running
// build subagent for a task and returns its id; dispatch_close stamps it
// ended. A missing task, or one already closed, refuses the open; closing an
// unknown dispatch is not-found. Written before the implementation, per the
// workflow.

// TestDispatchOpenClose is the happy path: open a dispatch on a fresh task,
// get its id back, then close it.
func TestDispatchOpenClose(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "dispatch me"})

	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "investigate"})
	if open["ok"] != true {
		t.Fatalf("dispatch_open not ok: %v", open)
	}
	if id, _ := open["dispatch_id"].(float64); id != 1 {
		t.Errorf("dispatch_id = %v, want 1", open["dispatch_id"])
	}
	if open["label"] != "investigate" {
		t.Errorf("label = %v, want %q", open["label"], "investigate")
	}

	closed := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": 1})
	if closed["ok"] != true {
		t.Fatalf("dispatch_close not ok: %v", closed)
	}
}

// TestDispatchOpenRefusedOnClosedTask: a completed task is closed, so it
// refuses a new dispatch.
func TestDispatchOpenRefusedOnClosedTask(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "done"})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1)
	upd := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if upd["ok"] != true {
		t.Fatalf("drive to completed: %v", upd)
	}

	env := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "too late"})
	if env["ok"] != false || env["reason"] != "task-closed" {
		t.Fatalf("dispatch_open on a completed task: want task-closed, got: %v", env)
	}
}

// TestDispatchOpenNotFound: opening a dispatch on a task that does not exist
// is a not-found.
func TestDispatchOpenNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 999, "label": "x"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("dispatch_open on a missing task: want not-found, got: %v", env)
	}
}

// TestDispatchCloseNotFound: closing a dispatch that does not exist is a
// not-found.
func TestDispatchCloseNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": 999})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("dispatch_close on a missing dispatch: want not-found, got: %v", env)
	}
}

// TestDispatchOpenRejectsLongLabel: the label is a chip caption, not a report,
// so it is capped far tighter than the shared 64KB free-text limit.
func TestDispatchOpenRejectsLongLabel(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	long := strings.Repeat("a", 201)
	env := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": long})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("dispatch_open with a 201-byte label: want invalid-argument, got: %v", env)
	}
}
