package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// Task 152's version-ceiling contract, written before the implementation, per
// the workflow.
//
// THE DEFECT (design §1, §2). migrate() only ever asks "have I applied what I
// embed" — it iterates its own compiled-in `files` set (store.go:1259-1265)
// and, for each, checks whether schema_migrations already has that ONE
// version recorded (store.go:1268-1276). It never reads schema_migrations for
// rows outside that set. So an older binary opening a store a NEWER binary
// already migrated finds every one of ITS OWN (smaller) set of migrations
// already applied, falls straight through the loop with a nil error, and
// opens a live handle against a schema it may not fully model — the "starts
// happily" defect design §2 describes, already flagged twice on the findings
// ledger (finding 73 / task 114, finding 248 / task 142) as a recurring
// version-skew class.
//
// THIS TEST DOES NOT COMPILE YET, and that is the correct red for this half
// of the brief: store.ErrStoreVersionAhead and store.StoreVersionAheadError
// (referenced below as ErrStoreVersionAhead / StoreVersionAheadError, since
// this file is package store) do not exist on current head — there is no
// version-ceiling check anywhere in migrate() to name. Unlike
// TestMigrateConcurrentOpenAppliesExactlyOnce (migrate_concurrency_test.go),
// a RUNTIME red where the code compiles and the assertion fails, this is a
// COMPILE-TIME red: `go build` / `go test` on this package fails with
// "undefined: ErrStoreVersionAhead" (and "undefined: StoreVersionAheadError")
// until the green stage adds the type. That failure IS this criterion's red
// evidence — there is no runtime to reach yet, only a name the design commits
// to that the implementation has not created. Note also that because this
// file lives in the same package as every other _test.go file here, its
// compile failure blocks the WHOLE package's test binary from building —
// including TestMigrateConcurrentOpenAppliesExactlyOnce, which compiles and
// fails at runtime on its own. That is expected and temporary: it resolves
// once the green stage adds ErrStoreVersionAhead / StoreVersionAheadError.
func TestOpenRefusesStoreWithUnknownVersions(t *testing.T) {
	files := migrationFileNames(t)
	const fakeFutureVersion = "9999_fake_future.sql"

	path := filepath.Join(t.TempDir(), "ahead.db")
	// journal_mode(WAL) alongside the store's own idiom (task 152 round 2,
	// finding 298): every real store is WAL from its first Open() onward, and
	// a fixture built in SQLite's default rollback-journal mode races under a
	// different locking regime (readers block a writer, rather than WAL's
	// readers-never-block-a-writer) than the store this test exercises.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	// Every REAL migration, applied verbatim, so the store is otherwise fully
	// current — the only thing making it "ahead" is the one extra row below,
	// isolating the ceiling check from the TOCTOU / behind-by-one case
	// TestMigrateConcurrentOpenAppliesExactlyOnce already covers.
	for _, name := range files {
		body, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, name); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
	}
	// The one row THIS binary's embedded files set does not contain — a
	// stand-in for a newer sibling binary having already migrated here.
	if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, fakeFutureVersion); err != nil {
		t.Fatalf("record fake future version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	_, err = Open(path)
	if err == nil {
		t.Fatalf("Open(%q) succeeded on a store with an unrecognized migration version %q; want ErrStoreVersionAhead",
			path, fakeFutureVersion)
	}
	if !errors.Is(err, ErrStoreVersionAhead) {
		t.Fatalf("Open(%q) = %v, want an error matching ErrStoreVersionAhead", path, err)
	}
	var verErr *StoreVersionAheadError
	if !errors.As(err, &verErr) {
		t.Fatalf("Open(%q) = %v, want *StoreVersionAheadError in the chain", path, err)
	}
	if len(verErr.Unknown) != 1 || verErr.Unknown[0] != fakeFutureVersion {
		t.Errorf("StoreVersionAheadError.Unknown = %v, want [%q]", verErr.Unknown, fakeFutureVersion)
	}
	wantMaxKnown := files[len(files)-1]
	if verErr.MaxKnown != wantMaxKnown {
		t.Errorf("StoreVersionAheadError.MaxKnown = %q, want %q (this binary's newest embedded migration)",
			verErr.MaxKnown, wantMaxKnown)
	}
}

// TestOpenAcceptsOrdinaryStores is the companion negative case: a store that
// is CURRENT (every embedded migration applied, nothing extra) or BEHIND
// (missing some embedded migrations, nothing extra) must never trip
// ErrStoreVersionAhead — only a genuinely unrecognized row may. This guards
// against a version-ceiling implementation that is too eager (e.g. comparing
// row COUNTS instead of the actual version set, which a behind store would
// also fail) and would otherwise break every ordinary Open/OpenForTest call
// in this suite, migrate_concurrency_test.go's included.
//
// This test does not itself reference ErrStoreVersionAhead or
// StoreVersionAheadError, but it lives in the same package and file set as
// TestOpenRefusesStoreWithUnknownVersions above, so it is red for the same
// compile-time reason today (see that test's header comment) — it will run,
// and is expected to pass outright, once the green stage lands the type and
// the package compiles again.
func TestOpenAcceptsOrdinaryStores(t *testing.T) {
	ctx := context.Background()
	files := migrationFileNames(t)

	t.Run("current", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "current.db")
		st, err := OpenForTest(path) // applies every real migration
		if err != nil {
			t.Fatalf("OpenForTest: %v", err)
		}
		defer st.Close()
		if _, err := st.CreateTask(ctx, "sanity", "", "", "", ""); err != nil {
			t.Fatalf("sanity create on a current store: %v", err)
		}
		// Re-open the same, now-current store — this is exactly the
		// "current" cell of design §4's matrix and must never be refused.
		st2, err := OpenForTest(path)
		if err != nil {
			t.Fatalf("re-open a current store: %v, want nil (ErrStoreVersionAhead must not fire on a store with no unrecognized rows)", err)
		}
		st2.Close()
	})

	t.Run("behind", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "behind.db")
		buildStoreBehindByOne(t, path, files)
		st, err := OpenForTest(path)
		if err != nil {
			t.Fatalf("open a behind-by-one store: %v, want nil (behind is not ahead)", err)
		}
		st.Close()
	})
}

