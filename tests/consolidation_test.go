package tests

import (
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests define the consolidator seat (step 12): once every required
// checker of the round has reported, an independent reader reads the verbatim
// reports, applies the FP screen, and records a proposed decision with
// review_consolidate. review_close is refused until the current round has a
// consolidation at the current stage head, and the close reply carries the
// proposal. Written before the implementation, per the workflow.

// allReports records a passing report from every checker of the full roster
// at the current head — the state consolidation scenarios start from.
func allReports(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	for _, checker := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": checker, "verdict": "pass", "report": "no findings"})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", checker, env)
		}
	}
}

// consolidate records the consolidator's proposal and asserts it landed.
func consolidate(t *testing.T, cs *mcp.ClientSession, id float64, proposal string) {
	t.Helper()
	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": proposal, "report": "FP screen applied; proposing " + proposal})
	if env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
}

func TestConsolidateRequiresGreen(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "r"})
	if env["ok"] != false || env["reason"] != "not-green" {
		t.Fatalf("consolidate before green: want not-green, got: %v", env)
	}
}

func TestConsolidateValidation(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})

	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "approve", "report": "r"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("bad proposal: want invalid-argument, got: %v", env)
	}
	env = callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": ""})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("empty report: want invalid-argument, got: %v", env)
	}
	env = callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 99, "proposal": "ship", "report": "r"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("missing task: want not-found, got: %v", env)
	}
}

func TestConsolidateRequiresAllReports(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "no findings"})

	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "r"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("consolidate over missing reports: want incomplete-review, got: %v", env)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "validity") || !strings.Contains(next, "coverage") {
		t.Errorf("next should name the missing checkers, got: %q", next)
	}
}

func TestCloseRefusedWithoutConsolidation(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)

	env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "no-consolidation" {
		t.Fatalf("close without consolidation: want no-consolidation, got: %v", env)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "review_consolidate") {
		t.Errorf("next should route to review_consolidate, got: %q", next)
	}
}

func TestConsolidateThenCloseCarriesProposal(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)
	consolidate(t, cs, 1, "ship")

	verifyPass(t, cs, 1)
	env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship"})
	if env["ok"] != true {
		t.Fatalf("close after consolidation not ok: %v", env)
	}
	if env["proposal"] != "ship" {
		t.Errorf("close reply proposal = %v, want ship", env["proposal"])
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("completion after consolidated ship not ok: %v", done)
	}
}

func TestCloseDivergenceSurfaced(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)
	consolidate(t, cs, 1, "revise")

	verifyPass(t, cs, 1)
	env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "overriding: the proposed revision is out of scope"})
	if env["ok"] != true {
		t.Fatalf("diverging close not ok: %v", env)
	}
	if env["proposal"] != "revise" {
		t.Errorf("close reply proposal = %v, want revise", env["proposal"])
	}
	issues, _ := env["issues"].([]any)
	found := false
	for _, i := range issues {
		if s, ok := i.(string); ok && strings.Contains(s, "diverges") {
			found = true
		}
	}
	if !found {
		t.Errorf("issues should surface the divergence from the proposal, got: %v", env["issues"])
	}
}

func TestConsolidationVoidedByCodeMove(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)
	consolidate(t, cs, 1, "ship")

	// Code moves: a fresh TDD cycle. The old consolidation is now stale.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "failing again"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "passing again"})
	driftPass(t, cs, 1)
	allReports(t, cs, 1)

	env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "no-consolidation" {
		t.Fatalf("close over a stale consolidation: want no-consolidation, got: %v", env)
	}

	consolidate(t, cs, 1, "ship")
	verifyPass(t, cs, 1)
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship"})
	if env["ok"] != true {
		t.Fatalf("close after re-consolidation not ok: %v", env)
	}
}

func TestConsolidateSupersedesAtSameHead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)
	consolidate(t, cs, 1, "revise")
	consolidate(t, cs, 1, "ship") // re-run at the same head supersedes

	verifyPass(t, cs, 1)
	env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship"})
	if env["ok"] != true {
		t.Fatalf("close after superseding consolidation not ok: %v", env)
	}
	if env["proposal"] != "ship" {
		t.Errorf("close reply proposal = %v, want the newest (ship)", env["proposal"])
	}
	issues, _ := env["issues"].([]any)
	for _, i := range issues {
		if s, ok := i.(string); ok && strings.Contains(s, "diverges") {
			t.Errorf("no divergence expected against the newest proposal, got: %v", issues)
		}
	}
}

func TestConsolidateWithReducedRoster(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	callEnvelope(t, cs, "review_scope", map[string]any{"task_id": 1, "numstat": "3\t1\tREADME.md"})
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "pass", "report": "brief covered"})

	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "docs-only round, coverage passes"})
	if env["ok"] != true {
		t.Fatalf("consolidate over a satisfied reduced roster not ok: %v", env)
	}
	verifyPass(t, cs, 1)
	closeEnv := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship"})
	if closeEnv["ok"] != true {
		t.Fatalf("close after reduced-roster consolidation not ok: %v", closeEnv)
	}
}

// TestLateReportSupersedesConsolidation closes round 1's validity finding:
// the consolidator's synthesis must be the last word on the round's reports.
// A report that lands AFTER the consolidation — same head, e.g. an extra
// checker outside a reduced roster — voids it: the close is refused until
// the consolidator re-runs over the grown pile.
func TestLateReportSupersedesConsolidation(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Small scope: the roster is security + validity + refuter — no coverage.
	callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"})
	for _, c := range []string{"security", "validity", "refuter"} {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
	}
	consolidate(t, cs, 1, "ship")

	// The straggler: an off-roster coverage FAIL lands after the synthesis.
	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "fail", "report": "brief case X uncovered"})
	if env["ok"] != true {
		t.Fatalf("extra report should be accepted: %v", env)
	}

	// The pre-fail consolidation must no longer unlock the close — even with
	// notes (the ship-over-fail acknowledgment is not the gate under test).
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "acknowledged"})
	if env["ok"] != false || env["reason"] != "no-consolidation" {
		t.Fatalf("close over a superseded consolidation: want no-consolidation, got: %v", env)
	}

	// Re-consolidating over the grown pile unlocks it again.
	consolidate(t, cs, 1, "ship")
	verifyPass(t, cs, 1)
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "coverage fail triaged: X is out of the brief's scope"})
	if env["ok"] != true {
		t.Fatalf("close after re-consolidation not ok: %v", env)
	}
}

// TestConsolidateRefusedOverStaleReports backfills round 1's coverage note:
// reports recorded before the code moved don't feed a consolidation at the
// new head — they read as missing, same as on the close path.
func TestConsolidateRefusedOverStaleReports(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)

	// The code moves after the reports, before any consolidation.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail v2"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "pass v2"})
	driftPass(t, cs, 1)

	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "r"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("consolidate over stale reports: want incomplete-review, got: %v", env)
	}
}

func TestTaskReadShowsConsolidations(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	allReports(t, cs, 1)
	consolidate(t, cs, 1, "ship")

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	cons, ok := read["review_consolidations"].([]any)
	if !ok || len(cons) != 1 {
		t.Fatalf("review_consolidations = %v, want one entry", read["review_consolidations"])
	}
	entry, _ := cons[0].(map[string]any)
	if entry["proposal"] != "ship" {
		t.Errorf("consolidation proposal = %v, want ship", entry["proposal"])
	}
	if r, _ := entry["report"].(string); !strings.Contains(r, "FP screen") {
		t.Errorf("consolidation report not verbatim: %v", entry["report"])
	}
}
