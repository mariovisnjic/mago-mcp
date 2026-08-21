package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Task 142: the red-advance gate. After review_close(revise), task_advance to
// 'red' is REFUSED until a pre-mortem — an adversarial attack on the proposed
// fix, written as a sketch before any code — is recorded at the current head.
// Addendum 1 §2 resolves AC2's "refuse or warn" to REFUSE, uniformly: the
// gate's arming condition is "the newest review_decision is a revise at the
// current head", so a task that could take the warning branch does not exist.
//
// The two predicates, stated once here because every test below is a corner of
// them:
//
//	reviseCurrent    := MAX(id) review_decision has decision='revise'
//	                    AND stage_log_id = stageHead      (shipCurrent's shape, review.go:332)
//	premortemAtHead  := EXISTS(premortems WHERE task_id
//	                    AND stage_log_id = stageHead
//	                    AND round = COUNT(review_decisions)+1)
//	gate fires       ⟺ to=='red' && cur=='green' && reviseCurrent && !premortemAtHead
//
// The round key in the second predicate is not decoration and is not optional: a
// review_close(revise) writes no stage_log row, so consecutive revises SHARE a
// head and only the round tells the second revise's pre-mortem from the first's.
// Written head-only here — as it was in round 1 of this task — the formula reads
// as if one pre-mortem could pay for every later revise, which is the defect that
// cost a full four-seat round. premortem_round_test.go is this file's sibling and
// covers exactly the shared-head corner the tests below do not.
//
// White-box (package store) so the raw row and the head it is pinned to are
// both visible, following reround_test.go's precedent. Helpers scopedGreenTask
// (scope_test.go) and closeableReviseRound (reround_test.go) are reused rather
// than restated.
//
// Assertions about the GO gate match the sentinel (errors.Is ErrNoPremortem);
// only the trigger backstop matches on message text, because a RAISE(ABORT)
// surfaces as a driver error with no sentinel. Matching the Go gate on text was
// its own gap: the trigger's abort message also contains "premortem", so a
// text-matching test passed while the Go predicate was reverted to head-only.

// revisedTask returns a task standing at green whose round 1 just closed
// 'revise' — the exact between-rounds state the gate arms in. The head has NOT
// moved: a revise close writes no stage_log row, which is what makes the
// window head-stable.
func revisedTask(t *testing.T) (*Store, context.Context) {
	t.Helper()
	st := scopedGreenTask(t)
	ctx := context.Background()
	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
		t.Fatalf("close round as revise: %v", err)
	}
	return st, ctx
}

// insertPremortem writes one pre-mortem row at the task's CURRENT head by raw
// SQL. Raw rather than through a store method on purpose: it proves the gate is
// satisfied by the ROW, independent of whatever the writer does, and it keeps
// this file compiling before RecordPremortem exists. The column list is the
// contract premortem_migration_test.go pins.
func insertPremortem(t *testing.T, st *Store, ctx context.Context, verdict string) {
	t.Helper()
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	var round int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) + 1 FROM review_decisions WHERE task_id = 1`).Scan(&round); err != nil {
		t.Fatalf("derive round: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO premortems (task_id, round, verdict, sketch, report, stage_log_id)
		 VALUES (1, ?, ?, ?, ?, ?)`,
		round, verdict,
		"1 lock mu; 2 if stopped -> refuse; 3 mark(); 4 Add(1); 5 unlock",
		"attacked the ordering: step 2 before step 3 strands nothing, but a post-latch ask shadows a live claimed delete",
		head); err != nil {
		t.Fatalf("insert premortem: %v", err)
	}
}

// C1 (AC2, AC3-negative): the gate itself. Today the advance simply succeeds.
func TestAdvanceToRedRefusedAfterReviseWithoutPremortem(t *testing.T) {
	st, ctx := revisedTask(t)

	_, err := st.AdvanceStage(ctx, 1, "red", "new failing test for the fix")
	if err == nil {
		t.Fatal("advance green->red after a revise close with no pre-mortem: err = nil, want the premortem refusal")
	}
	// The SENTINEL, not the message: the trigger's abort text also contains
	// "premortem", so a text match here is satisfied by the backstop and cannot
	// tell a working Go gate from a reverted one.
	if !errors.Is(err, ErrNoPremortem) {
		t.Errorf("refusal = %v, want ErrNoPremortem from the Go gate", err)
	}

	// The refusal must be a real refusal: the stage did not move and no
	// stage_log row landed, so the head the pre-mortem will pin to is intact.
	task, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Stage != "green" {
		t.Errorf("stage after a refused advance = %q, want green", task.Stage)
	}
}