// TestMigrateVersionCeilingWaitsForConcurrentPeer is task 152 round 2's
// central new contract: the version-ceiling check must be genuinely
// lock-protected, so it can never observe a stale pre-commit snapshot of
// schema_migrations while a peer's commit of an unrecognized version is
// actually in flight.
//
// THE DEFECT THIS PINS (round 2 design, fix 2). On round 1 (this test's red
// baseline, commit 8f349d1), the ceiling check runs on the bare pool
// (store.go:1375, `s.db.Query`) — no transaction, no lock, nothing that
// forces it to wait behind an in-flight peer. An older binary's ceiling
// check can therefore read schema_migrations BEFORE a newer peer commits a
// migration this binary does not recognize, see no unknown versions, and
// hand back a nil error — a store the peer has already moved ahead of, opened
// as if nothing were wrong. The fix moves the ceiling check to run AFTER the
// per-file loop, as its own final beginRetrying-guarded transaction — BEGIN
// IMMEDIATE, which (unlike a plain read) forces it to queue behind any
// in-flight peer write and only proceed once that peer commits.
//
// WHY THIS IS HARDER THAN "HOLD A LOCK, SLEEP, RELEASE, RACE Open()". A
// naive version of that shape — grab the write lock before starting Open(),
// insert the unknown row uncommitted, sleep, then commit — does NOT reliably
// exercise the round-1 defect, for a subtle reason this test's author only
// found by actually running it: round 1 carries a SEPARATE, independent bug
// (this design's fix 3) where the bootstrap step (store.go:1338,
// `beginRetrying(s.db)` for `CREATE TABLE IF NOT EXISTS schema_migrations`)
// takes the write lock UNCONDITIONALLY on every Open(), even though
// schema_migrations already exists here and the CREATE TABLE is a guaranteed
// no-op. That unrelated lock attempt blocks behind ANY externally-held write
// lock exactly like the ceiling check would if it were fixed — so a
// pre-held peer lock forces migrate()'s VERY FIRST step (bootstrap) to queue
// and only proceed once the peer commits. By the time bootstrap's lock
// attempt unblocks, the peer has therefore ALREADY committed — and the
// (still actually unguarded) ceiling check that runs right after then always
// sees the peer's write, passing a naive version of this test by accident,
// for the wrong reason, on every single run. See migrateAfterBootstrapHook's
// doc comment (store.go) for the seam this test uses instead: it blocks
// migrate() at the exact point right after bootstrap finishes and before
// anything else runs, so this test can take the write lock and make its
// uncommitted write ONLY once bootstrap is already out of the way — landing
// the race in the actual gap the round-1 ceiling check leaves open, not in
// the unrelated gap the round-1 bootstrap bug happens to also leave open.
//
// This test's positive assertions (ErrStoreVersionAhead, the exact Unknown
// set and MaxKnown) are unchanged by any of that staging — they are the same
// ones TestOpenRefusesStoreWithUnknownVersions already makes, at the same
// level of abstraction; what's new here is forcing the race that only a
// concurrent peer can create.
func TestMigrateVersionCeilingWaitsForConcurrentPeer(t *testing.T) {
	files := migrationFileNames(t)
	const fakeFutureVersion = "9999_fake_future.sql"
	path := filepath.Join(t.TempDir(), "ceiling-race.db")

	// Seed a fully-current, already-bootstrapped store first — every
	// migration this binary knows about, already applied and committed —
	// so the only thing that can make the racing Open() below "ahead" is
	// the row the peer inserts after this point.
	seed, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("seed OpenForTest: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed: %v", err)
	}

	// Rendezvous with migrate()'s after-bootstrap hook: migrate() will block
	// INSIDE this callback (synchronously, on its own goroutine) until this
	// test closes proceed — so between <-reached and close(proceed), the
	// racing Open() is guaranteed to be parked with bootstrap already
	// finished and nothing else started yet.
	reached := make(chan struct{})
	proceed := make(chan struct{})
	migrateAfterBootstrapHook = func() {
		close(reached)
		<-proceed
	}
	defer func() { migrateAfterBootstrapHook = nil }()

	type openResult struct {
		st  *Store
		err error
	}
	resultCh := make(chan openResult, 1)
	go func() {
		st, err := Open(path)
		resultCh <- openResult{st, err}
	}()

	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("migrate() never reached migrateAfterBootstrapHook — the hook call site may have moved")
	}

	// migrate()'s goroutine is now parked. Take the write lock ourselves —
	// via the store's own dsn() composer (task 152 finding 298: a raw
	// fixture DSN missing journal_mode(WAL) races under a different locking
	// regime than the real store) — and make an UNCOMMITTED write recording
	// a version this binary's embedded set does not know about. This stands
	// in for a newer peer binary mid-commit of a migration this (older)
	// binary has never heard of.
	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("open raw peer handle: %v", err)
	}
	defer raw.Close()
	holdTx, err := raw.Begin() // BEGIN IMMEDIATE, via dsn's _txlock=immediate
	if err != nil {
		t.Fatalf("raw peer BEGIN IMMEDIATE: %v", err)
	}
	if _, err := holdTx.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, fakeFutureVersion); err != nil {
		holdTx.Rollback()
		t.Fatalf("peer insert of unknown version (uncommitted): %v", err)
	}

	// Release migrate()'s goroutine. On round 1 the very next thing it does
	// is the ceiling check's bare, unguarded read — which will run within
	// microseconds of this call, well before the peer's row is committed
	// below.
	close(proceed)

	// Deliberately generous window for the now-unblocked goroutine to
	// actually reach (and, on the FIXED code, queue behind our held lock
	// at) whatever runs next, before we let the peer's write land. This
	// ordering is what is actually load-bearing — the peer's commit must not
	// happen before Open() has had the chance to read (round 1) or attempt
	// the lock (round 2) while the row is still uncommitted — not the exact
	// duration.
	time.Sleep(150 * time.Millisecond)

	if err := holdTx.Commit(); err != nil {
		t.Fatalf("commit peer transaction: %v", err)
	}

	result := <-resultCh
	if result.st != nil {
		result.st.Close()
	}
	if result.err == nil {
		t.Fatalf("Open(%q) succeeded while racing a peer's commit of unknown migration version %q;\n"+
			"want ErrStoreVersionAhead — a version-ceiling check that races ahead of an in-flight\n"+
			"peer's commit reads a stale pre-commit snapshot showing no unknown versions, which is\n"+
			"exactly the TOCTOU this test exists to catch (design fix 2)", path, fakeFutureVersion)
	}
	if !errors.Is(result.err, ErrStoreVersionAhead) {
		t.Fatalf("Open(%q) = %v, want an error matching ErrStoreVersionAhead", path, result.err)
	}
	var verErr *StoreVersionAheadError
	if !errors.As(result.err, &verErr) {
		t.Fatalf("Open(%q) = %v, want *StoreVersionAheadError in the chain", path, result.err)
	}
	if len(verErr.Unknown) != 1 || verErr.Unknown[0] != fakeFutureVersion {
		t.Errorf("StoreVersionAheadError.Unknown = %v, want [%q] — the ceiling check must see the\n"+
			"peer's now-committed row, not a snapshot read before it landed", verErr.Unknown, fakeFutureVersion)
	}
	wantMaxKnown := files[len(files)-1]
	if verErr.MaxKnown != wantMaxKnown {
		t.Errorf("StoreVersionAheadError.MaxKnown = %q, want %q", verErr.MaxKnown, wantMaxKnown)
	}
}

