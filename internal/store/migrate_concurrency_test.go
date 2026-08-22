package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
)

// Task 152's concurrent-migrate contract, written before the implementation,
// per the workflow.
//
// THE DEFECT (design §1, §4 cells 1-2). migrate()'s applied-check
// (store.go:1268-1276, `SELECT EXISTS(...)` issued on s.db) runs OUTSIDE the
// per-migration transaction that applies it (store.go:1285-1308, tx.Begin()).
// Two independent *Store handles opening the same one-migration-behind file
// can both read exists=false before either commits its apply, so the
// busy_timeout(5000) loser — having already decided, on stale information, to
// apply — re-runs the migration DDL a second time against a schema the winner
// already changed: "duplicate column" / "table already exists", surfaced as
// migrate()'s "apply %s: %w" wrap, then "migrate: %w" (store.go:575), then a
// hard startup failure in both cmd/mago-mcp and cmd/dashboard (both call
// store.Open and log.Fatalf on any non-ErrBadDBPath error).
//
// concurrency_test.go's runContendedAt opens its handles SEQUENTIALLY
// (concurrency_test.go:98-108): each Open() call fully completes (migrate
// included — Open blocks on migrate before returning, store.go:573-576)
// before the next handle is opened, so no two migrate() calls are ever in
// flight together in that suite. This file is what actually races two
// Open() calls against a store missing its newest migration.
//
// WHY TWO GOROUTINES WITH TWO INDEPENDENT *sql.DB ARE A FAITHFUL
// REPRODUCTION OF THE REAL TWO-PROCESS BUG (design §8). Each store.Open(path)
// call creates a brand-new sql.DB connection pool (store.go:569,590) — fresh
// OS file descriptors and SQLite connections onto the same on-disk file.
// modernc.org/sqlite's locking (BEGIN IMMEDIATE's reserved lock,
// busy_timeout's retry loop) is real POSIX/SQLite file-level locking, which by
// design does not distinguish "another connection in this OS process" from "a
// connection in a different process" — that is the entire point of
// file-level locking, and it is exactly what concurrency_test.go's own
// 3-handle harness already relies on (and what task 94/95 validated their fix
// against). What Go's sql.DB pooling WOULD serialize is multiple operations
// sharing the SAME sql.DB's pooled connections — irrelevant here, since each
// racer gets its own, independent handle via its own store.Open call.

// migrationFileNames returns every embedded migration's filename, sorted —
// the same set migrate() itself builds at store.go:1259-1265, read straight
// off disk (this package's tests run with cwd=internal/store, the same
// assumption design_migration_test.go:31 already makes) rather than through
// the embed.FS, so a fixture can apply "all but the last" without an exported
// hook into the embedded set.
func migrationFileNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".sql" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	return files
}

// buildStoreBehindByOne creates a fresh database at path with every
// migration EXCEPT the newest one already applied and recorded — the
// "behind" state (design §4) that exposes the TOCTOU: any Open() against
// this file still has exactly one migration of real work to do, which is
// what makes two racing Opens contend on the SAME file instead of both
// finding nothing left to apply. Returns the newest (not-yet-applied)
// migration's filename.
func buildStoreBehindByOne(t *testing.T, path string, files []string) (missing string) {
	t.Helper()
	if len(files) < 1 {
		t.Fatalf("no migration files found")
	}
	behind := files[:len(files)-1]
	missing = files[len(files)-1]

	// journal_mode(WAL) alongside the store's own idiom (task 152 round 2,
	// finding 298): every real store is WAL from its first Open() onward, and
	// a fixture built in SQLite's default rollback-journal mode races under a
	// different locking regime (readers block a writer, rather than WAL's
	// readers-never-block-a-writer) than the store this file races.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, name := range behind {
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
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	return missing
}

// TestMigrateConcurrentOpenAppliesExactlyOnce is task 152 acceptance
// criterion 1: two independent store.Open() calls, racing on a store that is
// behind by exactly one migration, must both succeed AND the migration must
// land exactly once — never zero (a silently-lost apply) and never twice
// (the duplicate-apply failure this test is written against).
//
// The barrier releases both racers together (a closed channel, the same
// shape concurrency_test.go's runContendedAt uses at concurrency_test.go:
// 131-159), so contention is CREATED rather than raced for. It runs over
// multiple trials with a FRESH database per trial: the race is
// timing-dependent (both goroutines' unlocked "check" read has to land
// before either's locked "apply" commits), so a single trial could get lucky
// even on the unfixed code — concurrency_test.go's own header comment gives
// the identical reasoning for why its criterion 1 runs 90 attempts, not 1.
//
// This asserts the CORRECT (fixed) outcome only — both opens succeed, and
// the migration lands exactly once. It never treats "one racer fails" or
// "the migration lands twice" as an acceptable branch: pinning today's racy
// failure as expected behavior is exactly what this task's risk_class
// ("concurrent") drift-check question exists to catch.
func TestMigrateConcurrentOpenAppliesExactlyOnce(t *testing.T) {
	files := migrationFileNames(t)

	const trials = 20
	for trial := 0; trial < trials; trial++ {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("behind-%d.db", trial))
		missing := buildStoreBehindByOne(t, path, files)

		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, 2)
		stores := make([]*Store, 2)
		wg.Add(2)
		for i := 0; i < 2; i++ {
			go func(i int) {
				defer wg.Done()
				<-start // both racers leave the gate together
				st, err := Open(path)
				errs[i] = err
				stores[i] = st
			}(i)
		}
		close(start)
		wg.Wait()

		trialFailed := false
		for i, err := range errs {
			if err != nil {
				trialFailed = true
				t.Errorf("trial %d: racer %d: Open(%q) = %v, want nil — both concurrent opens of a\n"+
					"store behind by one migration must succeed; this is the duplicate-apply defect\n"+
					"design §1/§4 describes (the applied-check running outside the per-migration\n"+
					"transaction, store.go:1268-1276)",
					trial, i, path, err)
			}
		}
		for _, st := range stores {
			if st != nil {
				st.Close()
			}
		}
		if trialFailed {
			continue // no point counting rows on a trial that already errored
		}

		// The row COUNT, not merely the absence of an error — the same
		// discipline concurrency_test.go's countRows helper follows
		// (concurrency_test.go:57-73): a writer that reports success without
		// the row actually landing, or landing twice, is exactly the
		// silent-loss / duplicate-apply shape this test exists to catch, and
		// only a fresh read tells those apart from a clean "ok, nil error".
		//
		// A RAW handle, not Open(path) (task 152 round 2, finding 296):
		// Open() itself runs migrate(), which — being idempotent by design —
		// would silently APPLY the "lost" migration right here if a racer had
		// actually lost it, making the 0-row branch below structurally
		// unreachable; the count would always read back 1 regardless of what
		// the racers actually left behind. A plain sql.Open with no migrate()
		// call reads the racers' own aftermath, unrepaired.
		verify, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
		if err != nil {
			t.Fatalf("trial %d: open raw verify handle: %v", trial, err)
		}
		var n int
		if err := verify.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, missing).Scan(&n); err != nil {
			verify.Close()
			t.Fatalf("trial %d: count schema_migrations rows for %s: %v", trial, missing, err)
		}
		verify.Close()
		if n != 1 {
			t.Errorf("trial %d: schema_migrations has %d row(s) for %s, want exactly 1 (0 = lost, 2+ = duplicate-applied)",
				trial, n, missing)
		}
	}
}
