package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// Task 152 round 3's contract for Fix A (the pre-mortem-approved design's
// bootstrap pre-check fix, closing Regression A / finding 302): the
// bootstrap's lock-free existence pre-check (store.go, `s.db.QueryRow`
// against sqlite_master) is migrate()'s first DB operation on a store's
// first-ever Open() — and, being lock-free and unretried, it is exposed to
// the real WAL-conversion race beginRetryBudget's own doc comment describes
// (store.go): converting a fresh, non-WAL file to WAL mode takes an
// exclusive lock, and a losing connection can be handed an immediate
// SQLITE_BUSY the busy handler never sees. Measured cross-process (this
// round's design brief): 17-30% first-open failure rate with 2+ concurrent
// openers on a fresh store. Fix A treats a CONTENDED error here
// (IsContended) as "couldn't tell" and falls through to the already-correct,
// beginRetrying-guarded `CREATE TABLE IF NOT EXISTS` — safe either way,
// since that statement is idempotent — while any OTHER (non-contention)
// error still fails hard.
//
// migrateBootstrapPrecheckErrorHook (store.go) is this round's new seam for
// pinning that deterministically instead of racing a real cross-process
// WAL-conversion: an ADDITIVE overlay on the precheck's real result (nil in
// production; when set, it can only replace a nil `err` with a synthetic
// failure, never suppress a genuine one — see its call site in migrate()).
// This test injects a synthetic *codedError (contended_test.go's reusable
// stand-in, reused here per the design brief so the injected error routes
// through the REAL IsContended for genuine classification) carrying
// SQLITE_BUSY, on a FRESH (not-yet-bootstrapped) store, and expects Open()
// to still succeed.
//
// THIS TEST DOES NOT COMPILE AGAINST THE PRISTINE round-2 commit (b257ed2):
// migrateBootstrapPrecheckErrorHook does not exist there at all — no hook,
// no call site — so `go build`/`go test` on that commit alone fails with
// "undefined: migrateBootstrapPrecheckErrorHook", the same compile-time red
// TestOpenRefusesStoreWithUnknownVersions pinned in round 1
// (migrate_version_ceiling_test.go) against a then-missing type. This
// round's diff adds the hook declaration and wires it into the EXISTING
// bootstrap precheck call site (an additive overlay on an already-present
// check, not new fix logic), which is enough to make the package compile —
// but Fix A's actual asymmetric handling (treat IsContended as fall-through)
// is NOT implemented yet: migrate() still does a bare `if err != nil {
// return ... }` on the precheck's (possibly hook-overlaid) result, so the
// injected contention here still fails hard. That is this test's REAL red,
// once the hook exists: Open() returns an error instead of succeeding.
func TestMigrateBootstrapPrecheckFallsThroughOnContention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bootstrap-precheck-contended.db")

	migrateBootstrapPrecheckErrorHook = func() error {
		return &codedError{"database is locked (5) (SQLITE_BUSY)", 5}
	}
	defer func() { migrateBootstrapPrecheckErrorHook = nil }()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q) = %v, want nil — a CONTENDED error on the bootstrap existence\n"+
			"pre-check (a fresh store's first DB operation) must fall through to the\n"+
			"already-correct, beginRetrying-guarded CREATE TABLE IF NOT EXISTS rather than\n"+
			"fail the whole Open() hard (design fix A, closing Regression A / finding 302)",
			path, err)
	}
	defer st.Close()

	// Prove the store that came back is genuinely healthy, not merely a nil
	// error over a store that silently skipped its own bootstrap.
	if _, err := st.CreateTask(context.Background(), "bootstrap precheck contention", "", "", "", ""); err != nil {
		t.Fatalf("create task on a store opened through the contended bootstrap precheck fallback: %v", err)
	}
}

// TestMigrateBootstrapPrecheckHardFailsOnNonContention is Fix A's negative
// companion: a NON-contention error on the same pre-check must still fail
// Open() hard, exactly as it did before this round — Fix A only carves out
// an exception for IsContended, it does not turn the pre-check into a
// blanket swallow.
//
// Same compile-time-red-then-runtime-behavior shape as
// TestMigrateBootstrapPrecheckFallsThroughOnContention's header comment
// describes: this test does not compile against pristine round-2 either
// (same missing hook symbol), but once this round's minimal hook wiring
// lands it should already PASS — migrate()'s existing `if err != nil {
// return ... }` on the pre-check already hard-fails on ANY error today,
// contention or not, so this assertion holds before Fix A's asymmetric
// handling exists and must keep holding after.
func TestMigrateBootstrapPrecheckHardFailsOnNonContention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bootstrap-precheck-noncontention.db")

	injected := &codedError{"database or disk is full (13)", 13}
	migrateBootstrapPrecheckErrorHook = func() error { return injected }
	defer func() { migrateBootstrapPrecheckErrorHook = nil }()

	_, err := Open(path)
	if err == nil {
		t.Fatalf("Open(%q) succeeded despite a non-contention error (SQLITE_FULL) injected into the\n"+
			"bootstrap existence pre-check; want a hard failure — Fix A's fall-through is scoped to\n"+
			"IsContended only, so a genuine non-contention error must never be swallowed", path)
	}
	if !errors.Is(err, injected) {
		t.Fatalf("Open(%q) = %v, want the injected non-contention error in the chain (errors.Is)", path, err)
	}
}