// buildStoreAhead creates a fresh, fully-current database at path — every
// migration this binary embeds, applied and recorded — plus one row this
// binary's embedded set does not know about. Factored out of
// TestOpenRefusesStoreWithUnknownVersions's inline setup above because round
// 3's new tests below need the identical "ahead-only" fixture twice more.
func buildStoreAhead(t *testing.T, path string, files []string, unknownVersion string) {
	t.Helper()
	// journal_mode(WAL) alongside the store's own idiom, same reasoning as
	// buildStoreBehindByOne (migrate_concurrency_test.go) and the inline
	// setup above.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, name := range files {
		body, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, name); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, unknownVersion); err != nil {
		t.Fatalf("record unknown version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
}

// readSchemaMigrations opens a raw, un-migrated handle on path and returns
// every version recorded in schema_migrations, sorted. Deliberately not
// Open/OpenForTest, which would re-run migrate() and could itself mutate the
// very state a snapshot is trying to observe.
func readSchemaMigrations(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open raw verify handle: %v", err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan version: %v", err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate schema_migrations: %v", err)
	}
	return versions
}

// TestMigrateEarlyCeilingRefusesBeforeApplyingPendingMigration is task 152
// round 3's central new contract (design fix B, closing Regression B /
// finding 303 for the DETERMINISTIC case): a store that is simultaneously
// (a) behind by one migration this binary embeds and (b) already ahead by
// one unknown version — both fully committed before Open() is even called,
// no peer, no synchronization hook needed — must be refused with
// ErrStoreVersionAhead WITHOUT applying the pending migration first.
//
// THE DEFECT THIS PINS (round 2, finding 303). Round 2's version-ceiling
// check runs AFTER the per-file apply loop (store.go, roughly 1418-1552): on
// a store that is both behind and ahead, the loop applies and COMMITS the
// one migration this binary is missing before the ceiling check ever runs,
// so the eventual refusal is no longer side-effect-free — round 1's ceiling
// check WAS (it ran before any apply happened); round 2 regressed that.
// Unlike TestMigrateVersionCeilingWaitsForConcurrentPeer above (a genuine
// RACE against a concurrent peer, needing the migrateAfterBootstrapHook
// rendezvous), this is deterministic: the "behind and ahead" state is fully
// committed to disk before Open() is ever called, so no synchronization is
// needed to observe it — the pre-mortem confirmed this case is airtight for
// a design where the ceiling check runs before the per-file loop.
//
// THIS IS GENUINELY RED ON CURRENT (round-2, commit b257ed2) CODE — verified
// by actually running it, not assumed: round 2 WILL apply and commit the
// pending migration (missing, below) before its late check ever runs and
// refuses. The refusal itself (ErrStoreVersionAhead, the right Unknown/
// MaxKnown) already happens correctly on round 2 — that part of this test
// passes today. What fails is the "left completely unmodified" assertion:
// `after` gains a row for `missing` that `before` did not have, because
// round 2's per-file loop already committed it by the time the late check
// ran.
func TestMigrateEarlyCeilingRefusesBeforeApplyingPendingMigration(t *testing.T) {
	files := migrationFileNames(t)
	const fakeFutureVersion = "9999_fake_future.sql"
	path := filepath.Join(t.TempDir(), "behind-and-ahead.db")

	missing := buildStoreBehindByOne(t, path, files)

	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("open raw handle: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, fakeFutureVersion); err != nil {
		t.Fatalf("record fake future version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw handle: %v", err)
	}

	before := readSchemaMigrations(t, path)

	_, openErr := Open(path)
	if openErr == nil {
		t.Fatalf("Open(%q) succeeded on a store simultaneously behind by %q and ahead by %q; want an\n"+
			"error matching ErrStoreVersionAhead", path, missing, fakeFutureVersion)
	}
	if !errors.Is(openErr, ErrStoreVersionAhead) {
		t.Fatalf("Open(%q) = %v, want an error matching ErrStoreVersionAhead", path, openErr)
	}
	var verErr *StoreVersionAheadError
	if !errors.As(openErr, &verErr) {
		t.Fatalf("Open(%q) = %v, want *StoreVersionAheadError in the chain", path, openErr)
	}
	if len(verErr.Unknown) != 1 || verErr.Unknown[0] != fakeFutureVersion {
		t.Errorf("StoreVersionAheadError.Unknown = %v, want [%q]", verErr.Unknown, fakeFutureVersion)
	}
	wantMaxKnown := files[len(files)-1]
	if verErr.MaxKnown != wantMaxKnown {
		t.Errorf("StoreVersionAheadError.MaxKnown = %q, want %q", verErr.MaxKnown, wantMaxKnown)
	}

	after := readSchemaMigrations(t, path)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("schema_migrations changed during a refused Open(): before=%v after=%v — a refusal\n"+
			"must be side-effect-free (design fix B); round 2's late ceiling check runs AFTER the\n"+
			"per-file loop, so the loop already committed %q's apply before the refusal was even\n"+
			"evaluated (finding 303)", before, after, missing)
	}
	for _, v := range after {
		if v == missing {
			t.Errorf("schema_migrations gained a row for %q — the pending migration this binary would\n"+
				"otherwise have applied — even though Open() refused with ErrStoreVersionAhead; want it\n"+
				"absent (finding 303: round 2 commits the pending apply before the late check refuses)",
				missing)
		}
	}
}

