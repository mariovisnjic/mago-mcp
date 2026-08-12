package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Test 8, round 1's finding 34: the store's protection must survive MAGO_DB
// naming the store through a SYMLINK.
//
// THE DEFECT. protectStoreFile derives its sidecar names by concatenating onto
// the path it was handed (store.go:289, path+"-wal" / path+"-shm"), but SQLite
// resolves symlinks before it names the files it creates beside the database, so
// the sidecars are called after the TARGET. With MAGO_DB pointing at a symlink
// the loop therefore stats store.db-wal and store.db-shm — names nothing ever
// creates — and `continue`s past both, while the db-file half still works
// (os.Stat and os.Chmod follow symlinks, so the target goes tight and the
// re-stat passes). Open reports success, and target.db-wal keeps the mode it had.
//
// WHY A CONCURRENT HOLDER IS PART OF THE PREMISE. With no other process on the
// store, the migration handle's clean close deletes both sidecars and the live
// handle recreates them from the now-tight db file, so the skipped loop costs
// nothing — measured, and measured for a crash-orphaned pair too. What keeps a
// loose pair alive across that close is another handle on the same database,
// which is the one residual the loop exists for. So this test is test 7's shape
// with one thing changed: the path mago is given is a symlink. Test 7 passes
// today; this one cannot, and the difference between them is the whole finding.
//
// WHAT IT ASSERTS, AND WHY OVER THE RESOLVED PATH. Every mode assertion is made
// over target.db and its sidecars, because those are the files that exist; a
// test that asserted over the link's names would find nothing to stat and say
// so. The second half then asserts the property rather than a proxy for it: the
// nonce's bytes are searched for, and whichever file carries them must be
// unreadable by a non-owner. Before a checkpoint that file is the -wal — the
// exact file this defect leaves at 0644.
//
// UMASK-INDEPENDENT, like tests 3 and 7 and unlike round 1's tests 1, 2 and 4
// (finding 35): the loose premise is set with an explicit os.Chmod rather than
// inherited from the ambient mask, so the test means the same thing on a 0077
// host.
func TestSymlinkedPathConcurrentHolderSidecarsAreTightened(t *testing.T) {
	ctx := context.Background()

	// The layout an operator gets from `ln -s /data/mago/target.db
	// ~/.mago-mcp/store.db` or from dotfile management: MAGO_DB names a symlink,
	// the store itself lives elsewhere. The resolved directory is 0700 here — the
	// exposure under test is the FILE's mode, and leaning on a private ancestor
	// would only hide it.
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatalf("create the resolved directory %s: %v", realDir, err)
	}
	target := filepath.Join(realDir, "target.db")
	link := filepath.Join(dir, "store.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}

	// Seed through the link, exactly as MAGO_DB=<link> would, then close so
	// nothing of ours holds the store when the third-party holder arrives.
	seed, err := Open(link)
	if err != nil {
		t.Fatalf("seed the store through the symlink: %v", err)
	}
	claimNonce(t, seed, "nonce-from-the-seed")
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatalf("loosen %s to 0644 (the state a pre-fix build leaves): %v", target, err)
	}

	// The third-party holder: a raw handle on the store's own DSN — `sqlite3
	// $MAGO_DB` left open, a DB browser, a backup script. Its write recreates
	// both sidecars, which are then loosened explicitly so the scenario does not
	// depend on the ambient umask.
	holder, err := sql.Open("sqlite", dsn(target, "foreign_keys(ON)"))
	if err != nil {
		t.Fatalf("open the third-party holder: %v", err)
	}
	t.Cleanup(func() { holder.Close() })
	if err := (&Store{db: holder}).ClaimDashboard(ctx, "nonce-from-the-holder"); err != nil {
		t.Fatalf("the holder's write: %v", err)
	}
	for _, sidecar := range storeFiles(target)[1:] {
		if err := os.Chmod(sidecar, 0o644); err != nil {
			t.Fatalf("loosen %s to 0644 (the holder must leave loose sidecars for this test to mean anything): %v", filepath.Base(sidecar), err)
		}
	}

	// The mechanism, asserted as a premise rather than assumed: the sidecars are
	// named after the RESOLVED target, and the names protectStoreFile builds by
	// concatenation do not exist. If a future SQLite named them after the link
	// instead, the loop would find them, this test would pass, and it would be
	// passing for a reason that has nothing to do with the finding — so say so
	// here instead.
	if _, err := os.Stat(target + "-wal"); err != nil {
		t.Fatalf("stat %s before mago's Open: %v — the holder must keep a sidecar alive beside the RESOLVED target for this test to assert anything", filepath.Base(target)+"-wal", err)
	}
	if _, err := os.Stat(link + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat %s: err = %v, want a not-exist error — this test's whole premise is that SQLite names the sidecars after the resolved target, so the name protectStoreFile builds from the unresolved path must not exist", filepath.Base(link)+"-wal", err)
	}

	st, err := Open(link)
	if err != nil {
		t.Fatalf("Open of a symlinked store path with a 0644 third-party holder alive: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	assertNoNonOwnerAccess(t, target, "reopened a 0644 store through a symlinked path while a third-party holder keeps the resolved sidecars alive")

	// And the secret itself, not just the bits: a fresh claim through the store
	// mago just opened, then looked for by its bytes in each of the three files.
	// A literal rather than a random value so a failure can quote what was
	// searched for.
	const nonce = "4d0c8fbb2d6a5741b0e37b9ac1f5d2e6"
	claimNonce(t, st, nonce)

	var carriers []string
	for _, f := range storeFiles(target) {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Errorf("read %s to scan it for the nonce: %v", filepath.Base(f), err)
			continue
		}
		if !bytes.Contains(data, []byte(nonce)) {
			continue
		}
		name := filepath.Base(f)
		carriers = append(carriers, name)
		fi, err := os.Stat(f)
		if err != nil {
			t.Errorf("stat %s: %v", name, err)
			continue
		}
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s is mode %04o (%v) and %d bytes: the nonce %q lives here before a checkpoint, so `strings %s` hands any other local user the secret that authenticates the dashboard port-holder — a symlinked MAGO_DB skipped the sidecar pass entirely, because it looked for %s; want no group or other bits (perm&0o077 == 0)",
				name, perm, perm, len(data), nonce, name, filepath.Base(link)+"-wal")
		}
	}
	if len(carriers) == 0 {
		t.Fatalf("the nonce %q is in none of %s, -wal or -shm after ClaimDashboard, so this test asserted nothing and would pass for the wrong reason", nonce, filepath.Base(target))
	}
	t.Logf("the nonce is carried by: %v", carriers)

	// Both handles still work: tightening files another process has open must not
	// disturb it, since the mode is checked at open, not per read.
	got, err := (&Store{db: holder}).DashboardNonce(ctx)
	if err != nil {
		t.Fatalf("the holder's read after mago's Open: %v", err)
	}
	if got != nonce {
		t.Errorf("the holder reads nonce %q, want %q — the two handles are no longer seeing the same database", got, nonce)
	}
}
