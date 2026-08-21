package tests

import (
	"testing"
)

// These tests define task 18: the drift verdict joins the round's freshness.
// The newest drift check at the current head gates not just review_report
// (step 10) but also review_consolidate and review_close — a drift FAIL
// recorded after the reports (or after the consolidation) blocks the round
// until a re-run passes. Written before the implementation, per the workflow.

func TestConsolidateRefusedAfterDriftFail(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)

	// A drift re-run at the same head finds brief drift — the newest verdict
	// is what gates, so the seat must be blocked before the synthesis lands.
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "fail", "report": "criterion 2 not actually covered"})

	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "r"})
	if env["ok"] != false || env["reason"] != "no-drift-pass" {
		t.Fatalf("consolidate over a drift fail: want no-drift-pass, got: %v", env)
	}
}

func TestCloseRefusedAfterLateDriftFail(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)
	consolidate(t, cs, 1, "ship")

	// The exact finding: drift re-run FAILS after the synthesis — the ship
	// must not land on a round whose operative drift verdict says the code
	// drifted from the brief.
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "fail", "report": "re-examination: scope drift found"})

	env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "acknowledged"})
	if env["ok"] != false || env["reason"] != "no-drift-pass" {
		t.Fatalf("close over a late drift fail: want no-drift-pass, got: %v", env)
	}

	// A passing re-run supersedes (newest verdict wins) — the report pile
	// never changed, so the existing consolidation is operative again.
	driftPass(t, cs, 1)
	verifyPass(t, cs, 1)
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship"})
	if env["ok"] != true {
		t.Fatalf("close after a superseding drift pass should succeed: %v", env)
	}
}