// TestMigrateEarlyCeilingHookContendedFallsThroughToLateCheck is the
// regression test for the ORIGINAL Hole 1 the first pre-mortem pass found: a
// "blanket swallow" version of the early check (treating ANY error —
// contended or not — as "skip, let the late check handle it") would
// incorrectly proceed if the late check were not, independently, still the
// unconditional backstop the design requires it to remain. This pins that
// the OVERALL guarantee (Open() refuses an ahead store) survives regardless
// of what the early check's own error handling does, once a contended error
// is injected into it.
//
// migrateEarlyCeilingErrorHook (store.go) is declared this round but is NOT
// wired into any call site yet: design fix B's early ceiling check does not
// exist on this round's code at all — there is nothing for the hook to
// attach to until it lands. So on today's code the injected error below has
// zero effect: Open() runs the untouched, unconditional LATE ceiling check
// exactly as it always has, which already refuses this fixture (a
// fully-current store plus one unknown row) correctly. This test therefore
// compiles red against pristine round-2 (missing hook symbol, same shape as
// the Fix A pair above) and then PASSES once the bare hook declaration
// lands — the same shape as TestOpenAcceptsOrdinaryStores' compile-red-only
// pairing with TestOpenRefusesStoreWithUnknownVersions above. It stays
// meaningful going forward: once the early check exists and calls this hook
// for real, this is exactly the case that would catch a regression to the
// blanket-swallow shape if that swallow ever let an ahead store through —
// which the design says it must not, since the late check stays
// unconditional and untouched.
func TestMigrateEarlyCeilingHookContendedFallsThroughToLateCheck(t *testing.T) {
	files := migrationFileNames(t)
	const fakeFutureVersion = "9999_fake_future.sql"
	path := filepath.Join(t.TempDir(), "early-ceiling-contended.db")
	buildStoreAhead(t, path, files, fakeFutureVersion)

	migrateEarlyCeilingErrorHook = func() error {
		return &codedError{"database is locked (5) (SQLITE_BUSY)", 5}
	}
	defer func() { migrateEarlyCeilingErrorHook = nil }()

	_, err := Open(path)
	if err == nil {
		t.Fatalf("Open(%q) succeeded on a store ahead by %q with a contended error injected into the\n"+
			"early ceiling check; want ErrStoreVersionAhead — the late check must still catch what the\n"+
			"early check punted on", path, fakeFutureVersion)
	}
	if !errors.Is(err, ErrStoreVersionAhead) {
		t.Fatalf("Open(%q) = %v, want an error matching ErrStoreVersionAhead", path, err)
	}
	var verErr *StoreVersionAheadError
	if !errors.As(err, &verErr) {
		t.Fatalf("Open(%q) = %v, want *StoreVersionAheadError in the chain", path, err)
	}
	if len(verErr.Unknown) != 1 || verErr.Unknown[0] != fakeFutureVersion {
		t.Errorf("StoreVersionAheadError.Unknown = %v, want [%q]", verErr.Unknown, fakeFutureVersion)
	}
	wantMaxKnown := files[len(files)-1]
	if verErr.MaxKnown != wantMaxKnown {
		t.Errorf("StoreVersionAheadError.MaxKnown = %q, want %q", verErr.MaxKnown, wantMaxKnown)
	}
}

