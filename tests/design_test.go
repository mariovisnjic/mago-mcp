package tests

import (
	"strings"
	"testing"
)

// These tests define the design stage (roadmap step 9): a task moves
// plan -> design -> red -> green, where advancing to 'design' carries the
// investigation as evidence — root cause with file:line facts, alternatives
// considered, chosen approach, class sweep — before any TDD red. Later
// cycles loop green -> red directly; the design work is done once.

// investigation is a plausible design-stage evidence blob.
const investigation = `root cause: stageAfter (store.go:52) hard-codes plan->red
alternatives: (a) optional design stage, (b) mandatory stage in order — chosen (b)
approach: extend ValidStages + stageAfter, rebuild tasks CHECK in 0005
class sweep: task_advance hints, dashboard tracker (derives from ValidStages)`

func TestTaskAdvanceToDesign(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "design me"})
	startLane(t, cs, 1)

	design := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": investigation})
	if design["ok"] != true {
		t.Fatalf("advance to design not ok: %v", design)
	}
	if design["stage"] != "design" {
		t.Errorf("stage after advance = %v, want design", design["stage"])
	}
	// The envelope should steer the next TDD move: failing tests, then red.
	if next, _ := design["next"].(string); !strings.Contains(next, "red") {
		t.Errorf("next after design should point at red, got %q", next)
	}
}

func TestPlanToRedRequiresDesign(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	// plan -> red skips design: refused, and the hint names the missing stage.
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestX"})
	if env["ok"] != false || env["reason"] != "illegal-transition" {
		t.Fatalf("want illegal-transition for plan->red, got: %v", env)
	}
	if next, _ := env["next"].(string); !strings.Contains(next, "design") {
		t.Errorf("illegal-transition hint should name design, got %q", next)
	}
}

func TestDesignToGreenIllegal(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": investigation})
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "green", "evidence": "all passing, honest"})
	if env["ok"] != false || env["reason"] != "illegal-transition" {
		t.Fatalf("want illegal-transition for design->green, got: %v", env)
	}
}

func TestFullCycleWithDesign(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	for _, move := range []struct{ stage, evidence string }{
		{"design", investigation},
		{"red", "FAIL: TestNewThing — undefined: NewThing"},
		{"green", "ok  \texample.com/thing\t0.2s"},
		{"red", "FAIL: TestNextThing — cycle two"}, // green -> red: no second design
	} {
		env := callEnvelope(t, cs, "task_advance", map[string]any{
			"task_id": 1, "to_stage": move.stage, "evidence": move.evidence})
		if env["ok"] != true || env["stage"] != move.stage {
			t.Fatalf("advance to %s failed: %v", move.stage, env)
		}
	}
}

func TestStageLogRecordsDesign(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": investigation})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	log, ok := read["stage_log"].([]any)
	if !ok || len(log) != 1 {
		t.Fatalf("stage_log = %v, want 1 entry", read["stage_log"])
	}
	first := log[0].(map[string]any)
	if first["from_stage"] != "plan" || first["to_stage"] != "design" || first["evidence"] != investigation {
		t.Errorf("first log entry = %v, want plan->design with the investigation", first)
	}
}

func TestUnknownStageHintNamesDesign(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "blue", "evidence": "e"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for unknown stage, got: %v", env)
	}
	if next, _ := env["next"].(string); !strings.Contains(next, "design") {
		t.Errorf("unknown-stage hint should list design, got %q", next)
	}
}
