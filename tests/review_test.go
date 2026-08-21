package tests

import (
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests define the review gate that closes a task: after green, a
// closing step spawns the roster's checkers — security, validity, coverage
// (against the task's brief), and the adversarial refuter — records each
// report with review_report, then records a ship/revise decision with
// review_close. Completion requires the latest decision to be 'ship'.
// Written before the implementation, per the workflow.

// toGreen opens the task's lane (the enforced first step) and walks it
// through the TDD stages so review can start.
func toGreen(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	startLane(t, cs, id)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "red", "evidence": "failing"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "green", "evidence": "passing"})
}

// driftPass records the passing drift check that unlocks review reports at
// the current head — the cheap pass every close protocol now starts with.
func driftPass(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	env := callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": id, "verdict": "pass", "report": "no drift"})
	if env["ok"] != true {
		t.Fatalf("drift_check not ok: %v", env)
	}
}

// verifyPass records a passing static-tier verify run at the current head —
// the observed-evidence gate every successful ship now requires.
func verifyPass(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	env := callEnvelope(t, cs, "verify", map[string]any{
		"task_id": id, "tier": "static", "evidence": "go test ./... green", "residual": "none", "verdict": "pass"})
	if env["ok"] != true {
		t.Fatalf("verify not ok: %v", env)
	}
}

// reviewAndShip records a passing report from every checker (the full
// fail-safe roster — store.ValidCheckers, so a widened roster is picked up
// here once, not in every caller), the consolidator's proposal, and closes
// the round with ship — the happy close protocol other tests reuse.
func reviewAndShip(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	driftPass(t, cs, id)
	for _, checker := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": checker, "verdict": "pass", "report": "no findings"})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", checker, env)
		}
	}
	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "ship", "report": "no findings across the roster; nothing to screen"})
	if env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
	verifyPass(t, cs, id)
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "ship", "notes": "every roster checker passes"})
	if env["ok"] != true {
		t.Fatalf("review_close not ok: %v", env)
	}
}

func TestTaskCreateWithBrief(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	created := callEnvelope(t, cs, "task_create", map[string]any{
		"subject": "with brief", "brief": "JIRA-123: as a user I want X so that Y"})
	if created["ok"] != true {
		t.Fatalf("task_create not ok: %v", created)
	}
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["brief"] != "JIRA-123: as a user I want X so that Y" {
		t.Errorf("brief = %v, want the ticket text back", read["brief"])
	}
}

func TestReviewReportRequiresGreen(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r"})
	if env["ok"] != false || env["reason"] != "not-green" {
		t.Fatalf("review before green: want not-green, got: %v", env)
	}
}

func TestReviewReportValidation(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)

	for name, args := range map[string]map[string]any{
		"unknown checker": {"task_id": 1, "checker": "vibes", "verdict": "pass", "report": "r"},
		"unknown verdict": {"task_id": 1, "checker": "security", "verdict": "maybe", "report": "r"},
		"empty report":    {"task_id": 1, "checker": "security", "verdict": "pass", "report": "  "},
	} {
		env := callEnvelope(t, cs, "review_report", args)
		if env["ok"] != false || env["reason"] != "invalid-argument" {
			t.Errorf("%s: want invalid-argument, got: %v", name, env)
		}
	}
}

func TestReviewReportDuplicateChecker(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r1"})
	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "fail", "report": "r2"})
	if env["ok"] != false || env["reason"] != "already-reported" {
		t.Fatalf("duplicate checker in one round: want already-reported, got: %v", env)
	}
}

func TestReviewCloseIncomplete(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "r"})

	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("close with 1/3 reports: want incomplete-review, got: %v", env)
	}
	// The refusal should name what's missing so the closer can act on it.
	if next, _ := env["next"].(string); !strings.Contains(next, "validity") || !strings.Contains(next, "coverage") {
		t.Errorf("next should name the missing checkers, got %q", next)
	}
}

func TestCompletionBlockedWithoutReview(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "review-gate" {
		t.Fatalf("complete without review: want review-gate, got: %v", env)
	}
}

func TestReviewShipUnlocksCompletion(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("complete after ship should succeed: %v", env)
	}
}

func TestReviseBlocksThenFreshRoundShips(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Round 1: coverage fails, closer decides revise.
	for _, c := range []string{"security", "validity"} {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
	}
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "fail", "report": "edge case from brief not covered"})
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "refuter", "verdict": "pass", "report": "tried and could not"})
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "revise", "report": "coverage's finding survives the FP screen"})
	closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "revise", "notes": "coverage gap"})
	if closed["ok"] != true {
		t.Fatalf("review_close revise not ok: %v", closed)
	}

	// Revise does not unlock completion.
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "review-gate" {
		t.Fatalf("complete after revise: want review-gate, got: %v", env)
	}

	// Round 2 accepts the same checkers again (fresh round after a decision)…
	reviewAndShip(t, cs, 1)
	if r, _ := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})["review_decisions"].([]any); len(r) != 2 {
		t.Fatalf("want 2 review decisions after two rounds, got %v", r)
	}
	// …and its ship decision unlocks completion.
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("complete after round-2 ship should succeed: %v", env)
	}
}

