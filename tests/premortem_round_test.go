package tests

import (
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 142 round 2, end to end: the same defect and the same read-path
// consequences, driven through the real MCP tool surface rather than the store
// API — which is how three review seats independently reproduced it.
//
// A review_close(revise) writes no stage_log row, so consecutive revises share a
// head. Round 1's gate keyed on head alone, so round 1's pre-mortem cleared
// round 2's gate. The fix keys on the round in progress as well.

// twiceRevisedAtOneHead runs two revise rounds back to back with no stage move
// between them, and asserts the premise the whole file rests on: the head did
// not change. Returns that head.
func twiceRevisedAtOneHead(t *testing.T, cs *mcp.ClientSession, id float64) float64 {
	t.Helper()
	reviseRound(t, cs, id, "round 1: fix the ordering")
	head := headOf(t, cs, id)
	if env := recordPremortem(t, cs, id, "fail"); env["ok"] != true {
		t.Fatalf("round 1's premortem: %v", env)
	}
	// Round 2 at the SAME head — the shape a revise needing no code change makes.
	reviseRound(t, cs, id, "round 2: fix it again")
	if after := headOf(t, cs, id); after != head {
		t.Fatalf("the head moved across two revise closes (%v -> %v) — this fixture exists because it does "+
			"NOT, and with a moved head every assertion here tests the already-covered case", head, after)
	}
	return head
}

// headOf reads the task's current stage head from the reply envelope's anchor.
func headOf(t *testing.T, cs *mcp.ClientSession, id float64) float64 {
	t.Helper()
	read := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": id, "detail": "manifest", "sections": []string{"stage_log"}})
	head, ok := read["stage_head"].(float64)
	if !ok {
		t.Fatalf("task_read stage_head = %v, want a number", read["stage_head"])
	}
	return head
}

// premortemRows returns the premortems section at one detail level.
func premortemRows(t *testing.T, cs *mcp.ClientSession, id float64, detail string) []any {
	t.Helper()
	read := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": id, "detail": detail, "sections": []string{"premortems"}})
	if read["ok"] != true {
		t.Fatalf("task_read(detail=%s): %v", detail, read)
	}
	rows, _ := read["premortems"].([]any)
	return rows
}

// E12 (R2) — the defect, end to end. task_advance to red after a SECOND revise
// at one head must be refused, and the refusal must be clearable by recording
// the pre-mortem that round actually owes (recovery symmetry, no deadlock).
func TestSecondReviseAtOneHeadRefusesRedThenRecovers(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "two revises, one head")
	twiceRevisedAtOneHead(t, cs, 1)

	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestSecondFix"})
	if env["ok"] != false {
		t.Fatalf("advance to red after a second revise at one head: %v — round 1's pre-mortem pre-paid "+
			"round 2's gate, so the second fix gets implemented un-attacked", env)
	}
	if env["reason"] != "no-premortem" {
		t.Errorf("reason = %v, want %q", env["reason"], "no-premortem")
	}

	// The window is still open, so the refusal is clearable by the obvious act.
	env = recordPremortem(t, cs, 1, "fail")
	if env["ok"] != true {
		t.Fatalf("premortem_record after a second revise at one head: %v — refusing the advance AND the "+
			"record is a deadlock, and a revise close cannot be undone", env)
	}
	if env["round"] != float64(3) {
		t.Errorf("recorded round = %v, want 3 — the round it prepares, and the key the gate matches on", env["round"])
	}

	env = callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestSecondFix"})
	if env["ok"] != true {
		t.Fatalf("advance after the second pre-mortem landed: %v", env)
	}
}

// E13 (R3) — GREEN PIN: in the ordinary window the pre-mortem IS operative, so
// the default read shows it. The mask fix must not overshoot into hiding the row
// the gate is currently consulting.
func TestPremortemOperativeInTheWindow(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "operative in window")
	reviseRound(t, cs, 1, "fix it")
	if env := recordPremortem(t, cs, 1, "fail"); env["ok"] != true {
		t.Fatalf("premortem_record: %v", env)
	}

	if rows := premortemRows(t, cs, 1, "operative"); len(rows) != 1 {
		t.Errorf("operative premortems = %d rows, want 1 — the gate is consulting this row right now", len(rows))
	}
}

