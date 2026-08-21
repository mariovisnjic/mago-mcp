package tests

import (
	"fmt"
	"strings"
	"testing"
)

// Task 85 end-to-end through the MCP tools: a revise round's roster must derive
// from the round's DELTA and carry forward any seat that failed the previous
// round, instead of re-deriving the full panel from the ever-growing cumulative
// lane diff. Both tests RUN against today's code and FAIL — one on wrong
// behavior (the carried seat is dropped), one on the tool contract (the new
// delta_numstat input is not yet accepted).

// TestReviewScopeCarriesForwardFailedSeat uses only fields today's tool already
// accepts (task_id, numstat), so it runs today and fails on BEHAVIOR: coverage
// failed round 1, but a small round-2 cumulative drops it. GREEN carries it
// forward.
func TestReviewScopeCarriesForwardFailedSeat(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Round 1: coverage FAILS; the round closes revise.
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "no findings"})
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "validity", "verdict": "pass", "report": "no findings"})
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "fail", "report": "criterion 3 uncovered"})
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "refuter", "verdict": "pass", "report": "tried and could not"})
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "revise", "report": "coverage failed"})
	closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "revise", "notes": "fix criterion 3"})
	if closed["ok"] != true {
		t.Fatalf("round-1 revise close: %v", closed)
	}

	// Round 2: a SMALL cumulative — by size alone this is security+validity and
	// drops coverage. Coverage failed round 1, so it must carry forward.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"})
	if scope["ok"] != true {
		t.Fatalf("round-2 scope: %v", scope)
	}
	if roster := fmt.Sprintf("%v", scope["roster"]); !strings.Contains(roster, "coverage") {
		t.Fatalf("round-2 roster = %v, want coverage carried forward from its round-1 fail (criterion 11)", scope["roster"])
	}
	if why, _ := scope["why"].(string); !strings.Contains(why, "coverage: failed round 1") {
		t.Errorf("why = %q, want the per-seat reason %q (criterion 12)", scope["why"], "coverage: failed round 1")
	}
}

// TestReviewScopeRoundDeltaNarrows declares a round-2 delta via the new
// delta_numstat input. Against today's code the field is rejected by the tool's
// argument schema (additionalProperties: false), so the call fails today; GREEN
// adds the field and derives the roster from the delta.
func TestReviewScopeRoundDeltaNarrows(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Round 1: a large cumulative -> full; all seats pass; close revise (no
	// carry-forward, so round 2's roster is the delta's class alone).
	big := "120\t40\tinternal/store/store.go\n80\t10\tinternal/tools/lane.go\n30\t5\tinternal/dashboard/dashboard.go"
	callEnvelope(t, cs, "review_scope", map[string]any{"task_id": 1, "numstat": big})
	for _, c := range []string{"security", "validity", "coverage", "refuter"} {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "revise", "report": "one small item to fix"})
	callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "revise", "notes": "one small fix"})

	// Round 2: the cumulative is still large, but the round's DELTA is one small
	// file (a subset of the cumulative). The roster derives from the delta.
	//
	// Since task 146 the delta's class SPLITS into tiers: every size seat passed
	// round 1 and the delta stays inside the files that round declared, so
	// security and validity go optional and the refuter holds the never-empty
	// floor as the one required seat. The class is unchanged — the tier is a
	// demand split, not a size change.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":           1,
		"numstat":           big,
		"delta_numstat":     "3\t1\tinternal/store/store.go",
		"delta_name_status": "M\tinternal/store/store.go"})
	if scope["ok"] != true || scope["class"] != "small" {
		t.Fatalf("round-2 small delta over a large cumulative: want class small (delta-derived), got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 1 || roster[0] != "refuter" {
		t.Fatalf("round-2 roster = %v, want [refuter] — the delta's class minus the seats its pass-history "+
			"made optional, with the refuter holding the floor (task 146)", scope["roster"])
	}
	optional, _ := scope["optional_roster"].([]any)
	if len(optional) != 2 || optional[0] != "security" || optional[1] != "validity" {
		t.Fatalf("round-2 optional_roster = %v, want [security validity]", scope["optional_roster"])
	}
}