// C2 (AC2, AC3-positive): one pre-mortem at the current head satisfies it.
func TestAdvanceToRedAllowedAfterPremortemAtHead(t *testing.T) {
	st, ctx := revisedTask(t)
	before, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	insertPremortem(t, st, ctx, "fail")

	task, err := st.AdvanceStage(ctx, 1, "red", "new failing test for the fix")
	if err != nil {
		t.Fatalf("advance green->red with a pre-mortem at the head: %v", err)
	}
	if task.Stage != "red" {
		t.Errorf("stage = %q, want red", task.Stage)
	}
	after, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	if after == before {
		t.Error("the head did not move on a successful advance")
	}
}

// C3: a 'fail' pre-mortem gates nothing by itself (original Scope, restated in
// Addendum 1 §4) — the gate predicate never reads verdict, so the record, not
// the verdict, is what unlocks. Paired with C2 this discriminates a gate that
// wrongly demands a passing pre-mortem.
func TestPremortemFailVerdictStillSatisfiesGate(t *testing.T) {
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			st, ctx := revisedTask(t)
			insertPremortem(t, st, ctx, verdict)
			if _, err := st.AdvanceStage(ctx, 1, "red", "failing test"); err != nil {
				t.Errorf("advance with a %q pre-mortem: %v", verdict, err)
			}
		})
	}
}

// C4: the HEAD half of the pin, and only that half. A pre-mortem written before
// a loop-back must not unlock the revise on the other side of it: this fixture
// moves the head between the two revises, so without the stage_log_id clause the
// gate would become once-per-task.
//
// It does NOT show that a pre-mortem can only ever satisfy its own revise — the
// justification this comment used to give, and the false invariant that cost
// round 1. Two consecutive revises with no loop-back between them share a head,
// and the ROUND half of the pin is what separates those;
// premortem_round_test.go covers that corner, which this fixture steps over by
// construction.
func TestPremortemAtOlderHeadDoesNotSatisfyGate(t *testing.T) {
	st, ctx := revisedTask(t)
	insertPremortem(t, st, ctx, "pass")
	if _, err := st.AdvanceStage(ctx, 1, "red", "failing test"); err != nil {
		t.Fatalf("first advance: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "green", "passing"); err != nil {
		t.Fatalf("back to green: %v", err)
	}
	if _, err := st.RecordDrift(ctx, 1, "pass", "no drift at the new head"); err != nil {
		t.Fatalf("drift at the new head: %v", err)
	}
	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
		t.Fatalf("close round 2 as revise: %v", err)
	}

	if _, err := st.AdvanceStage(ctx, 1, "red", "second fix"); !errors.Is(err, ErrNoPremortem) {
		t.Fatalf("round 2's advance accepted round 1's pre-mortem: err = %v, want ErrNoPremortem", err)
	}
}

// C5 (AC4): existing flows are untouched. The whole TDD walk with no revise
// close anywhere, plus the green->red that opens an ordinary second cycle —
// this is a GREEN PIN and must stay green through the green stage.
func TestAdvanceUngatedWithoutReviseClose(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	// green -> red with no decision on record at all (the drift-fail fix cycle).
	if _, err := st.AdvanceStage(ctx, 1, "red", "another failing test"); err != nil {
		t.Errorf("green->red with no review decision must stay ungated: %v", err)
	}
}

// C6 (AC4): after a SHIP close the gate stays silent — only 'revise' arms it.
// A gate keyed on "a decision exists at the head" rather than on the decision's
// value would fail here.
func TestAdvanceUngatedAfterShipClose(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "nothing to screen"); err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "suite green", "none", "pass"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "roster unanimous", RoundMeta{}); err != nil {
		t.Fatalf("close ship: %v", err)
	}

	if _, err := st.AdvanceStage(ctx, 1, "red", "next cycle"); err != nil {
		t.Errorf("green->red after a ship must stay ungated: %v", err)
	}
}

// C7: the DB backstop. Every Go gate in this schema has a trigger behind it so
// the rule is unrepresentable at the write, not merely refused by the app —
// lane_gate_test.go:38 is the precedent. A raw stage flip past AdvanceStage
// must abort.
func TestRedGateBackstopPastTheAppLayer(t *testing.T) {
	st, ctx := revisedTask(t)

	_, err := st.db.ExecContext(ctx, `UPDATE tasks SET stage = 'red' WHERE id = 1`)
	if err == nil {
		t.Fatal("raw stage flip to red past the app layer landed: err = nil, want the trigger to abort")
	}
	if !strings.Contains(err.Error(), "premortem") {
		t.Errorf("backstop refusal = %v, want it to name the pre-mortem gate", err)
	}
}
