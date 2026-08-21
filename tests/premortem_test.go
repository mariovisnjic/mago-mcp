package tests

import (
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 142, end to end: after review_close(revise) the protocol demands ONE
// cheap pre-mortem — an adversarial attack on the proposed fix, written as a
// sketch before any code exists — and task_advance back to 'red' is refused
// until it lands.
//
// Per Addendum 1 §1 the door is a DEDICATED tool, not a widened checker:
//
//	premortem_record(task_id, verdict, sketch, report)
//
// The brief's original "review_report(checker=\"premortem\")" bullet is
// withdrawn; AC1 is satisfied by SEPARATION, and
// TestReviewReportStillRejectsPremortemChecker below is the green pin that
// keeps it that way.
//
// This file is black-box (package tests): a brand-new tool is exercised through
// the real MCP wiring, which is the precedent task 93's finding_correct set.

// reviseRound runs a full round and closes it 'revise', leaving the task in the
// between-rounds window: still green, head unmoved, round advanced. A revise
// close needs no verify (verify is ship-only).
func reviseRound(t *testing.T, cs *mcp.ClientSession, id float64, notes string) map[string]any {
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
		"task_id": id, "proposal": "revise", "report": "one finding survives the screen"})
	if env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "revise", "notes": notes})
	if env["ok"] != true {
		t.Fatalf("review_close(revise) not ok: %v", env)
	}
	return env
}

// recordPremortem records the one pre-mortem the gate asks for.
func recordPremortem(t *testing.T, cs *mcp.ClientSession, id float64, verdict string) map[string]any {
	t.Helper()
	return callEnvelope(t, cs, "premortem_record", map[string]any{
		"task_id": id,
		"verdict": verdict,
		"sketch": "1 lock m.mu; 2 won := markRemoving(deleteFiles); " +
			"3 if won && deleteFiles && m.stopped { unmarkRemoving(); return errShutdown }; 4 Add(1); 5 unlock",
		"report": "Attacked the ordering. Hoisting step 3 above step 2 refuses unconditionally, so a " +
			"post-latch ask shadows a pre-latch winner whose delete Stop still joins — the refusal would lie.",
	})
}

// newGreenTask creates a task, opens its lane and walks it to green.
func newGreenTask(t *testing.T, cs *mcp.ClientSession, subject string) *mcp.ClientSession {
	t.Helper()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": subject})
	toGreen(t, cs, 1)
	return cs
}

// E1 (AC1, negative half): a pre-mortem belongs BETWEEN rounds. Inside an
// ordinary open round — no revise pending on the current code — it is refused,
// so the record can never be mistaken for a roster seat's report.
func TestPremortemRecordRejectedWithNoPendingRevise(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "no revise pending")
	driftPass(t, cs, 1)

	env := recordPremortem(t, cs, 1, "fail")
	if env["ok"] != false {
		t.Fatalf("premortem_record inside an ordinary open round: %v, want a refusal", env)
	}
	if env["reason"] != "no-pending-revise" {
		t.Errorf("reason = %v, want %q", env["reason"], "no-pending-revise")
	}
}

// E2 (AC3, negative half): revise -> red without a pre-mortem is REFUSED.
// Addendum 1 §2 resolved AC2's "refuse or warn" to refuse, so ok must be false
// and the stage must not move — an issues-only warning fails this test.
func TestReviseThenRedWithoutPremortemRefused(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "revise then red")
	reviseRound(t, cs, 1, "fix the ordering before the next round")

	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestOrdering"})
	if env["ok"] != false {
		t.Fatalf("task_advance to red after a revise with no pre-mortem: %v, want a refusal", env)
	}
	if env["reason"] != "no-premortem" {
		t.Errorf("reason = %v, want %q", env["reason"], "no-premortem")
	}
	if next, _ := env["next"].(string); !strings.Contains(next, "premortem_record") {
		t.Errorf("next = %q, want it to name premortem_record — a refusal must say how to clear itself", next)
	}

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["stage"] != "green" {
		t.Errorf("stage after the refused advance = %v, want green", read["stage"])
	}
}

