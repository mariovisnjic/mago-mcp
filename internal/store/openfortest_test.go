package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Task 149's contract. Written before the implementation, per the workflow.
//
// THE COST. Every test in this repo opens a fresh store, and every fresh store
// applies all 30 migrations at SQLite's default synchronous=FULL — the DSN
// (store.go:443-452) sets journal_mode(WAL), busy_timeout(5000) and _txlock,
// never synchronous. Measured in the investigation, n=10 on disk:
//
//	production Open:                      64.2ms per open
//	both handles + synchronous(OFF):      24.0ms per open
//	CPU floor (tmpfs, sync irrelevant):   ~21ms per open
//
// so ~40ms of every open is pure fsync, times roughly 370 stores per suite run:
// `go test ./... -count=1` measured 38.56s on disk against 13.33s with
// TMPDIR=/dev/shm. A test fixture's durability is worthless — the database is
// deleted with the temp dir moments later — so the fixture should not pay for
// it.
//
// THE FIX these tests are written against (design, alternative a): an exported
// OpenForTest(path) that is Open(path) with synchronous(OFF) threaded into BOTH
// handles — the migration handle (store.go:549), where the 30-commit fsync
// storm lives, and the live handle (store.go:570), whose every test write
// otherwise pays a FULL-sync WAL commit. Production Open changes nothing: the
// verbatim pins at dsn_test.go:73-77 stay untouched, and the FULL read-back
// below pins the durability default behaviorally as well.
//
// LAYERING NOTE, for the consolidator. The live handle is pinned by read-back
// (PRAGMA synchronous is per-connection state, observable through the pool).
// The MIGRATION handle cannot be: it is closed before OpenForTest returns, and
// unlike foreign_keys — whose OFF/ON inverts a rebuild migration's outcome,
// which is how TestMigrationHandleKeepsForeignKeysOff pins that handle —
// synchronous changes no observable result, only whether commits fsync. So the
// migration-handle half of the contract is pinned at the composition layer, the
// same layer-1 shape dsn_test.go uses: the expected DSN is DERIVED from the
// existing production pin by inserting exactly one _pragma=synchronous(OFF)
// and nothing else, so "production plus one pragma" is literal and the two
// pins can never drift apart.

// TestOpenForTestSynchronousOff is the headline: a store opened for a test
// fixture runs with synchronous=OFF on the live handle, and everything else
// the DSN establishes is exactly what production gets.
func TestOpenForTestSynchronousOff(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenForTest: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	var sync int
	if err := st.db.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil {
		t.Fatalf("read synchronous: %v", err)
	}
	if sync != 0 {
		t.Errorf("PRAGMA synchronous on an OpenForTest store = %d, want 0 (OFF) —\n"+
			"the whole point of the seam is that a throwaway fixture stops paying\n"+
			"~40ms of fsync per open plus a FULL-sync commit per write", sync)
	}

	// Everything else is production configuration: OFF must be the ONLY
	// difference. effectivePragmas (dsn_test.go) reads the three settings the
	// DSN exists to establish, through the pool the store actually uses.
	journal, busy, fk := effectivePragmas(t, st)
	if journal != "wal" {
		t.Errorf("journal_mode on an OpenForTest store = %q, want wal", journal)
	}
	if busy != 5000 {
		t.Errorf("busy_timeout on an OpenForTest store = %d, want 5000", busy)
	}
	if fk != 1 {
		t.Errorf("foreign_keys on an OpenForTest store = %d, want 1", fk)
	}

	// And it is a working store, not just an opened handle — the same clause
	// dsn_test.go's accepted table uses.
	if _, err := st.CreateTask(context.Background(), "opened for test", "", "", "", ""); err != nil {
		t.Errorf("CreateTask on an OpenForTest store: %v", err)
	}
}

// TestOpenSynchronousStaysFull is acceptance criterion 1's other half, pinned
// behaviorally: the production Open path keeps today's durability. 2 is FULL,
// SQLite's compiled-in default, which the driver never changes and the DSN
// must not start changing — the verbatim pins at dsn_test.go:73-77 guard the
// string, this guards the effect.
func TestOpenSynchronousStaysFull(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	var sync int
	if err := st.db.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil {
		t.Fatalf("read synchronous: %v", err)
	}
	if sync != 2 {
		t.Errorf("PRAGMA synchronous on a production Open store = %d, want 2 (FULL) —\n"+
			"OpenForTest exists so that production durability does NOT move; if this\n"+
			"changed, the seam leaked into the production path", sync)
	}
}

