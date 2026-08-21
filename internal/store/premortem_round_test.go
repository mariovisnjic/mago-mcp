package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Task 142 round 2 — the defect round 1 shipped, and the reason this feature
// exists.
//
// Round 1's gate keyed on (task_id, stage_log_id) alone, and asserted in three
// places that "a pre-mortem can never satisfy a later revise than its own"
// because "the advance moves the head". That is FALSE: a review_close(revise)
// writes no stage_log row, so CONSECUTIVE REVISES SHARE A HEAD. Round 1's
// pre-mortem then pre-pays round 2's gate and the second fix is implemented
// un-attacked — the exact failure the gate exists to prevent, reached by valid
// input. Not hypothetical: four consecutive-revise-at-one-head pairs already
// exist in mago's own history (tasks 4, 74, 134, 138).
//
// Go and the trigger agreed, so this was never a split gate — it was one
// predicate wrong in both copies. The fix is the ROUND KEY:
//
//	round = (SELECT COUNT(*) + 1 FROM review_decisions WHERE task_id = ?)
//
// i.e. a pre-mortem satisfies the gate only while it is the one for the round
// now in progress. Deliberately NOT `p.id > MAX(review_decisions.id)`: those are
// two independent AUTOINCREMENT sequences, and on the live store
// review_decisions is already past 213 while premortems has no rows at all, so
// the first ~213 pre-mortems would be refused forever.
//
// These tests are the SIBLINGS of premortem_gate_test.go's — that file's
// TestPremortemAtOlderHeadDoesNotSatisfyGate moves the head between the two
// revises, which is precisely why it missed this case.

