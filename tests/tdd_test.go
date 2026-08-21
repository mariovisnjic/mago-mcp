package tests

import (
	"strings"
	"testing"
)

// These tests define the TDD stage gate: every task carries a stage
// (plan -> design -> red -> green), task_advance is the only way to move it
// (with evidence), and completion is gated on green. They are written before
// the implementation — red first, like the workflow they specify.

func TestTaskCreateStartsAtPlan(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	created := callEnvelope(t, cs, "task_create", map[string]any{"subject": "tdd me"})
	if created["stage"] != "plan" {
		t.Errorf("task_create stage = %v, want %q", created["stage"], "plan")
	}
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["stage"] != "plan" {
		t.Errorf("task_read stage = %v, want %q", read["stage"], "plan")
	}
}

func TestTaskAdvanceHappyPath(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "tdd me"})
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": "root cause at x.go:1; chosen approach"})

	red := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestNewThing (0.01s) — undefined: NewThing"})
	if red["ok"] != true {
		t.Fatalf("advance to red not ok: %v", red)
	}
	if red["stage"] != "red" {
		t.Errorf("stage after advance = %v, want red", red["stage"])
	}
	// The envelope should steer the next TDD move: implement, then green.
	if next, _ := red["next"].(string); !strings.Contains(next, "green") {
		t.Errorf("next after red should point at green, got %q", next)
	}

	green := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "green", "evidence": "ok  	example.com/thing	0.2s"})
	if green["ok"] != true {
		t.Fatalf("advance to green not ok: %v", green)
	}
	if green["stage"] != "green" {
		t.Errorf("stage after advance = %v, want green", green["stage"])
	}

	// Green plus a shipped review round unlocks completion.
	reviewAndShip(t, cs, 1)
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("complete after green + ship should succeed: %v", done)
	}
}

func TestTaskAdvanceRequiresEvidence(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "   "})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for empty evidence, got: %v", env)
	}
}

func TestTaskAdvanceIllegalTransition(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	// plan -> green skips design and red: the whole point of the gate.
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "green", "evidence": "all passing, honest"})
	if env["ok"] != false || env["reason"] != "illegal-transition" {
		t.Fatalf("want illegal-transition for plan->green, got: %v", env)
	}
}

func TestTaskAdvanceUnknownStage(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "bogus", "evidence": "e"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for unknown stage, got: %v", env)
	}
}

func TestTaskAdvanceNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 999, "to_stage": "red", "evidence": "e"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("want not-found, got: %v", env)
	}
}

func TestGreenBackToRedForNextCycle(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail 1"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "pass 1"})
	env := callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail 2"})
	if env["ok"] != true || env["stage"] != "red" {
		t.Fatalf("green->red (next cycle) should be legal, got: %v", env)
	}
}

func TestCompleteGatedOnGreen(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)

	// From plan: refused.
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "tdd-gate" {
		t.Fatalf("complete from plan: want tdd-gate, got: %v", env)
	}

	// From red: still refused.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "failing"})
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "tdd-gate" {
		t.Fatalf("complete from red: want tdd-gate, got: %v", env)
	}

	// Abandoning is not completing — allowed from any stage.
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "abandoned"})
	if env["ok"] != true {
		t.Fatalf("abandon from red should be allowed, got: %v", env)
	}
}

func TestTaskAdvanceRefusedOnClosedTask(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "abandoned"})
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "too late"})
	if env["ok"] != false || env["reason"] != "task-closed" {
		t.Fatalf("advance on abandoned task: want task-closed, got: %v", env)
	}
}

func TestTaskReadShowsStageLog(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "FAIL: boom"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "ok all pass"})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	log, ok := read["stage_log"].([]any)
	if !ok || len(log) != 3 {
		t.Fatalf("stage_log = %v, want 3 entries", read["stage_log"])
	}
	first := log[0].(map[string]any)
	if first["from_stage"] != "plan" || first["to_stage"] != "design" || first["evidence"] != "investigated" {
		t.Errorf("first log entry = %v, want plan->design with evidence", first)
	}
	second := log[1].(map[string]any)
	if second["from_stage"] != "design" || second["to_stage"] != "red" || second["evidence"] != "FAIL: boom" {
		t.Errorf("second log entry = %v, want design->red with evidence", second)
	}
	third := log[2].(map[string]any)
	if third["from_stage"] != "red" || third["to_stage"] != "green" {
		t.Errorf("third log entry = %v, want red->green", third)
	}
}
