package store

import (
	"context"
	"errors"
	"testing"
)

// Task 108 (reround-cap): review_close(revise) may not repeat indefinitely.
// After reroundCap (2) revise closes the third one — the close that would open
// round 4 — is refused with ErrReroundCap unless notes record a human
// decision. A ship never counts; a re-run seat never counts. These are
// white-box (package store) so the count and the head-pinned state are visible.
//
// The gate boundary the tests pin (from the design):
//
//	fires ⟺ decision == "revise" && priorRevise >= reroundCap && notes == ""
//	priorRevise = COUNT(*) FROM review_decisions WHERE task_id=? AND decision='revise'
//	reroundCap  = 2
//
// The check lives in CloseReview AFTER the incomplete-review / drift /
// consolidation / fail-ack / verify gates and BEFORE the decision INSERT — so a
// gated round must be OTHERWISE closeable (roster + consolidation + drift pass)
// for the cap to be the refusal. Every gated close below sets the round up in
// full first.

// closeableReviseRound records a full passing roster and a revise consolidation
// for the CURRENT round at the current head — everything CloseReview(revise)
// needs except the close itself. A revise close needs no verify pass (verify is
// ship-only), and scopedGreenTask already recorded a passing drift check at the
// head that the closes below never move.
func closeableReviseRound(t *testing.T, st *Store, ctx context.Context) {
	t.Helper()
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "one finding survives"); err != nil {
		t.Fatalf("record consolidation: %v", err)
	}
}