// twiceRevisedAtOneHead is the fixture the whole file turns on: round 1 closes
// revise, its pre-mortem lands, and then round 2 ALSO closes revise without any
// stage move — the shape a revise whose fix needed no code change produces.
// Returns the head both revises share.
//
// The premise is asserted, not assumed: if the head moved between the two
// closes, every test below would be testing the already-covered case instead of
// this one, and would pass vacuously.
func twiceRevisedAtOneHead(t *testing.T) (*Store, context.Context, int64) {
	t.Helper()
	st, ctx := revisedTask(t) // round 1 closed revise
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	insertPremortem(t, st, ctx, "fail") // round 1's pre-mortem: round 2, this head

	// Round 2 runs and closes revise at the SAME head — no advance, because the
	// fix it asked for needed no code change.
	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
		t.Fatalf("close round 2 as revise: %v", err)
	}

	after, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	if after != head {
		t.Fatalf("the head moved across two revise closes (%d -> %d) — this fixture exists because it does "+
			"NOT, and with a moved head every assertion in this file tests the already-covered case", head, after)
	}
	var decisions int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM review_decisions WHERE task_id = 1`).Scan(&decisions); err != nil {
		t.Fatalf("count decisions: %v", err)
	}
	if decisions != 2 {
		t.Fatalf("review_decisions = %d, want 2 — the fixture needs two revise closes on the record", decisions)
	}
	return st, ctx, head
}

// R2a — the defect itself. Round 1's pre-mortem must not clear round 2's gate.
func TestSecondReviseAtOneHeadStillNeedsItsOwnPremortem(t *testing.T) {
	st, ctx, _ := twiceRevisedAtOneHead(t)

	_, err := st.AdvanceStage(ctx, 1, "red", "implementing the second fix")
	if err == nil {
		t.Fatal("advance green->red after a SECOND revise at the same head: err = nil — round 1's pre-mortem " +
			"pre-paid round 2's gate, so the second fix gets implemented un-attacked")
	}
	// The SENTINEL, not the message. The trigger's abort text contains
	// "premortem" too, so a text match here is satisfied by the BACKSTOP: revert
	// the Go predicate to head-only and leave the trigger round-keyed and a
	// text-matching version of this test stays green, moving the only real
	// detection two packages away to the MCP layer. errors.Is fails in the
	// package the predicate lives in.
	if !errors.Is(err, ErrNoPremortem) {
		t.Errorf("refusal = %v, want ErrNoPremortem from the Go gate — a trigger abort would also carry the "+
			"word \"premortem\", which is exactly what this assertion must not accept", err)
	}

	task, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Stage != "green" {
		t.Errorf("stage after the refused advance = %q, want green", task.Stage)
	}
}

// R2b — the DB backstop in the same state. Go and the trigger were wrong
// together, so fixing only the Go predicate leaves a raw write able to do what
// the app refuses: the split-gate class this repo names. A fix landing at one
// site and not the other fails here.
func TestRedGateBackstopAbortsOnASecondReviseAtOneHead(t *testing.T) {
	st, ctx, _ := twiceRevisedAtOneHead(t)

	_, err := st.db.ExecContext(ctx, `UPDATE tasks SET stage = 'red' WHERE id = 1`)
	if err == nil {
		t.Fatal("raw stage flip to red after a second revise at the same head landed: err = nil, " +
			"want the tasks_red_needs_premortem trigger to abort")
	}
	if !strings.Contains(err.Error(), "premortem") {
		t.Errorf("backstop refusal = %v, want it to name the premortem gate", err)
	}
}

// R2c — RECOVERY SYMMETRY: the refusal must be clearable, and clearable by the
// obvious act. A gate that refuses in a state where a pre-mortem cannot be
// recorded is a deadlock — the task would be stuck at green forever, since a
// revise close cannot be undone. Pinned here so no future tightening of the
// round key can introduce one.
//
// It asserts the whole cycle — refuse, record, advance — so it is red today at
// the first step and a live no-deadlock guard afterwards.
func TestSecondPremortemRecoversTheGateAtOneHead(t *testing.T) {
	st, ctx, head := twiceRevisedAtOneHead(t)

	if _, err := st.AdvanceStage(ctx, 1, "red", "too early"); !errors.Is(err, ErrNoPremortem) {
		t.Fatalf("precondition: the advance should be refused by the Go gate before the second pre-mortem "+
			"lands: err = %v, want ErrNoPremortem", err)
	}

	// The window is still open — reviseCurrent is true, the newest decision being
	// a revise at this head — so the write is accepted.
	p, err := st.RecordPremortem(ctx, 1, "fail",
		"1 lock mu; 2 mark(); 3 if stopped -> unmark, refuse",
		"attacked the second fix's ordering and found the same shadowing bug")
	if err != nil {
		t.Fatalf("RecordPremortem after a second revise at one head: %v — refusing the advance while "+
			"refusing the record too is a deadlock, and a revise close cannot be undone", err)
	}
	if p.Round != 3 {
		t.Errorf("recorded round = %d, want 3 — the round it PREPARES, which is COUNT(decisions)+1 and the "+
			"very key the gate matches on", p.Round)
	}
	if p.StageLogID != head {
		t.Errorf("recorded head = %d, want %d", p.StageLogID, head)
	}

	if _, err := st.AdvanceStage(ctx, 1, "red", "implementing the second fix"); err != nil {
		t.Fatalf("advance after the second pre-mortem landed: %v", err)
	}
}

// R2d — the round column's meaning, stated as a test. Round 1's gate treated
// `round` as inert provenance; the fix makes it load-bearing, so what it counts
// stops being a comment and becomes a contract: the round the pre-mortem
// PREPARES, one more than the closed rounds behind it.
func TestPremortemRoundIsTheRoundItPrepares(t *testing.T) {
	st, ctx := revisedTask(t)

	first, err := st.RecordPremortem(ctx, 1, "pass", "1 the first fix", "attacked it")
	if err != nil {
		t.Fatalf("first premortem: %v", err)
	}
	if first.Round != 2 {
		t.Errorf("first pre-mortem round = %d, want 2 (one closed round behind it)", first.Round)
	}

	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
		t.Fatalf("close round 2 as revise: %v", err)
	}

	second, err := st.RecordPremortem(ctx, 1, "pass", "1 the second fix", "attacked it")
	if err != nil {
		t.Fatalf("second premortem: %v", err)
	}
	if second.Round != 3 {
		t.Errorf("second pre-mortem round = %d, want 3 — two closed rounds behind it", second.Round)
	}
	if second.StageLogID != first.StageLogID {
		t.Errorf("the two pre-mortems are at different heads (%d, %d) — this fixture's whole point is that "+
			"they share one, so `round` is the ONLY key that separates them",
			first.StageLogID, second.StageLogID)
	}
}
