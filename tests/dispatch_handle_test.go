package tests

import (
	"strings"
	"testing"
)

// These tests pin Half A of task 105 at the TOOL surface — the read a cold lead
// actually makes. dispatch_open gains an optional, opaque, length-capped
// `handle`; a new dispatch_list tool reads dispatches back with their handle and
// identity. Written before the implementation: dispatch_list is not registered
// and dispatch_open does not take a handle yet, so today these fail at RUNTIME
// (the store-level compile boundary lives in internal/store).

// C1 (through the tool surface, as criterion 1 requires): open a dispatch with
// a handle, close it, and read it back through dispatch_list. The handle plus
// identity (task, label, started_at) come back — what a cold lead resumes from.
func TestDispatchListToolRoundTrip(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "resume me"})

	open := callEnvelope(t, cs, "dispatch_open", map[string]any{
		"task_id": 1, "label": "review:security", "handle": "claude-code:sess-abc:agent-42"})
	if open["ok"] != true {
		t.Fatalf("dispatch_open with a handle not ok: %v", open)
	}
	closed := callEnvelope(t, cs, "dispatch_close", map[string]any{"dispatch_id": 1})
	if closed["ok"] != true {
		t.Fatalf("dispatch_close not ok: %v", closed)
	}

	list := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1, "state": "all"})
	if list["ok"] != true {
		t.Fatalf("dispatch_list not ok: %v", list)
	}
	rows, ok := list["dispatches"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("dispatch_list dispatches = %v, want 1 row", list["dispatches"])
	}
	row := rows[0].(map[string]any)
	if row["handle"] != "claude-code:sess-abc:agent-42" {
		t.Errorf("handle = %v, want the recorded handle back", row["handle"])
	}
	if id, _ := row["task_id"].(float64); id != 1 {
		t.Errorf("task_id = %v, want 1", row["task_id"])
	}
	if row["label"] != "review:security" {
		t.Errorf("label = %v, want %q", row["label"], "review:security")
	}
	if started, _ := row["started_at"].(string); started == "" {
		t.Errorf("started_at = %v, want the age a cold lead reads", row["started_at"])
	}
}

// C3 (tool cap): the handle is a length-capped opaque token, so one over
// maxHandleBytes (512) is refused with a friendly invalid-argument — mirroring
// the label cap, never parsing the token.
func TestDispatchOpenRejectsLongHandle(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	long := strings.Repeat("a", 513)
	env := callEnvelope(t, cs, "dispatch_open", map[string]any{
		"task_id": 1, "label": "investigate", "handle": long})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("dispatch_open with a 513-byte handle: want invalid-argument, got: %v", env)
	}
}

// C3 (tool, absent handle): opening WITHOUT a handle stays legal — a lead that
// cannot resume must still be able to open a dispatch — and dispatch_list reads
// it back with an empty/absent handle, not an error.
func TestDispatchOpenAcceptsAbsentHandle(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})

	open := callEnvelope(t, cs, "dispatch_open", map[string]any{"task_id": 1, "label": "green"})
	if open["ok"] != true {
		t.Fatalf("dispatch_open without a handle should stay legal: %v", open)
	}
	list := callEnvelope(t, cs, "dispatch_list", map[string]any{"task_id": 1, "state": "all"})
	if list["ok"] != true {
		t.Fatalf("dispatch_list not ok: %v", list)
	}
	rows, ok := list["dispatches"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("dispatch_list dispatches = %v, want 1 row", list["dispatches"])
	}
	if h, _ := rows[0].(map[string]any)["handle"].(string); h != "" {
		t.Errorf("handle = %q, want empty/absent for a dispatch opened without one", h)
	}
}
