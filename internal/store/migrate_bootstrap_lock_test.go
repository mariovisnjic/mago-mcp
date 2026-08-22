package store

import (
	"path/filepath"
	"sync/atomic"
	"testing"
)

// TestMigrateAlreadyCurrentStoreSkipsBootstrapLock is task 152 round 2's
// second new contract (design fix 3): on a store whose schema_migrations
// table already exists, migrate()'s bootstrap step must not attempt the
// write lock at all — `CREATE TABLE IF NOT EXISTS` on an already-existing
// table is a guaranteed no-op, and taking the write lock for it needlessly
// contends against any concurrent peer's own migrate().
//
// WHY THIS IS NOT A CALL-COUNT-OF-beginRetrying TEST, AND WHY A NAIVE
// WALL-CLOCK "does Open() block on a held peer lock" TEST DOES NOT WORK
// EITHER — both were considered and rejected; the arithmetic is worth
// spelling out because it is not obvious.
//
// Round 1 (this test's red baseline) calls beginRetrying exactly ONCE during
// migrate() for an already-current, already-bootstrapped store: the
// bootstrap takes the lock unconditionally (the bug this test exists to
// catch), and the version-ceiling check (store.go:1375, `s.db.Query`) is a
// bare, UNGUARDED read that never calls beginRetrying at all. Total: 1.
//
// The round-2 FIXED design also calls beginRetrying exactly ONCE for the same
// store state: the bootstrap's new pre-check sees the table already exists
// and skips its lock entirely (this fix), but fix 2 (a sibling of this one,
// see migrate_version_ceiling_test.go) moves the ceiling check to run as its
// OWN final beginRetrying-guarded transaction, unconditionally. Total: 1.
//
// So a bare "how many times did migrate() call beginRetrying" counter is
// IDENTICAL (1) in both round 1 and round 2 for this store state — asserting
// "count == 1" would pass today by accident, for the wrong reason, and prove
// nothing about whether fix 3 landed. The same cancellation defeats a
// wall-clock measurement: in round 2 as much as in round 1, Open() still
// needs to take the write lock at least once (the ceiling check, now always
// locked) — so holding a peer lock still makes Open() block for the same
// single contention window either way, and the duration alone cannot tell
// "bootstrap took it, unnecessarily" apart from "the ceiling check took it,
// as designed".
//
// What actually differs between the two rounds, for this store state, is
// narrower and more specific: does the BOOTSTRAP STEP ITSELF ever attempt the
// lock. migrateBootstrapLockHook (store.go) is a direct seam on exactly that
// call site — fired unconditionally today, and (once fix 3 lands) fired only
// when the pre-check finds schema_migrations missing. Counting only that
// site, rather than beginRetrying globally, is what makes "0" a claim that is
// actually false today and actually true once fixed.
func TestMigrateAlreadyCurrentStoreSkipsBootstrapLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "current-no-bootstrap-lock.db")

	// Seed a fully-current, already-bootstrapped store — schema_migrations
	// exists, every migration this binary knows about is already applied and
	// committed — then close it, so the assertion below is about a FRESH
	// Open() against that already-settled state, not the initial bootstrap.
	seed, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("seed OpenForTest: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed: %v", err)
	}

	var bootstrapLockAttempts int32
	migrateBootstrapLockHook = func() { atomic.AddInt32(&bootstrapLockAttempts, 1) }
	defer func() { migrateBootstrapLockHook = nil }()

	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("re-open the already-current store: %v", err)
	}
	defer st.Close()

	if got := atomic.LoadInt32(&bootstrapLockAttempts); got != 0 {
		t.Errorf("migrate()'s bootstrap step attempted the write lock %d time(s) on a store whose\n"+
			"schema_migrations table already exists, want 0 — CREATE TABLE IF NOT EXISTS is a\n"+
			"guaranteed no-op here, so taking the write lock for it (round 1's bug, design fix 3)\n"+
			"only needlessly contends against a concurrent peer's own migrate()", got)
	}
}

// TestMigrateFreshStoreTakesBootstrapLockExactlyOnce is task 152 round 3's
// fix for finding 305: the test above proves the count is 0 on an
// already-current store, but a bare 0 is ambiguous by itself — it cannot be
// told apart from the hook seam having silently broken (e.g. the call site
// having moved, or migrateBootstrapLockHook no longer being wired at all),
// which would also read back as 0. This is the missing positive control: on
// a FRESH, not-yet-bootstrapped store, the pre-check genuinely finds
// schema_migrations missing and the bootstrap step genuinely needs the write
// lock, so migrateBootstrapLockHook must fire exactly once. Together, the
// two tests prove the hook is both wired (this one, count == 1) and
// correctly conditional (the sibling above, count == 0 when the lock is not
// actually needed) — the 0 above only means something once a companion case
// shows the same seam CAN read back non-zero.
//
// Not expected to be RED against round 2: this pins existing, correct
// behavior (the hook already fires on a fresh store's bootstrap since round
// 2 added it) rather than a behavior change — it closes a coverage gap, the
// same shape as begin_retrying_test.go's two "not expected to be RED"
// tests.
func TestMigrateFreshStoreTakesBootstrapLockExactlyOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh-bootstrap-lock.db")

	var bootstrapLockAttempts int32
	migrateBootstrapLockHook = func() { atomic.AddInt32(&bootstrapLockAttempts, 1) }
	defer func() { migrateBootstrapLockHook = nil }()

	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open a fresh, not-yet-bootstrapped store: %v", err)
	}
	defer st.Close()

	if got := atomic.LoadInt32(&bootstrapLockAttempts); got != 1 {
		t.Errorf("migrate()'s bootstrap step attempted the write lock %d time(s) on a FRESH,\n"+
			"not-yet-bootstrapped store, want exactly 1 (finding 305) — without this positive\n"+
			"control, a 0 count on an already-current store (the sibling test above) cannot be told\n"+
			"apart from the hook seam itself having silently broken", got)
	}
}
