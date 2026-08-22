package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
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
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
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