// TestOpenForTestComposedDSNs pins the migration-handle half of the contract
// at the composition layer (see the layering note above): the two DSNs
// OpenForTest hands to sql.Open are the production DSNs with exactly one
// added _pragma=synchronous(OFF) and no other change.
//
// The expected strings are DERIVED from wantLiveDSN/wantMigrationDSN
// (dsn_test.go:73-77) rather than written out, so this pin and the production
// pin cannot drift apart: url.Values.Encode() keeps _pragma values in
// insertion order and sorts _pragma before _txlock, so appending the test
// pragma after the handle's foreign_keys lands it immediately before
// "&_txlock" — one Replace, applied once.
func TestOpenForTestComposedDSNs(t *testing.T) {
	const added = "&_pragma=synchronous%28OFF%29&_txlock"
	for _, c := range []struct {
		name string
		fk   string
		base string
	}{
		{"live handle", "foreign_keys(ON)", wantLiveDSN},
		{"migration handle", "foreign_keys(OFF)", wantMigrationDSN},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := strings.Replace(c.base, "&_txlock", added, 1)
			if got := dsn(dsnPinPath, c.fk, "synchronous(OFF)"); got != want {
				t.Errorf("OpenForTest %s DSN\n got %q\nwant %q\n"+
					"— the production DSN plus exactly one _pragma=synchronous(OFF);\n"+
					"anything else changed means the seam is not \"production plus one\n"+
					"pragma\" any more", c.name, got, want)
			}
		})
	}
}

// TestOpenForTestRefusesDSNShapedPath: the seam must route through the same
// checkDBPath pipeline as Open. A test helper that reached synchronous=OFF by
// concatenating a suffix onto the path would be exactly the injection surface
// task 95 closed (dsn_test.go, TestOpenRefusesDSNShapedPath) — and a '?' path
// accepted HERE would let a test's DSN-shaped fixture path silently shadow the
// store's parameters, the defect all over again. Two cases, not the full
// table: the property under test is "same pipeline", not the pipeline itself,
// which dsn_test.go already walks case by case.
func TestOpenForTestRefusesDSNShapedPath(t *testing.T) {
	for _, c := range []struct {
		name string
		path func(dir string) string
	}{
		// The inversion attack: a path that would put synchronous BACK to FULL
		// by shadowing — refused for its '?', like every DSN-shaped path.
		{"synchronous shadow", func(d string) string {
			return filepath.Join(d, "store.db") + "?_pragma=synchronous(FULL)&"
		}},
		{"in-memory", func(string) string { return ":memory:" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := c.path(dir)
			st, err := OpenForTest(path)
			if st != nil {
				st.Close()
			}
			if err == nil {
				t.Fatalf("OpenForTest(%q) succeeded; it must refuse what Open refuses —\n"+
					"a separate, laxer path check on the test seam is a second door into\n"+
					"the DSN", path)
			}
			if !errors.Is(err, ErrBadDBPath) {
				t.Errorf("OpenForTest(%q) error is not ErrBadDBPath: %v", path, err)
			}
			assertEmptyDir(t, dir, "the directory the refused path pointed into")
		})
	}
}

// TestOpenForTestAppliesRealMigrations is acceptance criterion 2: the seam
// changes HOW commits are synced, never WHAT runs. Every embedded migration
// file applies, counted against the directory itself (migrationFiles,
// dsn_test.go) so the expectation follows the directory instead of a number
// that goes stale.
func TestOpenForTestAppliesRealMigrations(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenForTest: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	if got, want := migrationsRecorded(t, st.db), len(migrationFiles(t)); got != want {
		t.Errorf("%d of %d migrations recorded after OpenForTest — the test seam\n"+
			"must run the real migration runner over the real files; a store that\n"+
			"skipped or snapshot them would let migration defects hide from every\n"+
			"test that opens through the seam", got, want)
	}
}