// TestMigrateEarlyCeilingHookContendedStillAppliesTrustedPendingMigration
// closes a coverage gap two round-3 review seats independently found via
// mutation testing: the contended-punt test above only ever exercises the
// punt branch against an AHEAD-ONLY fixture (buildStoreAhead), where the
// per-file loop has nothing left to apply — so a mutant that made the punt
// branch silently SKIP the per-file loop entirely, instead of genuinely
// falling through to it, would pass that test, and the whole suite, without
// detection. This test uses a BEHIND-BY-ONE-AND-AHEAD fixture instead: the
// punt branch now has real work waiting below it, and this asserts that work
// actually happens.
//
// This is not a red/green cycle. The behavior under test is already correct
// and already accepted as this round's documented latent residual (see
// store.go's early ceiling check comment, just above the punt branch): when
// the early check's own read is contended, it punts silently, the per-file
// loop below still applies whatever migrations this binary already trusts,
// and the unconditional late check still catches the store being ahead
// afterward. This test PASSES on today's code and is expected to keep
// passing — it documents and pins behavior already shipped, not a new
// requirement.
func TestMigrateEarlyCeilingHookContendedStillAppliesTrustedPendingMigration(t *testing.T) {
	files := migrationFileNames(t)
	const fakeFutureVersion = "9999_fake_future.sql"
	path := filepath.Join(t.TempDir(), "early-ceiling-contended-behind-and-ahead.db")

	missing := buildStoreBehindByOne(t, path, files)

	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("open raw handle: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, fakeFutureVersion); err != nil {
		t.Fatalf("record fake future version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw handle: %v", err)
	}

	migrateEarlyCeilingErrorHook = func() error {
		return &codedError{"database is locked (5) (SQLITE_BUSY)", 5}
	}
	defer func() { migrateEarlyCeilingErrorHook = nil }()

	_, openErr := Open(path)
	if openErr == nil {
		t.Fatalf("Open(%q) succeeded on a store behind by %q and ahead by %q with a contended error\n"+
			"injected into the early ceiling check; want ErrStoreVersionAhead from the late check",
			path, missing, fakeFutureVersion)
	}
	if !errors.Is(openErr, ErrStoreVersionAhead) {
		t.Fatalf("Open(%q) = %v, want an error matching ErrStoreVersionAhead", path, openErr)
	}
	var verErr *StoreVersionAheadError
	if !errors.As(openErr, &verErr) {
		t.Fatalf("Open(%q) = %v, want *StoreVersionAheadError in the chain", path, openErr)
	}
	if len(verErr.Unknown) != 1 || verErr.Unknown[0] != fakeFutureVersion {
		t.Errorf("StoreVersionAheadError.Unknown = %v, want [%q]", verErr.Unknown, fakeFutureVersion)
	}
	wantMaxKnown := files[len(files)-1]
	if verErr.MaxKnown != wantMaxKnown {
		t.Errorf("StoreVersionAheadError.MaxKnown = %q, want %q", verErr.MaxKnown, wantMaxKnown)
	}

	// The key new assertion: even though Open() ultimately refused, the
	// per-file loop below the (punted) early check still did its real work in
	// the meantime — this binary's own pending migration landed in
	// schema_migrations before the late check's refusal fired. That is the
	// accepted residual the store.go comment now documents explicitly: a
	// contended early check punts, the per-file loop commits trusted
	// migrations, and only then does the late check catch the store being
	// ahead. A mutant that made the punt branch skip the loop instead of
	// falling through to it would leave `missing` absent here and fail this
	// assertion, even though every assertion above it would still pass.
	after := readSchemaMigrations(t, path)
	found := false
	for _, v := range after {
		if v == missing {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("schema_migrations = %v, want it to contain %q — the per-file loop must still apply\n"+
			"this binary's own pending migration even when the early ceiling check punts on a\n"+
			"contended read; a punt that silently skipped the loop instead of falling through to it\n"+
			"would leave this migration unapplied", after, missing)
	}
}

// TestMigrateEarlyCeilingHookNonContentionHardFails is Fix B's negative
// companion for the early check, mirroring
// TestMigrateBootstrapPrecheckHardFailsOnNonContention's shape for Fix A
// (migrate_bootstrap_precheck_test.go): a genuine NON-contention error on
// the early ceiling check must hard-fail immediately with THAT error, rather
// than being silently absorbed by the (unrelated) late check succeeding to
// catch the same store for a different reason.
//
// UNLIKE the contended case above, this one IS genuinely red on today's
// code, for a concrete and verifiable reason: migrateEarlyCeilingErrorHook
// has no call site yet (same as above), so the injected error is never
// consulted — Open() instead returns *StoreVersionAheadError from the
// untouched late check. That satisfies "Open() returned an error" but NOT
// "Open() returned THIS error": errors.Is(err, injected) is false, because
// the actual err in the chain is the late check's StoreVersionAheadError,
// not the early check's injected non-contention error. Once fix B's early
// check exists and calls this hook for real, a genuine non-contention error
// must surface immediately, before the per-file loop or late check ever
// run.
func TestMigrateEarlyCeilingHookNonContentionHardFails(t *testing.T) {
	files := migrationFileNames(t)
	const fakeFutureVersion = "9999_fake_future.sql"
	path := filepath.Join(t.TempDir(), "early-ceiling-noncontention.db")
	buildStoreAhead(t, path, files, fakeFutureVersion)

	injected := &codedError{"database or disk is full (13)", 13}
	migrateEarlyCeilingErrorHook = func() error { return injected }
	defer func() { migrateEarlyCeilingErrorHook = nil }()

	_, err := Open(path)
	if err == nil {
		t.Fatalf("Open(%q) succeeded despite a non-contention error injected into the early ceiling\n"+
			"check; want a hard failure", path)
	}
	if !errors.Is(err, injected) {
		t.Fatalf("Open(%q) = %v, want the early check's injected non-contention error in the chain\n"+
			"(errors.Is) — got a different error instead, which is this round's red: the early check\n"+
			"has no call site yet, so migrateEarlyCeilingErrorHook is never consulted and the error\n"+
			"actually returned comes from the untouched late check instead", path, err)
	}
}