// reviseCount is the exact quantity the cap counts: revise closes on task 1,
// read straight from the table so the test sees what the gate sees.
func reviseCount(t *testing.T, st *Store, ctx context.Context) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM review_decisions WHERE task_id = 1 AND decision = 'revise'`).Scan(&n); err != nil {
		t.Fatalf("count revise decisions: %v", err)
	}
	return n
}

// C1: two revise closes succeed unchanged and currentRound advances 1→2→3.
func TestTwoRevisesAllowed(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	closeableReviseRound(t, st, ctx)
	round, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{})
	if err != nil {
		t.Fatalf("first revise close: %v", err)
	}
	if round != 1 {
		t.Errorf("first revise closed round %d, want 1", round)
	}

	closeableReviseRound(t, st, ctx)
	round, _, _, _, err = st.CloseReview(ctx, 1, "revise", "fix it again", RoundMeta{})
	if err != nil {
		t.Fatalf("second revise close: %v", err)
	}
	if round != 2 {
		t.Errorf("second revise closed round %d, want 2", round)
	}

	// currentRound advanced 1→2→3: a fresh report lands in round 3.
	r3, _, err := st.RecordReview(ctx, 1, "security", "pass", "round 3 opens")
	if err != nil {
		t.Fatalf("open round 3: %v", err)
	}
	if r3 != 3 {
		t.Errorf("round after two revise closes = %d, want 3", r3)
	}
}

// C2 (store): after two revise closes, a third revise with empty notes is
// refused with ErrReroundCap — the round is otherwise fully closeable.
func TestThirdReviseRefusedWithoutNotes(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		closeableReviseRound(t, st, ctx)
		if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
			t.Fatalf("revise close %d: %v", i+1, err)
		}
	}

	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); !errors.Is(err, ErrReroundCap) {
		t.Fatalf("third revise with empty notes: err = %v, want ErrReroundCap", err)
	}
	// The refused close wrote no decision — still exactly two revises on record.
	if n := reviseCount(t, st, ctx); n != 2 {
		t.Errorf("revise decisions after the refused close = %d, want 2 (nothing written)", n)
	}
}

// C3: the same third revise WITH acknowledging notes is allowed — the human's
// recorded decision unblocks it and round 4 opens.
func TestThirdReviseAllowedWithNotes(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		closeableReviseRound(t, st, ctx)
		if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
			t.Fatalf("revise close %d: %v", i+1, err)
		}
	}

	closeableReviseRound(t, st, ctx)
	round, _, _, _, err := st.CloseReview(ctx, 1, "revise", "human approved round 4", RoundMeta{})
	if err != nil {
		t.Fatalf("third revise with acknowledging notes: err = %v, want success", err)
	}
	if round != 3 {
		t.Errorf("acknowledged third revise closed round %d, want 3", round)
	}
	if n := reviseCount(t, st, ctx); n != 3 {
		t.Errorf("revise decisions after the acknowledged close = %d, want 3", n)
	}
	// Round 4 is open.
	r4, _, err := st.RecordReview(ctx, 1, "security", "pass", "round 4 opens")
	if err != nil {
		t.Fatalf("open round 4: %v", err)
	}
	if r4 != 4 {
		t.Errorf("round after the acknowledged third revise = %d, want 4", r4)
	}
}

// C4: a ship never counts toward the cap — excluded whether operative or later
// voided by a stage move.
func TestShipDoesNotCountTowardCap(t *testing.T) {
	// (a) At priorRevise == 2 a SHIP close still succeeds with empty notes: the
	// cap gates only 'revise', so an operative ship is untouched by it.
	t.Run("operative ship at the cap ships without notes", func(t *testing.T) {
		st := scopedGreenTask(t)
		ctx := context.Background()

		for i := 0; i < 2; i++ {
			closeableReviseRound(t, st, ctx)
			if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
				t.Fatalf("revise close %d: %v", i+1, err)
			}
		}

		for _, c := range ValidCheckers {
			if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
				t.Fatalf("record %s: %v", c, err)
			}
		}
		if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "clean"); err != nil {
			t.Fatalf("record consolidation: %v", err)
		}
		if _, err := st.RecordVerify(ctx, 1, "static", "go test ./... green", "none", "pass"); err != nil {
			t.Fatalf("record verify pass: %v", err)
		}
		if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); err != nil {
			t.Fatalf("ship at the cap with empty notes: err = %v, want success (ship is excluded)", err)
		}
	})

	// (b) A ship interleaved among the revises, then voided by a stage move,
	// leaves its row on record but does NOT inflate the count: the cap counts
	// decision='revise', not currentRound-1, so priorRevise stays 2 and the
	// third revise is gated exactly as if the ship were not there.
	t.Run("a voided ship does not inflate the count", func(t *testing.T) {
		st := scopedGreenTask(t)
		ctx := context.Background()

		// Revise #1 (round 1).
		closeableReviseRound(t, st, ctx)
		if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
			t.Fatalf("revise #1: %v", err)
		}

		// Ship (round 2).
		for _, c := range ValidCheckers {
			if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
				t.Fatalf("ship round record %s: %v", c, err)
			}
		}
		if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "clean"); err != nil {
			t.Fatalf("ship consolidation: %v", err)
		}
		if _, err := st.RecordVerify(ctx, 1, "static", "go test ./... green", "none", "pass"); err != nil {
			t.Fatalf("record verify pass: %v", err)
		}
		if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); err != nil {
			t.Fatalf("interleaved ship: %v", err)
		}

		// Void the ship with a stage move (green→red→green): the ship row stays
		// but is no longer pinned to the head.
		if _, err := st.AdvanceStage(ctx, 1, "red", "reopen for more work"); err != nil {
			t.Fatalf("advance red: %v", err)
		}
		if _, err := st.AdvanceStage(ctx, 1, "green", "back to green"); err != nil {
			t.Fatalf("advance green: %v", err)
		}
		if _, err := st.RecordDrift(ctx, 1, "pass", "no drift at the new head"); err != nil {
			t.Fatalf("record drift at the new head: %v", err)
		}

		// Revise #2 (round 3).
		closeableReviseRound(t, st, ctx)
		if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
			t.Fatalf("revise #2: %v", err)
		}

		// Three decisions — revise, ship, revise — but only TWO revises.
		// currentRound-1 would be 3; the revise filter gives 2.
		var all int
		if err := st.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM review_decisions WHERE task_id = 1`).Scan(&all); err != nil {
			t.Fatalf("count all decisions: %v", err)
		}
		if all != 3 {
			t.Fatalf("total decisions = %d, want 3 (revise, ship, revise)", all)
		}
		if n := reviseCount(t, st, ctx); n != 2 {
			t.Fatalf("revise decisions = %d, want 2 (the voided ship is excluded)", n)
		}

		// The third revise is gated at priorRevise == 2 — the voided ship
		// neither pushed the cap early nor spares this close.
		closeableReviseRound(t, st, ctx)
		if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); !errors.Is(err, ErrReroundCap) {
			t.Fatalf("third revise after a voided ship: err = %v, want ErrReroundCap", err)
		}
	})

	// (c) DISCRIMINATION: at priorRevise == 1 with an interleaved ship (total
	// decisions == 2 == reroundCap), an empty-notes revise must be ALLOWED. This
	// is the scenario that separates COUNT(decision='revise') from COUNT(*): the
	// real filter counts one revise (below the cap, not gated); a regression to
	// COUNT(*) would count two decisions and wrongly gate here. Without this
	// subtest the ship-exclusion filter has no behavioral protection — a COUNT(*)
	// mutant of the gate's count query passes every OTHER test in this suite
	// (verified by mutation at round-1 review). This is task 108 criterion 4's
	// "shown by test" for ship-exclusion.
	t.Run("empty-notes revise allowed at one revise plus one ship", func(t *testing.T) {
		st := scopedGreenTask(t)
		ctx := context.Background()

		// Revise #1 (round 1).
		closeableReviseRound(t, st, ctx)
		if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
			t.Fatalf("revise #1: %v", err)
		}

		// Ship (round 2), then void it with a stage move — a second decision row
		// (decision='ship') that the revise filter must not count.
		for _, c := range ValidCheckers {
			if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
				t.Fatalf("ship round record %s: %v", c, err)
			}
		}
		if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "clean"); err != nil {
			t.Fatalf("ship consolidation: %v", err)
		}
		if _, err := st.RecordVerify(ctx, 1, "static", "go test ./... green", "none", "pass"); err != nil {
			t.Fatalf("record verify pass: %v", err)
		}
		if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); err != nil {
			t.Fatalf("interleaved ship: %v", err)
		}
		if _, err := st.AdvanceStage(ctx, 1, "red", "reopen"); err != nil {
			t.Fatalf("advance red: %v", err)
		}
		if _, err := st.AdvanceStage(ctx, 1, "green", "back to green"); err != nil {
			t.Fatalf("advance green: %v", err)
		}
		if _, err := st.RecordDrift(ctx, 1, "pass", "no drift at the new head"); err != nil {
			t.Fatalf("record drift at the new head: %v", err)
		}

		// Two decisions (revise, ship) but only ONE revise.
		var all int
		if err := st.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM review_decisions WHERE task_id = 1`).Scan(&all); err != nil {
			t.Fatalf("count all decisions: %v", err)
		}
		if all != 2 {
			t.Fatalf("total decisions = %d, want 2 (revise, ship)", all)
		}
		if n := reviseCount(t, st, ctx); n != 1 {
			t.Fatalf("revise decisions = %d, want 1", n)
		}

		// priorRevise == 1 < reroundCap, so an empty-notes revise is ALLOWED —
		// even though total decisions == 2 == reroundCap. A COUNT(*) regression
		// gates here; the correct decision='revise' filter does not.
		closeableReviseRound(t, st, ctx)
		if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
			t.Fatalf("empty-notes revise at priorRevise==1 (one ship interleaved): err = %v, want success — the ship must not count", err)
		}
	})
}

// C5: a re-run seat within a round — a re-run consolidation (same head,
// supersedes) and a superseding report (after a head move) — never increments
// the count. Only review_close(revise) does, so the cap fires exactly on the
// third revise, not earlier.
func TestReRunSeatDoesNotIncrementCap(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	// Revise #1 (round 1).
	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
		t.Fatalf("revise #1: %v", err)
	}
	if n := reviseCount(t, st, ctx); n != 1 {
		t.Fatalf("after one revise close, revise count = %d, want 1", n)
	}

	// Round 2 roster — recording reports is not a decision.
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "round 2 first pass"); err != nil {
			t.Fatalf("round 2 record %s: %v", c, err)
		}
	}
	if n := reviseCount(t, st, ctx); n != 1 {
		t.Errorf("recording reports bumped the revise count to %d, want 1", n)
	}

	// A re-run consolidation at the same head supersedes the prior one — still
	// not a decision.
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "first synthesis"); err != nil {
		t.Fatalf("first consolidation: %v", err)
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "re-run synthesis"); err != nil {
		t.Fatalf("re-run consolidation: %v", err)
	}
	if n := reviseCount(t, st, ctx); n != 1 {
		t.Errorf("re-running the consolidator bumped the revise count to %d, want 1", n)
	}

	// A superseding report: move the head, re-record drift, re-report the
	// roster at the new head — the stale reports are superseded, no decision
	// written.
	//
	// The loop-back follows a revise that still stands at this head, so task 142's
	// pre-mortem gate is armed and the advance needs one. Recording it is a
	// precondition of the move, not part of what this test measures: a pre-mortem
	// is not a review_decision, so the revise count below is unchanged by it — and
	// that it stays 1 across this call is itself worth having on the record.
	if _, err := st.RecordPremortem(ctx, 1, "pass",
		"1 re-run the roster at the new head; 2 no decision written",
		"attacked the re-run path; it writes no decision, so the cap cannot move"); err != nil {
		t.Fatalf("record premortem before the loop-back: %v", err)
	}
	if n := reviseCount(t, st, ctx); n != 1 {
		t.Errorf("recording a premortem bumped the revise count to %d, want 1", n)
	}
	if _, err := st.AdvanceStage(ctx, 1, "red", "reopen"); err != nil {
		t.Fatalf("advance red: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "green", "back to green"); err != nil {
		t.Fatalf("advance green: %v", err)
	}
	if _, err := st.RecordDrift(ctx, 1, "pass", "no drift at the new head"); err != nil {
		t.Fatalf("record drift at the new head: %v", err)
	}
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "round 2 superseding pass"); err != nil {
			t.Fatalf("round 2 re-report %s: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "synthesis at the new head"); err != nil {
		t.Fatalf("consolidation at the new head: %v", err)
	}
	if n := reviseCount(t, st, ctx); n != 1 {
		t.Errorf("superseding reports/consolidations bumped the revise count to %d, want 1", n)
	}

	// Revise #2 (round 2 close) — the only write that bumps the count.
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
		t.Fatalf("revise #2: %v", err)
	}
	if n := reviseCount(t, st, ctx); n != 2 {
		t.Fatalf("after the second revise close, revise count = %d, want 2", n)
	}

	// The cap fires exactly on the third revise, not earlier.
	closeableReviseRound(t, st, ctx)
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); !errors.Is(err, ErrReroundCap) {
		t.Fatalf("third revise: err = %v, want ErrReroundCap", err)
	}
}
