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

// TestBeginRetryingGoLevelLoopActuallyIterates is task 152 round 3's fix for
// finding 304: the two tests above exercise beginRetrying end to end, but
// both seed stores go through OpenForTest/dsn(path), which always carries
// busy_timeout(5000) (dsn, store.go) — so a contended Begin() blocks INSIDE
// the driver's own busy handler for as long as that handler needs, and
// beginRetrying's own Go-level retry loop (the `for attempt := 0; ;
// attempt++` in store.go, with its own time.Sleep backoff) never actually
// has to iterate: the driver already absorbs the whole wait before Begin()
// ever returns an error. A mutation that broke the LOOP itself — e.g.
// returning on the very first SQLITE_BUSY regardless of IsContended/
// deadline, or a backoff that never actually slept — would still pass both
// tests above, because neither one ever forces the loop to run more than
// zero real iterations.
//
// This test closes that gap by handing beginRetrying a *sql.DB whose DSN is
// HAND-COMPOSED, not built through dsn(path, "busy_timeout(0)"): dsn() ADDS
// extra pragmas after its own hardcoded busy_timeout(5000) (see dsn's header
// comment on _pragma ordering — "the driver sorts the values, busy_timeout
// first"), so passing busy_timeout(0) as an extra pragma to dsn() does NOT
// override the existing busy_timeout(5000); it loses. Only a DSN built by
// hand, with ONLY busy_timeout(0), removes the driver's own busy handler
// from the picture entirely: with no wait budget of its own, a contended
// Begin() on this handle returns SQLITE_BUSY immediately (sub-millisecond),
// so any actual waiting that happens between attempts must be beginRetrying's
// own time.Sleep backoff — the Go-level loop genuinely iterating, not the
// driver blocking inside one Begin() call.
//
// The assertion is on ELAPSED TIME, not a call counter — beginRetrying has
// no counting seam and this stage does not add one (see this file's own
// header comment on why beginRetryBudget itself stays untouched; the same
// reasoning applies to not instrumenting the loop just for this test). The
// peer holds the write lock for holdFor (150ms), an order of magnitude
// longer than the loop's own backoff sequence (2ms, 4ms, 6ms, ... capped at
// 50ms) needs to make several attempts within. A single un-retried Begin()
// with busy_timeout(0) returns near-instantly regardless of contention — so
// succeeding only once the peer actually released, at approximately holdFor
// later, is only possible if beginRetrying attempted Begin() again and again
// across that whole window, sleeping and retrying several times over, not
// one blocked call and not one immediate failure.
//
// Not expected to be RED against round 2: beginRetrying's implementation is
// unchanged by this round's design (fix A/B touch the bootstrap pre-check
// and a new early ceiling check, not beginRetrying itself) — this closes a
// coverage gap (finding 304), it does not pin a behavior change.
func TestBeginRetryingGoLevelLoopActuallyIterates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retry-iterates.db")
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

	// Hand-composed, deliberately bypassing dsn(): only busy_timeout(0) is
	// present, so the driver's own busy handler never engages and every
	// Begin() on this handle either succeeds at once or fails at once.
	rawDSN := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(0)&_txlock=immediate"
	retrying, err := sql.Open("sqlite", rawDSN)
	if err != nil {
		t.Fatalf("open no-driver-wait handle: %v", err)
	}
	defer retrying.Close()

	type beginResult struct {
		tx      *sql.Tx
		err     error
		elapsed time.Duration
	}
	resultCh := make(chan beginResult, 1)
	go func() {
		start := time.Now()
		tx, err := beginRetrying(retrying)
		resultCh <- beginResult{tx, err, time.Since(start)}
	}()

	const holdFor = 150 * time.Millisecond
	time.Sleep(holdFor)
	if err := holdTx.Commit(); err != nil {
		t.Fatalf("commit holder transaction: %v", err)
	}

	result := <-resultCh
	if result.err != nil {
		t.Fatalf("beginRetrying(%v) = %v, want nil once the peer released — with busy_timeout(0) on\n"+
			"this handle, a genuinely retrying beginRetrying must eventually catch the lock becoming\n"+
			"free instead of giving up", retrying, result.err)
	}
	defer result.tx.Rollback()

	if result.elapsed < holdFor-50*time.Millisecond {
		t.Errorf("beginRetrying returned after only %v, want at least roughly %v — with\n"+
			"busy_timeout(0) on this handle a single un-retried Begin() returns SQLITE_BUSY\n"+
			"immediately with no driver-level blocking, so succeeding this quickly means the peer's\n"+
			"lock was not actually still held when beginRetrying returned, which would defeat this\n"+
			"test's premise (the loop must have kept retrying across the whole hold window)",
			result.elapsed, holdFor)
	}
	if result.elapsed > holdFor+2*time.Second {
		t.Errorf("beginRetrying took %v to succeed after only a %v hold, suspiciously long — want it\n"+
			"to succeed shortly after the peer released, not to have stalled somewhere else",
			result.elapsed, holdFor)
	}
}