// TestShipVoidedByLaterStageChange closes the stale-ship loophole every
// round-1 checker converged on: a ship decision must not survive later code
// changes. Any stage move after the ship voids it — completion then needs a
// fresh round on the new code.
func TestShipVoidedByLaterStageChange(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1)

	// New work lands after the ship: another red→green cycle.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail 2"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "pass 2"})

	// The round-1 ship is stale now — completion must be refused.
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "review-gate" {
		t.Fatalf("complete on a stale ship: want review-gate, got: %v", env)
	}

	// A fresh round on the current code unlocks it again.
	reviewAndShip(t, cs, 1)
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("complete after fresh ship should succeed: %v", env)
	}
}

// TestShipOverFailNeedsNotes: shipping a round that contains a fail verdict is
// closer discretion, but never a silent one — the acknowledgment goes on the
// record in notes.
func TestShipOverFailNeedsNotes(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "fail", "report": "finding: X"})
	for _, c := range []string{"validity", "coverage", "refuter"} {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "security's X triaged as a non-issue in this threat model"})

	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "unacknowledged-fail" {
		t.Fatalf("silent ship over a fail verdict: want unacknowledged-fail, got: %v", env)
	}

	verifyPass(t, cs, 1)
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "accepted: X is a non-issue in this threat model because Y"})
	if env["ok"] != true {
		t.Fatalf("acknowledged ship over a fail verdict should succeed: %v", env)
	}
}

// TestOversizeTextRefused: one oversized blob must not be able to bloat the
// store (and every later task_read) — the tool layer caps free-text inputs.
func TestOversizeTextRefused(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	big := strings.Repeat("a", 65*1024)

	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": big})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("oversize brief: want invalid-argument, got ok=%v reason=%v", env["ok"], env["reason"])
	}

	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env = callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": big})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("oversize evidence: want invalid-argument, got ok=%v reason=%v", env["ok"], env["reason"])
	}

	toGreen(t, cs, 1)
	env = callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": big})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("oversize report: want invalid-argument, got ok=%v reason=%v", env["ok"], env["reason"])
	}

	// subject is echoed inline by task_list/task_read/the dashboard — same
	// bloat class as the other free-text fields.
	env = callEnvelope(t, cs, "task_create", map[string]any{"subject": big})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("oversize subject: want invalid-argument, got ok=%v reason=%v", env["ok"], env["reason"])
	}
}

// TestStaleReportsBlockClose closes round 2's finding: pinning only the
// DECISION lets stale REPORTS through — record reports on code v1, run a new
// red→green cycle (v2), close ship: the decision pins the new head but the
// checkers never saw v2. A close must count only reports made at the current
// stage head; stale ones read as missing, forcing re-review on new code.
func TestStaleReportsBlockClose(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	for _, c := range store.ValidCheckers {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "reviewed v1"})
	}

	// New code lands after the reports, before the close.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail v2"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "pass v2"})

	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("close over stale reports: want incomplete-review, got: %v", env)
	}
	driftPass(t, cs, 1)

	// The same checkers re-report on the current code — the stale rows don't
	// block re-recording, they're simply no longer the round's reports.
	for _, c := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "reviewed v2"})
		if env["ok"] != true {
			t.Fatalf("re-report %s on current code should succeed: %v", c, env)
		}
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "v2 reports clean"})
	verifyPass(t, cs, 1)
	env = callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != true {
		t.Fatalf("close on fresh reports should succeed: %v", env)
	}
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("complete after fresh-report ship should succeed: %v", env)
	}
}

func TestTaskReadShowsReviewLog(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1)

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	reports, ok := read["review_reports"].([]any)
	if !ok || len(reports) != len(store.ValidCheckers) {
		t.Fatalf("review_reports = %v, want one entry per roster checker", read["review_reports"])
	}
	first := reports[0].(map[string]any)
	if first["round"].(float64) != 1 || first["report"] != "no findings" {
		t.Errorf("first report = %v, want round 1 with its report text", first)
	}
	decisions, ok := read["review_decisions"].([]any)
	if !ok || len(decisions) != 1 {
		t.Fatalf("review_decisions = %v, want 1 entry", read["review_decisions"])
	}
	if d := decisions[0].(map[string]any); d["decision"] != "ship" {
		t.Errorf("decision = %v, want ship", d)
	}
}

func TestTaskReadShowsVerifyRuns(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})

	// A fresh task has the key present but empty ([]), like drift_checks and
	// review_scopes — a reader never distinguishes "no runs" from "field absent".
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	runs, ok := read["verify_runs"].([]any)
	if !ok {
		t.Fatalf("verify_runs = %v, want an empty array on a fresh task", read["verify_runs"])
	}
	if len(runs) != 0 {
		t.Fatalf("verify_runs on a fresh task = %v, want no entries", runs)
	}

	toGreen(t, cs, 1)
	verifyPass(t, cs, 1)

	read = callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	runs, ok = read["verify_runs"].([]any)
	if !ok || len(runs) != 1 {
		t.Fatalf("verify_runs = %v, want 1 entry", read["verify_runs"])
	}
	first := runs[0].(map[string]any)
	if first["tier"] != "static" || first["verdict"] != "pass" {
		t.Errorf("verify run entry = %v, want the recorded static pass", first)
	}
	if first["residual"] != "none" || first["evidence"] != "go test ./... green" {
		t.Errorf("verify run entry = %v, want the recorded residual and evidence", first)
	}
	if id, ok := first["stage_log_id"].(float64); !ok || id <= 0 {
		t.Errorf("stage_log_id = %v, want a positive id", first["stage_log_id"])
	}
	if created, _ := first["created_at"].(string); created == "" {
		t.Errorf("created_at = %v, want a non-empty timestamp", first["created_at"])
	}
}
