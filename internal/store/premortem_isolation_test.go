package store

import (
	"context"
	"errors"
	"testing"
)

// Task 142, the class sweep: "a row invisible to one reader and counted by
// another" is the defect class this feature could introduce, and these are the
// tests that would have failed under the two rejected designs (a `kind` column
// on review_reports, or a name-based exclusion). Under the chosen design the
// isolation is STRUCTURAL — a pre-mortem is in a different table, so the nine
// readers of review_reports keep their result sets by construction — and each
// test below pins one of those readers at the sharpest possible key.
//
// Sharpest possible key: after a revise close the round advances to N+1 while
// the head does NOT move (a revise writes no stage_log row), so a pre-mortem
// recorded in the window lands at exactly (round N+1, head H) — the same
// (round, head) pair round N+1's own roster reports use. Every collision this
// feature could cause happens at that one key, so every test here writes there.

// revisedWithPremortem lives in helpers_test.go now — one of the "genuinely
// distinct higher-order fixtures" task 162's design evidence moved there
// (criterion 2).

// distinctCheckersAtHead is the literal subquery the no-scope fallback in
// review_decisions_fresh_reports / review_consolidations_fresh_reports runs
// (migrations/0024_refuter_seat.sql:138-140, :165-167). It compares the result
// to `< 4`, so a fourth distinct name at this key silently retires the DB's
// demand for the refuter.
func distinctCheckersAtHead(t *testing.T, st *Store, ctx context.Context, round int) int {
	t.Helper()
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	var n int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT checker) FROM review_reports
		 WHERE task_id = 1 AND round = ? AND stage_log_id = ?`, round, head).Scan(&n); err != nil {
		t.Fatalf("count distinct checkers: %v", err)
	}
	return n
}

// S1 — the roster count (review.go:89 missingCheckers; 0024:138-140 and
// :165-167 trigger fallbacks). Three roster seats plus a pre-mortem must read
// as THREE, not four, or the DB backstop stops demanding the refuter while Go
// still does — the split gate the 0013/0019 migration comments warn about.
func TestPremortemDoesNotEnterTheRosterCount(t *testing.T) {
	st, ctx := revisedWithPremortem(t, "fail")

	for _, c := range []string{"security", "validity", "coverage"} {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s in round 2: %v", c, err)
		}
	}

	if n := distinctCheckersAtHead(t, st, ctx, 2); n != 3 {
		t.Errorf("COUNT(DISTINCT checker) at (round 2, head) = %d, want 3 — a pre-mortem must not be countable "+
			"as a roster seat; at 4 the trigger's `< 4` fallback stops demanding the refuter", n)
	}

	// And the app-level reader agrees: the refuter is still missing.
	_, missing, err := st.RecordConsolidation(ctx, 1, "ship", "screened")
	if !errors.Is(err, ErrReviewIncomplete) {
		t.Fatalf("consolidation over 3 roster seats + a pre-mortem: err = %v, want ErrReviewIncomplete", err)
	}
	if len(missing) != 1 || missing[0] != "refuter" {
		t.Errorf("missing = %v, want [refuter] — the pre-mortem must not stand in for a roster seat", missing)
	}
}

// S2 — the report pile (consolidation.go:111 reportsHeadAt; 0024:153-155 and
// :184-186). The watermark a consolidation signs is MAX(review_reports.id) at
// (round, head) with no checker filter, so a pre-mortem landing in that table
// would bump it and void a synthesis that had already been recorded.
func TestPremortemDoesNotMoveTheReportPile(t *testing.T) {
	st, ctx := revisedTask(t)
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s in round 2: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "screened, nothing survives"); err != nil {
		t.Fatalf("consolidate round 2: %v", err)
	}
	// reportsHeadAt is unexported (task 165 dropped the out-of-transaction
	// ReportsHeadAt wrapper, which had no caller left outside this test) — open
	// a scoped tx to call it directly, the queryAll[T]-via-Tx pattern
	// (queryall_test.go's TestQueryAllReturnsRowsInOrderViaTx). Rolled back
	// immediately: it's a pure read and st.db's _txlock=immediate would
	// otherwise hold the write lock across the writes that follow.
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	pileBefore, err := reportsHeadAt(ctx, tx, 1, 2, head)
	tx.Rollback()
	if err != nil {
		t.Fatalf("reports head: %v", err)
	}

	insertPremortem(t, st, ctx, "fail")

	tx, err = st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	pileAfter, err := reportsHeadAt(ctx, tx, 1, 2, head)
	tx.Rollback()
	if err != nil {
		t.Fatalf("reports head: %v", err)
	}
	if pileAfter != pileBefore {
		t.Errorf("report pile moved on a pre-mortem write: %d -> %d — a pre-mortem must not supersede a consolidation",
			pileBefore, pileAfter)
	}

	// The consolidation must still be the round's last word, so the close is
	// not refused for a synthesis a pre-mortem outran.
	if _, err := st.RecordVerify(ctx, 1, "static", "suite green", "none", "pass"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "roster unanimous", RoundMeta{}); err != nil {
		t.Errorf("close after a pre-mortem landed: %v — want the consolidation still operative", err)
	}
}

// S3 — the ship fail-ack (review.go:242). That EXISTS has no checker filter, so
// a `fail` pre-mortem sharing the round's key would force acknowledging notes
// onto an otherwise unanimous ship. That directly contradicts "a premortem
// verdict of fail does not gate anything by itself" (Scope, Addendum 1 §4).
func TestPremortemFailDoesNotTripTheShipFailAck(t *testing.T) {
	st, ctx := revisedWithPremortem(t, "fail")

	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s in round 2: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "screened"); err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "suite green", "none", "pass"); err != nil {
		t.Fatalf("verify: %v", err)
	}

	// Empty notes on purpose: the fail-ack gate is exactly "ship + no notes".
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); err != nil {
		if errors.Is(err, ErrUnacknowledgedFail) {
			t.Fatal("a failing pre-mortem tripped the ship fail-ack gate — it must gate nothing by itself")
		}
		t.Fatalf("close ship over a unanimous roster: %v", err)
	}
}

// S4 — carry-forward (scope.go:421 carriedSeats). Its SQL is seat-name-blind
// and only the ValidCheckers re-filter at :444 keeps a stray name out of the
// roster. A failing pre-mortem must not be carried into the next round as a
// required seat: nothing could ever report it, so the round would never close.
func TestPremortemFailIsNotCarriedIntoTheNextRoster(t *testing.T) {
	st, ctx := revisedWithPremortem(t, "fail")

	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s in round 2: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "one more pass"); err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "", RoundMeta{}); err != nil {
		t.Fatalf("close round 2 as revise: %v", err)
	}

	// Round 3's roster, derived with round 2's fail verdicts carried forward.
	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{})
	if err != nil {
		t.Fatalf("record scope for round 3: %v", err)
	}
	for _, seat := range sc.Roster {
		if seat == "premortem" {
			t.Errorf("roster = %v — a failing pre-mortem was carried forward as a review seat; "+
				"nothing can report it, so the round could never close", sc.Roster)
		}
	}
}
