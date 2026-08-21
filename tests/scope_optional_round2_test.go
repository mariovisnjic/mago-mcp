package tests

import (
	"testing"
)

// Task 146, round 2, end-to-end through the MCP tools — the two suppressions a
// caller can see at the tool surface, pinned behaviorally against the round-1
// lane code (no new symbol; both FAIL today on wrong answers).
//
// Finding 271: a class-escalating delta (small prior, full delta) must not
// excuse previously-passed seats. Finding 272 (precondition): the tier "needs
// delta_name_status" — a numstat-only delta earns no tier, while the size
// narrowing it always powered stands.

// TestReviewScopeClassEscalationSuppressesOptional — finding 271 at the tool
// surface: round 1 is small and all four seats pass; round 2's delta is a
// 500-line rewrite of the cleared file, honestly declared M, classifying FULL.
// Every seat holds a prior pass, so only the class comparison can refuse — the
// reply must demand the whole full roster and tag nothing optional.
func TestReviewScopeClassEscalationSuppressesOptional(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	scopedReviseRound1(t, cs, 1, "3\t1\tinternal/store/store.go", "") // small, all pass

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":           1,
		"numstat":           "300\t200\tinternal/store/store.go",
		"delta_numstat":     "300\t200\tinternal/store/store.go",
		"delta_name_status": "M\tinternal/store/store.go"})
	if scope["ok"] != true {
		t.Fatalf("round-2 scope: %v", scope)
	}
	if optional := seatList(scope["optional_roster"]); len(optional) != 0 {
		t.Errorf("optional_roster = %v, want none — the delta classifies FULL after a SMALL round 1 "+
			"(finding 271): the required roster must never shrink as the delta grows", optional)
	}
	required := seatList(scope["roster"])
	if len(required) != 4 {
		t.Errorf("roster = %v, want all four seats required — a class the prior round never carried has "+
			"cleared nothing", scope["roster"])
	}
}

// TestReviewScopeNumstatOnlyDeltaEarnsNoTier — finding 272's precondition at
// the tool surface: the same small revise that earns the tier when the delta's
// name-status is declared earns NOTHING when it is omitted — an A and an M are
// indistinguishable in numstat counts, so the proof of "no new files" simply
// does not exist. The size narrowing (which never needed that proof) stands.
func TestReviewScopeNumstatOnlyDeltaEarnsNoTier(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	scopedReviseRound1(t, cs, 1, "3\t1\tinternal/store/store.go", "") // small, all pass

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":       1,
		"numstat":       "3\t1\tinternal/store/store.go",
		"delta_numstat": "1\t1\tinternal/store/store.go"})
	if scope["ok"] != true {
		t.Fatalf("round-2 scope: %v", scope)
	}
	if optional := seatList(scope["optional_roster"]); len(optional) != 0 {
		t.Errorf("optional_roster = %v, want none — no delta_name_status was declared, and the tier needs "+
			"it (finding 272): the brief's own precondition", optional)
	}
	required := seatList(scope["roster"])
	if len(required) != 3 || required[0] != "security" || required[1] != "validity" || required[2] != "refuter" {
		t.Errorf("roster = %v, want the delta class's [security validity refuter] all required — the size "+
			"narrowing stands; only the tier needs the name-status proof", scope["roster"])
	}
}