// E3 (AC3, positive half): the full round trip — revise -> premortem -> red ->
// green -> a fresh review round that ships and completes.
func TestReviseToPremortemToRedToGreenRoundTrip(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "round trip")
	reviseRound(t, cs, 1, "fix the ordering")

	env := recordPremortem(t, cs, 1, "fail")
	if env["ok"] != true {
		t.Fatalf("premortem_record in the post-revise window: %v", env)
	}
	if env["task_id"] != float64(1) {
		t.Errorf("task_id = %v, want 1", env["task_id"])
	}
	if env["verdict"] != "fail" {
		t.Errorf("verdict = %v, want fail", env["verdict"])
	}

	env = callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestOrdering"})
	if env["ok"] != true {
		t.Fatalf("task_advance to red after a pre-mortem: %v", env)
	}
	env = callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "green", "evidence": "ok: TestOrdering"})
	if env["ok"] != true {
		t.Fatalf("task_advance to green: %v", env)
	}

	// A fresh round at the new head closes the task the ordinary way.
	reviewAndShip(t, cs, 1)
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("completion after the pre-mortem round trip: %v", env)
	}
}

// E4: a `fail` pre-mortem gates nothing by itself — the record is the point, so
// the gate opens on either verdict. Paired with E2 this discriminates a gate
// that wrongly demands a passing pre-mortem.
func TestPremortemFailUnlocksRed(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			cs := newTestClient(t)
			newGreenTask(t, cs, "verdict "+verdict)
			reviseRound(t, cs, 1, "fix it")
			if env := recordPremortem(t, cs, 1, verdict); env["ok"] != true {
				t.Fatalf("premortem_record(%s): %v", verdict, env)
			}
			env := callEnvelope(t, cs, "task_advance", map[string]any{
				"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestX"})
			if env["ok"] != true {
				t.Errorf("advance after a %q pre-mortem: %v", verdict, env)
			}
		})
	}
}

// E5: the argument contract. The sketch is the load-bearing half — an empty one
// is what makes a pre-mortem theatre — so it is refused like an empty report.
func TestPremortemRecordValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args map[string]any
	}{
		{"empty sketch", map[string]any{"task_id": float64(1), "verdict": "pass", "sketch": "  ", "report": "attacked it"}},
		{"empty report", map[string]any{"task_id": float64(1), "verdict": "pass", "sketch": "1 lock; 2 mark", "report": ""}},
		{"bad verdict", map[string]any{"task_id": float64(1), "verdict": "maybe", "sketch": "1 lock; 2 mark", "report": "attacked it"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := newTestClient(t)
			newGreenTask(t, cs, "validation")
			reviseRound(t, cs, 1, "fix it")

			env := callEnvelope(t, cs, "premortem_record", tc.args)
			if env["ok"] != false {
				t.Fatalf("premortem_record with %s: %v, want a refusal", tc.name, env)
			}
			if env["reason"] != "invalid-argument" {
				t.Errorf("reason = %v, want invalid-argument", env["reason"])
			}
		})
	}
}

// E6 (AC1, positive half — the SEPARATION that satisfies it). GREEN PIN, and it
// must stay green: Addendum 1 §1 withdrew the widened-checker door, so
// review_report keeps rejecting 'premortem' and ValidCheckers keeps exactly
// four names. If this ever goes red, the roster isolation the whole class sweep
// rests on has been traded away.
func TestReviewReportStillRejectsPremortemChecker(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "separation")
	reviseRound(t, cs, 1, "fix it")

	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "premortem", "verdict": "fail", "report": "attacked the sketch"})
	if env["ok"] != false {
		t.Fatalf("review_report(checker=premortem): %v, want a refusal — the pre-mortem is not a roster seat", env)
	}
	if env["reason"] != "invalid-argument" {
		t.Errorf("reason = %v, want invalid-argument", env["reason"])
	}
	for _, c := range store.ValidCheckers {
		if c == "premortem" {
			t.Fatal("ValidCheckers gained 'premortem' — separation was traded for widening")
		}
	}
	if len(store.ValidCheckers) != 4 {
		t.Errorf("ValidCheckers = %v, want exactly the four roster seats", store.ValidCheckers)
	}
}

// E7 — the read-path class-sweep case (freshness.go:108 operativeRound). That
// rule is "the highest round with a report at the current head", and after a
// revise close the head has NOT moved, so a pre-mortem filed as a round-N+1
// review report would flip the operative round forward and mask out every
// round-N report — emptying the default read at exactly the moment the fixer
// needs the round that just failed.
func TestPremortemKeepsThePriorRoundOperative(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "operative round")
	reviseRound(t, cs, 1, "fix it")
	if env := recordPremortem(t, cs, 1, "fail"); env["ok"] != true {
		t.Fatalf("premortem_record: %v", env)
	}

	read := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": 1, "detail": "operative", "sections": []string{"review_reports"}})
	if read["ok"] != true {
		t.Fatalf("task_read: %v", read)
	}
	if got := read["operative_round"]; got != float64(1) {
		t.Errorf("operative_round = %v, want 1 — a pre-mortem must not advance it", got)
	}
	reports, _ := read["review_reports"].([]any)
	if len(reports) != len(store.ValidCheckers) {
		t.Errorf("operative review_reports = %d rows, want %d — round 1's reports are what the fixer reads, "+
			"and a pre-mortem must not mask them", len(reports), len(store.ValidCheckers))
	}
}

