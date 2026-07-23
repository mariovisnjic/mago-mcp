package tests

import (
	"strings"
	"testing"
)

// These tests define task_amend_brief: an append-only addendum to a task's
// brief. The original brief stays verbatim; each amend appends a timestamped
// addendum, and task_read returns the COMPOSED brief (original + addenda,
// delimited) plus a brief_addenda array. Written before the implementation,
// per the workflow.

// TestAmendBriefComposesIntoTaskRead is the happy path: an amend lands as
// addendum seq 1, the amend reply already carries the composed brief, and
// task_read shows the original before the addendum with a delimiter between.
func TestAmendBriefComposesIntoTaskRead(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "amend me", "brief": "Part 1: solve X."})

	amend := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "Part 2: now solve Y."})
	if amend["ok"] != true {
		t.Fatalf("task_amend_brief not ok: %v", amend)
	}
	if seq, _ := amend["seq"].(float64); seq != 1 {
		t.Errorf("amend seq = %v, want 1", amend["seq"])
	}
	brief, _ := amend["brief"].(string)
	if !strings.Contains(brief, "Part 1: solve X.") || !strings.Contains(brief, "Part 2: now solve Y.") {
		t.Errorf("amend brief = %q, want both original and addendum text", brief)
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

	addenda, ok := read["brief_addenda"].([]any)
	if !ok || len(addenda) != 1 {
		t.Fatalf("brief_addenda = %v, want a 1-element array", read["brief_addenda"])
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
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "order me", "brief": "the original."})
	callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "first add"})
	callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "second add"})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	rb, _ := read["brief"].(string)
	if strings.Index(rb, "first add") > strings.Index(rb, "second add") {
		t.Errorf("task_read brief = %q, want 'first add' before 'second add'", rb)
	}

	addenda, ok := read["brief_addenda"].([]any)
	if !ok || len(addenda) != 2 {
		t.Fatalf("brief_addenda = %v, want a 2-element array", read["brief_addenda"])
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
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 999, "text": "x"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("amend a missing task: want not-found, got: %v", env)
	}
}

// TestAmendBriefRejectsEmptyText: an empty (whitespace-only) addendum is an
// invalid argument — no empty rows in the append log.
func TestAmendBriefRejectsEmptyText(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "b"})
	env := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "   "})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("amend with empty text: want invalid-argument, got: %v", env)
	}
}

// TestTaskReadComposedBriefUnchangedWithoutAddenda pins the zero-addenda case:
// with no amends the composed brief equals the raw original exactly (no
// delimiter, no trailing whitespace) and brief_addenda is an empty array.
func TestTaskReadComposedBriefUnchangedWithoutAddenda(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "only original."})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["brief"] != "only original." {
		t.Errorf("brief = %q, want exactly %q with no addenda", read["brief"], "only original.")
	}
	addenda, ok := read["brief_addenda"].([]any)
	if !ok || len(addenda) != 0 {
		t.Errorf("brief_addenda = %v, want an empty array", read["brief_addenda"])
	}
}
