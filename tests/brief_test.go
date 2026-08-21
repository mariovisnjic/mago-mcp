package tests

import (
	"strings"
	"testing"
)

// These tests define task_amend_brief: an append-only addendum to a task's
// brief. The original brief stays verbatim; each amend appends a timestamped
// addendum, and task_read returns the COMPOSED brief (original + addenda,
// delimited). Since task 83 the brief is transmitted ONCE per reply: task_read
// returns the composed brief by default and the raw addenda only under
// sections:["brief_addenda"], and the amend confirms its append instead of
// echoing the whole composed brief back. Written before the implementation,
// per the workflow.

// TestAmendBriefComposesIntoTaskRead is the happy path: an amend lands as
// addendum seq 1, the amend reply confirms the append with the composed
// brief's size, and task_read shows the original before the addendum with a
// delimiter between.
func TestAmendBriefComposesIntoTaskRead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "amend me", "brief": "Part 1: solve X."})

	amend := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "Part 2: now solve Y."})
	if amend["ok"] != true {
		t.Fatalf("task_amend_brief not ok: %v", amend)
	}
	if seq, _ := amend["seq"].(float64); seq != 1 {
		t.Errorf("amend seq = %v, want 1", amend["seq"])
	}
	// Criterion 5 — the amend confirms what it appended; it no longer echoes the
	// composed brief the caller just wrote (task_read is where that lives).
	if v, present := amend["brief"]; present {
		t.Errorf("amend still echoes the composed brief = %v", v)
	}
	if _, present := amend["brief_bytes"]; !present {
		t.Errorf("amend should confirm the composed brief's size in brief_bytes, got %v", amend)
	}

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	rb, _ := read["brief"].(string)
	if !strings.Contains(rb, "Part 1: solve X.") || !strings.Contains(rb, "Part 2: now solve Y.") {
		t.Fatalf("task_read brief = %q, want both original and addendum", rb)
	}
	if !strings.Contains(rb, "addendum") {
		t.Errorf("task_read brief = %q, want an 'addendum' delimiter between the parts", rb)
	}
	if strings.Index(rb, "Part 1: solve X.") > strings.Index(rb, "Part 2: now solve Y.") {
		t.Errorf("task_read brief = %q, want the original before the addendum", rb)
	}

	// The raw addenda are behind the section selector now — the composed brief
	// already carries their text, so the default read ships it once.
	addRead := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": 1, "sections": []string{"brief_addenda"}})
	addenda, ok := addRead["brief_addenda"].([]any)
	if !ok || len(addenda) != 1 {
		t.Fatalf("brief_addenda = %v, want a 1-element array", addRead["brief_addenda"])
	}
	a := addenda[0].(map[string]any)
	if a["text"] != "Part 2: now solve Y." {
		t.Errorf("addendum text = %v, want %q", a["text"], "Part 2: now solve Y.")
	}
	if seq, _ := a["seq"].(float64); seq != 1 {
		t.Errorf("addendum seq = %v, want 1", a["seq"])
	}
}

// TestAmendBriefOnEmptyOriginal guards the today's `task.Brief != ""` gate:
// a task created with no brief must still surface an appended addendum.
func TestAmendBriefOnEmptyOriginal(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "no brief yet"})

	amend := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "added later"})
	if amend["ok"] != true {
		t.Fatalf("task_amend_brief not ok: %v", amend)
	}

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if rb, _ := read["brief"].(string); !strings.Contains(rb, "added later") {
		t.Errorf("task_read brief = %q, want the addendum even with an empty original", rb)
	}
}

// TestAmendBriefOrdersMultipleAddenda pins append order: two amends compose in
// the order they were made, seq 1 then 2.
func TestAmendBriefOrdersMultipleAddenda(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "order me", "brief": "the original."})
	callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "first add"})
	callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "second add"})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	rb, _ := read["brief"].(string)
	if strings.Index(rb, "first add") > strings.Index(rb, "second add") {
		t.Errorf("task_read brief = %q, want 'first add' before 'second add'", rb)
	}

	addRead := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": 1, "sections": []string{"brief_addenda"}})
	addenda, ok := addRead["brief_addenda"].([]any)
	if !ok || len(addenda) != 2 {
		t.Fatalf("brief_addenda = %v, want a 2-element array", addRead["brief_addenda"])
	}
	if seq, _ := addenda[0].(map[string]any)["seq"].(float64); seq != 1 {
		t.Errorf("first addendum seq = %v, want 1", addenda[0])
	}
	if seq, _ := addenda[1].(map[string]any)["seq"].(float64); seq != 2 {
		t.Errorf("second addendum seq = %v, want 2", addenda[1])
	}
}

// TestAmendBriefRefusedOnCompletedTask: the brief is append-only while the
// task is open; a completed task is closed, so amends are refused.
func TestAmendBriefRefusedOnCompletedTask(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "done", "brief": "the ask."})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1)
	upd := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if upd["ok"] != true {
		t.Fatalf("drive to completed: %v", upd)
	}

	env := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "too late"})
	if env["ok"] != false || env["reason"] != "task-closed" {
		t.Fatalf("amend a completed task: want task-closed, got: %v", env)
	}
}

// TestAmendBriefNotFound: amending a task that does not exist is a not-found.
func TestAmendBriefNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 999, "text": "x"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("amend a missing task: want not-found, got: %v", env)
	}
}

// TestAmendBriefRejectsEmptyText: an empty (whitespace-only) addendum is an
// invalid argument — no empty rows in the append log.
func TestAmendBriefRejectsEmptyText(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "b"})
	env := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "   "})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("amend with empty text: want invalid-argument, got: %v", env)
	}
}

// TestTaskReadComposedBriefUnchangedWithoutAddenda pins the zero-addenda case:
// with no amends the composed brief equals the raw original exactly (no
// delimiter, no trailing whitespace), and the addenda section — when asked for
// — is an empty array rather than a missing field.
func TestTaskReadComposedBriefUnchangedWithoutAddenda(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "only original."})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["brief"] != "only original." {
		t.Errorf("brief = %q, want exactly %q with no addenda", read["brief"], "only original.")
	}
	addRead := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": 1, "sections": []string{"brief_addenda"}})
	addenda, ok := addRead["brief_addenda"].([]any)
	if !ok || len(addenda) != 0 {
		t.Errorf("brief_addenda = %v, want an empty array", addRead["brief_addenda"])
	}
}
