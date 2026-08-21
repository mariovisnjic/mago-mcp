package tests

import (
	"strings"
	"testing"
)

// These tests define the drift check (roadmap step 10): after green, before
// the verifiers, a cheap pass — criteria coverage vs the brief, scope, test
// fidelity — recorded per stage head with drift_check. Review reports are
// refused until the CURRENT head has a passing drift check, so checker effort
// is never spent on drifted code. A re-run at the same head supersedes (the
// latest verdict wins); code moving makes the pass stale, forcing a re-check.

func TestDriftCheckRequiresGreen(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "no drift"})
	if env["ok"] != false || env["reason"] != "not-green" {
		t.Fatalf("drift check before green: want not-green, got: %v", env)
	}
}

func TestReviewReportRequiresDriftPass(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r"})
	if env["ok"] != false || env["reason"] != "no-drift-pass" {
		t.Fatalf("review before drift check: want no-drift-pass, got: %v", env)
	}
	// The refusal should steer to the missing step.
	if next, _ := env["next"].(string); !strings.Contains(next, "drift_check") {
		t.Errorf("next should point at drift_check, got %q", next)
	}
}

func TestDriftPassUnlocksReview(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)

	drift := callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "brief covered; scope tight; tests faithful"})
	if drift["ok"] != true {
		t.Fatalf("drift_check pass not ok: %v", drift)
	}
	// A pass steers to the review round.
	if next, _ := drift["next"].(string); !strings.Contains(next, "checker") {
		t.Errorf("next after drift pass should point at the checkers, got %q", next)
	}

	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "no findings"})
	if env["ok"] != true {
		t.Fatalf("review after drift pass should succeed: %v", env)
	}
}

func TestDriftFailBlocksReview(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)

	drift := callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "fail", "report": "brief asks for X, implementation does Y"})
	if drift["ok"] != true {
		t.Fatalf("recording a drift fail not ok: %v", drift)
	}
	// A fail steers to the fix, not the checkers.
	if next, _ := drift["next"].(string); !strings.Contains(next, "fix") {
		t.Errorf("next after drift fail should point at fixing, got %q", next)
	}

	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r"})
	if env["ok"] != false || env["reason"] != "no-drift-pass" {
		t.Fatalf("review over a drift fail: want no-drift-pass, got: %v", env)
	}
}

func TestDriftFailThenPassSameHead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "fail", "report": "mistaken fail"})

	// A re-run at the same head supersedes — no fake TDD cycle needed to
	// recover from a wrong verdict; the latest verdict is what gates.
	pass := callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "re-checked: no drift after all"})
	if pass["ok"] != true {
		t.Fatalf("superseding drift re-run not ok: %v", pass)
	}
	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r"})
	if env["ok"] != true {
		t.Fatalf("review after superseding pass should succeed: %v", env)
	}
}

func TestDriftGoesStaleWhenCodeMoves(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "no drift at v1"})

	// New code lands: the v1 pass must not cover v2.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail v2"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "pass v2"})

	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r"})
	if env["ok"] != false || env["reason"] != "no-drift-pass" {
		t.Fatalf("review on a stale drift pass: want no-drift-pass, got: %v", env)
	}

	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "no drift at v2"})
	env = callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r"})
	if env["ok"] != true {
		t.Fatalf("review after fresh drift pass should succeed: %v", env)
	}
}

func TestDriftCheckValidation(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)

	for name, args := range map[string]map[string]any{
		"unknown verdict": {"task_id": 1, "verdict": "maybe", "report": "r"},
		"empty report":    {"task_id": 1, "verdict": "pass", "report": "  "},
		"oversize report": {"task_id": 1, "verdict": "pass", "report": strings.Repeat("a", 65*1024)},
	} {
		env := callEnvelope(t, cs, "drift_check", args)
		if env["ok"] != false || env["reason"] != "invalid-argument" {
			t.Errorf("%s: want invalid-argument, got: %v", name, env)
		}
	}
}

func TestDriftThenFullCloseCompletes(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1) // green-phase change: the helper runs the drift check first
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("complete after drift + ship should succeed: %v", env)
	}
}

func TestTaskReadShowsDriftChecks(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "no drift"})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	checks, ok := read["drift_checks"].([]any)
	if !ok || len(checks) != 1 {
		t.Fatalf("drift_checks = %v, want 1 entry", read["drift_checks"])
	}
	first := checks[0].(map[string]any)
	if first["verdict"] != "pass" || first["report"] != "no drift" {
		t.Errorf("drift check entry = %v, want the recorded pass", first)
	}
}