// E14 (R3) — the read-path half of the same defect, and the site all three
// review seats missed. The operative mask is head-keyed too, so after a second
// revise at one head the STALE pre-mortem still reads as operative: the default
// task_read tells the next reader the round's pre-mortem is done when the gate
// (once fixed) refuses on the very same rows.
func TestStalePremortemNotOperativeAfterASecondRevise(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "stale not operative")
	twiceRevisedAtOneHead(t, cs, 1)

	if rows := premortemRows(t, cs, 1, "operative"); len(rows) != 0 {
		t.Errorf("operative premortems = %d rows, want 0 — round 1's pre-mortem no longer satisfies anything, "+
			"and a read that still calls it operative contradicts the gate", len(rows))
	}
	// The row is not deleted, only no longer operative — the record survives.
	if rows := premortemRows(t, cs, 1, "full"); len(rows) != 1 {
		t.Errorf("full premortems = %d rows, want 1 — the stale row stays for audit", len(rows))
	}
}

// E15 (R3, coverage F2) — GREEN PIN that kills a newestAtHead substitution. The
// gate is EXISTS over (head, round) and reads no verdict, so two pre-mortems in
// one window are BOTH what it consults: re-recording after the sketch changed
// adds to the record rather than superseding. A fix that reached for
// newestAtHead — the obvious neighbour, and wrong — passes every other test here
// and fails this one.
func TestTwoPremortemsAtOneHeadAndRoundAreBothOperative(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "two premortems one window")
	reviseRound(t, cs, 1, "fix it")
	for i, verdict := range []string{"fail", "pass"} {
		if env := recordPremortem(t, cs, 1, verdict); env["ok"] != true {
			t.Fatalf("premortem_record #%d: %v", i+1, env)
		}
	}

	rows := premortemRows(t, cs, 1, "operative")
	if len(rows) != 2 {
		t.Errorf("operative premortems = %d rows, want 2 — both are in the round the gate is consulting, so "+
			"neither supersedes the other; only newestAtHead would drop one", len(rows))
	}
}

// E16 (R2) — the roster is untouched by any of this. A second revise at one head
// means round 3 opens at that head, and its roster is still the full four: the
// round key the gate gains must not leak into what the REVIEW demands.
func TestSecondReviseAtOneHeadLeavesTheRosterIntact(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "roster intact")
	twiceRevisedAtOneHead(t, cs, 1)

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1, "detail": "manifest"})
	roster, _ := read["required_roster"].([]any)
	if len(roster) != len(store.ValidCheckers) {
		t.Errorf("required_roster = %v, want the full %d-seat roster", roster, len(store.ValidCheckers))
	}
	if got := read["round"]; got != float64(3) {
		t.Errorf("round = %v, want 3 after two revise closes", got)
	}
}

// E17 (R5) — the invariant the comments asserted falsely is what cost round 1,
// so the corrected claim gets a test rather than another confident sentence: the
// refusal names the ROUND as what is missing, not merely the head. A reader who
// has already recorded one pre-mortem at this head needs to be told why it does
// not count.
func TestSecondReviseRefusalExplainsWhyTheEarlierPremortemDoesNotCount(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "refusal explains")
	twiceRevisedAtOneHead(t, cs, 1)

	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestSecondFix"})
	if env["ok"] != false {
		t.Fatalf("expected a refusal: %v", env)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "premortem_record") {
		t.Errorf("next = %q, want it to name premortem_record", next)
	}
	if !strings.Contains(strings.ToLower(next), "round") {
		t.Errorf("next = %q, want it to explain that the pre-mortem is per ROUND — a reader who already "+
			"recorded one at this head is otherwise told nothing about why it does not count", next)
	}
}
