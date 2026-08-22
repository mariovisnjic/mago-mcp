package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// Task 152 round 2, finding 297: contended_test.go pins IsContended's
// classification of a raw error code exhaustively (the busy family, the near
// misses, the mask width), but nothing in the suite exercised beginRetrying
// itself END TO END — actually retrying a real contended Begin() until it
// succeeds, or actually giving up once the budget is spent. A mutation that
// broke the retry LOOP (e.g. returning on the first SQLITE_BUSY regardless of
// budget, or never retrying at all) would have passed the whole suite before
// this file existed. IsContended direct coverage is intentionally NOT
// duplicated here — contended_test.go's TestIsContended and
// TestIsContendedOnRealDriverErrors already cover it, including against a
// real driver error, and duplicating that table would just be redundant.
//
// These two tests are not expected to be RED against round 1: beginRetrying's
// retry loop itself is unchanged by this round's design (fix 1 only swaps
// WHICH predicate it calls — isSQLiteBusy today, IsContended after the fix —
// and the two predicates disagree only on the rare extended busy codes
// 261/517/773, which contended_test.go's own header comment notes cannot be
// produced on demand; an ordinary same-process two-handle contention below
// reliably surfaces plain SQLITE_BUSY (5), which isSQLiteBusy already
// classifies correctly). They exist to close the mutation-coverage gap
// finding 297 named, and to keep passing once fix 1 lands.

// TestBeginRetryingSucceedsAfterPeerReleases is the "the retry path actually
// works" half: one handle holds the write lock, a second calls beginRetrying
// concurrently, the first releases after a short delay, and the second must
// succeed rather than surface the peer's SQLITE_BUSY to its caller.
func TestBeginRetryingSucceedsAfterPeerReleases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retry-success.db")
	seed, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("seed OpenForTest: %v", err)
	}
	defer seed.Close()

	holder, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("open holder handle: %v", err)
	}
	defer holder.Close()
	holdTx, err := holder.Begin() // BEGIN IMMEDIATE, via dsn's _txlock=immediate
	if err != nil {
		t.Fatalf("holder BEGIN IMMEDIATE: %v", err)
	}

	type beginResult struct {
		tx  *sql.Tx
		err error
	}
	resultCh := make(chan beginResult, 1)
	go func() {
		tx, err := beginRetrying(seed.db)
		resultCh <- beginResult{tx, err}
	}()

	// Give the retrying goroutine a real chance to hit SQLITE_BUSY and enter
	// its retry loop before the lock frees up.
	time.Sleep(100 * time.Millisecond)
	if err := holdTx.Commit(); err != nil {
		t.Fatalf("commit holder transaction: %v", err)
	}

	result := <-resultCh
	if result.err != nil {
		t.Fatalf("beginRetrying(%v) after the peer released, want nil — beginRetrying exists\n"+
			"specifically to retry through a peer's held lock instead of surfacing SQLITE_BUSY\n"+
			"to the caller", result.err)
	}
	if result.tx == nil {
		t.Fatal("beginRetrying returned a nil error but also a nil *sql.Tx")
	}
	if err := result.tx.Rollback(); err != nil {
		t.Fatalf("rollback the tx beginRetrying returned: %v", err)
	}
}

// TestBeginRetryingGivesUpPastBudget is the budget-exhaustion half:
// beginRetrying must not retry forever. A peer that holds the lock for
// LONGER than beginRetryBudget (5s) must make beginRetrying return an error
// rather than block indefinitely.
//
// This deliberately waits out the real ~5s budget rather than stubbing it:
// beginRetryBudget is an unexported const (store.go), and adding a seam to
// override it is a production-code change this stage does not make — only
// test code and the two narrowly-scoped hooks migrate_version_ceiling_test.go
// and migrate_bootstrap_lock_test.go need are in scope this round. One test
// paying the real cost once is the honest way to pin this without touching
// beginRetryBudget itself.
func TestBeginRetryingGivesUpPastBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the real ~5s beginRetryBudget; skipped in -short")
	}

	path := filepath.Join(t.TempDir(), "retry-exhausted.db")
	seed, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("seed OpenForTest: %v", err)
	}
	defer seed.Close()

	holder, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("open holder handle: %v", err)
	}
	defer holder.Close()
	holdTx, err := holder.Begin()
	if err != nil {
		t.Fatalf("holder BEGIN IMMEDIATE: %v", err)
	}
	// Held for the whole test; released (best-effort) once beginRetrying has
	// already given up, so nothing is left dangling past this test's scope.
	defer holdTx.Rollback()

	start := time.Now()
	tx, err := beginRetrying(seed.db)
	elapsed := time.Since(start)
	if tx != nil {
		tx.Rollback()
	}
	if err == nil {
		t.Fatal("beginRetrying succeeded against a peer lock held past the whole budget, want an error — " +
			"an unbounded retry loop would hang the caller forever instead of surfacing the contention")
	}
	if !IsContended(err) {
		t.Errorf("beginRetrying's budget-exhaustion error = %v, want it to still classify as\n"+
			"contention (IsContended) — it is the same SQLITE_BUSY family, just past the retry budget",
			err)
	}
	// A loose floor, not a tight bound: the deadline check only runs after a
	// failed Begin(), which can itself block the full busy_timeout(5000) —
	// beginRetryBudget's own comment already documents the real worst case as
	// closer to ~10s than 5s. This just guards against a budget that silently
	// stopped being enforced at all (e.g. an immediate, unretried return).
	if elapsed < beginRetryBudget-500*time.Millisecond {
		t.Errorf("beginRetrying gave up after %v, want at least roughly beginRetryBudget (%v) — "+
			"it should have kept retrying through the held lock until the budget ran out",
			elapsed, beginRetryBudget)
	}
}
