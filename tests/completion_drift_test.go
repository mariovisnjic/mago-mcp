package tests

import (
	"testing"
)

// These tests define task 24: the drift verdict joins completion freshness.
// Task 18 made a drift fail block review_consolidate and review_close; this
// closes the symmetric window one step later — a drift fail recorded after
// a legitimate ship must block task completion until a re-run passes, so a
// task can never complete while its current-head drift verdict is fail.
// Written before the implementation, per the workflow.

func TestCompletionRefusedAfterPostShipDriftFail(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1) // legitimate close: drift passed, all reports, consolidation, ship

	// A drift re-run at the same head fails after the ship — no code change,
	// e.g. a re-examination finds brief drift.
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "fail", "report": "post-ship re-examination: scope drift"})

	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "no-drift-pass" {
		t.Fatalf("complete over a post-ship drift fail: want no-drift-pass, got: %v", env)
	}

	// A passing re-run supersedes (newest verdict wins) — completion proceeds.
	driftPass(t, cs, 1)
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("complete after a superseding drift pass should succeed: %v", env)
	}
}