// E8 — end-to-end roster isolation: a pre-mortem in the window must not count
// toward the NEXT round's roster completeness. Three roster seats plus a
// pre-mortem is still an incomplete round.
func TestPremortemDoesNotCountTowardTheNextRoster(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "roster isolation")
	reviseRound(t, cs, 1, "fix it")
	if env := recordPremortem(t, cs, 1, "pass"); env["ok"] != true {
		t.Fatalf("premortem_record: %v", env)
	}

	// Round 2 at the same head (a revise whose fix needed no code change).
	for _, checker := range []string{"security", "validity", "coverage"} {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": checker, "verdict": "pass", "report": "no findings"})
		if env["ok"] != true {
			t.Fatalf("review_report %s: %v", checker, env)
		}
	}
	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "screened"})
	if env["ok"] != false {
		t.Fatalf("consolidation over 3 roster seats + a pre-mortem: %v, want incomplete-review", env)
	}
	if env["reason"] != "incomplete-review" {
		t.Errorf("reason = %v, want incomplete-review — the pre-mortem must not stand in for the refuter", env["reason"])
	}
}

// E9: review_close(revise)'s next hint names the new step (Scope, bullet 4).
// The hint is the one reply the next round's reader is guaranteed to see, so a
// gate whose recovery path is undocumented there is a gate the lead will hit
// blind. The existing finding_list pointer must survive alongside it.
func TestReviewCloseReviseNextNamesPremortem(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "revise hint")
	env := reviseRound(t, cs, 1, "fix the ordering")

	next, _ := env["next"].(string)
	if !strings.Contains(next, "premortem_record") {
		t.Errorf("review_close(revise) next = %q, want it to name premortem_record", next)
	}
	if !strings.Contains(next, "finding_list") {
		t.Errorf("review_close(revise) next = %q, want the finding_list pointer kept", next)
	}
}

// E10: the tool surface documents itself — the description and the input schema
// are the only documentation an agent ever sees.
func TestPremortemToolTextsNameTheStep(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	tools := advertised(t, cs)

	tool, ok := tools["premortem_record"]
	if !ok {
		t.Fatal("premortem_record is not advertised — the pre-mortem step has no door")
	}
	desc := strings.ToLower(tool.Description)
	for _, want := range []string{"revise", "sketch"} {
		if !strings.Contains(desc, want) {
			t.Errorf("premortem_record description does not mention %q: %q", want, tool.Description)
		}
	}
	schema := toolSchema(t, tool)
	props, _ := schema["properties"].(map[string]any)
	for _, field := range []string{"task_id", "verdict", "sketch", "report"} {
		if _, ok := props[field]; !ok {
			t.Errorf("premortem_record input schema is missing %q", field)
		}
	}

	// The gate must be discoverable from the tool that trips it, too.
	if advance, ok := tools["task_advance"]; ok {
		if !strings.Contains(strings.ToLower(advance.Description), "pre-mortem") &&
			!strings.Contains(strings.ToLower(advance.Description), "premortem") {
			t.Errorf("task_advance description does not mention the pre-mortem gate: %q", advance.Description)
		}
	}
}

// E11 (AC4): a task that never closes revise is untouched — the ordinary walk
// to a ship and a completion, plus the green->red that opens a second TDD
// cycle. GREEN PIN.
func TestExistingFlowsUnaffectedByThePremortemGate(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "untouched")

	// A second TDD cycle with no decision on record: ungated.
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestSecondCycle"})
	if env["ok"] != true {
		t.Fatalf("green->red with no review decision must stay ungated: %v", env)
	}
	env = callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "green", "evidence": "ok: TestSecondCycle"})
	if env["ok"] != true {
		t.Fatalf("red->green: %v", env)
	}

	reviewAndShip(t, cs, 1)
	env = callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != true {
		t.Fatalf("ordinary completion: %v", env)
	}
}
