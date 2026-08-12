package store

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Task 98's file-mode contract. Written before the implementation, per the
// workflow.
//
// THE DEFECT. Open (store.go:246-359) protects a mode exactly once, and only on
// the branch that derives the path itself: os.MkdirAll(dir, 0o700) at :263 and
// os.Chmod(dir, 0o700) at :268 — both on the DIRECTORY. Nothing in Open ever
// touches the store FILE's mode, on either branch, so store.db and its two
// WAL-mode sidecars land at the 0644 SQLite asks for (measured identical under
// umask 022, 002 and 000 — the mode is the driver's request, not the umask's
// doing, so no ordinary umask protects it).
//
// dashboard_session.nonce (migration 0014) sits in that file in plaintext, and
// possession of it is the WHOLE of the proof the dashboard's /healthz serves:
// the adopter compares the served HMAC against the store's nonce by plain
// equality (serve.go:203-218). So any other local user can read the secret and
// be adopted as the dashboard port-holder, which is verbatim the HIGH finding
// migration 0014 exists to close.
//
// THE TRAP THESE TESTS EXIST TO CLOSE. SQLite propagates the database file's
// mode to the sidecars it creates, so a chmod has exactly one correct position:
// after the migration handle closes (whose clean close DELETES the sidecars)
// and before the live handle opens (which recreates them, inheriting the mode).
// A chmod placed after Open returns leaves store.db at 0600 and both sidecars
// at 0644 — and the nonce physically lives in the -wal: store.db does not
// contain the nonce bytes at all until a checkpoint. Such an implementation
// passes a store.db-only mode assertion, passes "can another local user open
// the database with SQLite" (it cannot: unable to open database file (14)), and
// still hands the secret to `strings` on the -wal. Hence every assertion below
// is phrased over all THREE files, and TestNonceIsNeverInAGroupOrWorldReadable-
// File asserts the property itself rather than a proxy for it.
//
// WHY perm&0o077 AND NOT A SECOND UID. Under POSIX, "no group and no other
// permission bits" IS "no non-owner access", so the bits are the property, not
// an approximation of it. A genuine cross-uid read was demonstrated (a user
// namespace mapping the file's owner out), but it depends on host configuration
// mago does not control — a /etc/subuid range, a capable newuidmap,
// unprivileged userns enabled, a world-traversable path — so as a `go test` it
// would skip on most machines and fail confusingly on some. The task's design
// evidence carries that run.
//
// WHAT IS DELIBERATELY NOT HERE. The design's test plan also specifies two
// tests of the REFUSAL path: a store mago cannot tighten must fail Open closed
// with a sentinel, and a filesystem that reports tight bits despite a failing
// chmod must still succeed (so that the re-stat decides, not the chmod's
// error). Both need os.Chmod to fail, and there is no hermetic way to make a
// real one fail on a file we own — measured, a chmod of a file inside an r-x
// directory succeeds; failing it needs a foreign owner, a read-only mount, or
// root. Both are therefore written against the package-level seam and the error
// sentinel the implementation introduces, neither of which exists yet, so they
// cannot compile in this stage and arrive with the implementation instead.

// storeFiles is the three files one store occupies on disk while a handle is
// open: the database and the two sidecars SQLite creates beside it in WAL mode.
// A clean Close deletes the sidecars, so every mode assertion here is made
// while the store is still open.
func storeFiles(path string) []string {
	return []string{path, path + "-wal", path + "-shm"}
}

// assertNoNonOwnerAccess fails for each of the store's three files whose mode
// carries a group or other bit, naming WHICH file leaked and the mode observed.
// Naming the file is the assertion's point, not politeness: a chmod in the
// wrong position leaves store.db tight and the -wal — the file the nonce is
// actually in — loose, and a message that only said "bad mode" would not tell
// those two implementations apart.
func assertNoNonOwnerAccess(t *testing.T, path, when string) {
	t.Helper()
	for _, f := range storeFiles(path) {
		fi, err := os.Stat(f)
		if err != nil {
			t.Errorf("%s: %v — all three files must be present for their modes to be asserted", when, err)
			continue
		}
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s: %s is mode %04o (%v), so another local user can read it; want no group or other bits (perm&0o077 == 0, e.g. 0600)",
				when, filepath.Base(f), perm, perm)
		}
	}
}

// pinUmask fixes the process umask at 0022 for one test, and is round 1's
// finding 35: the three tests that exercise a FRESH create assert
// perm&0o077 == 0 on a file SQLite asks for at 0644, and 0644 is only what lands
// if the ambient mask lets those bits through. On a hardened host (umask 0077)
// the file is created 0600 by the mask alone, the assertion holds with no fix
// present at all, and the test stops discriminating: measured against main's
// store.go — no protection whatsoever — the three of them FAIL under umask 0022
// and PASS under 0077. That is not a theoretical gap: it is exactly the umask
// under which the design's rejected P0 position (chmod before the migration
// handle, which ENOENTs on a fresh store and so silently no-ops the creation
// case) passes the whole suite. Tests 3, 5, 6, 7 and 8 do not need this because
// they set their loose premise with an explicit os.Chmod.
//
// 0022 rather than 0000 because 0022 is the premise the tests were written
// against and the ordinary default; the point is to pin the mask, not to widen
// it. syscall.Umask is process-global and not goroutine-safe, so this is
// set-and-restore within one test — which makes these tests order-sensitive if
// anything in this package ever calls t.Parallel(). Nothing does, repo-wide.
func pinUmask(t *testing.T) {
	t.Helper()
	prev := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(prev) })
}

// claimNonce writes through the store's own dashboard claim — the same call the
// dashboard makes on winning the bind — so the -wal holds real content (and, in
// the nonce test, the secret itself) rather than being an empty file.
func claimNonce(t *testing.T, st *Store, nonce string) {
	t.Helper()
	if err := st.ClaimDashboard(context.Background(), nonce); err != nil {
		t.Fatalf("claim dashboard nonce %q: %v", nonce, err)
	}
}

// TestStoreFileAndSidecarsAreNotWorldReadable is acceptance criterion 1: a
// caller-supplied path cannot leave the store readable by another local user.
// The temp dir is widened to 0777 to model the measured MAGO_DB=/tmp/mago.db
// configuration, where no directory protects the file either — t.TempDir() is
// 0700, which would hide the defect behind an ancestor's mode.
func TestStoreFileAndSidecarsAreNotWorldReadable(t *testing.T) {
	pinUmask(t) // this test's 0644 premise is the mask's to grant — see pinUmask
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatalf("widen %s to 0777: %v", dir, err)
	}
	path := filepath.Join(dir, "test.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	claimNonce(t, st, "nonce-that-lands-in-the-wal")

	assertNoNonOwnerAccess(t, path, "store created at a caller-supplied path inside a 0777 directory")

	// Round 1's finding 37, and the other half of the contract: mago tightens
	// the store FILE and never the mode of a directory the operator chose. The
	// default-path branch legitimately creates and chmods its own 0700 directory
	// (test 4); on a caller-supplied path the same move is the overreach the
	// design rejected, and finding 37 measured that injecting
	// chmodFile(filepath.Dir(path), 0o700) leaves the whole suite green. The dir
	// is already widened to 0777 above, so the guard costs two lines and is
	// umask-independent.
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("re-stat the caller-supplied directory %s after Open: %v", dir, err)
	}
	if perm := di.Mode().Perm(); perm != 0o777 {
		t.Errorf("the caller-supplied directory %s is mode %04o after Open, want the 0777 it was given, unchanged — mago protects the store file and must never change the mode of a directory the operator picked", dir, perm)
	}
}

// TestNonceIsNeverInAGroupOrWorldReadableFile is acceptance criterion 3, and
// the only position-independent test of the three: instead of assuming which
// file holds the secret, it looks for the nonce's bytes in each of the three
// and requires whichever files carry it to be unreadable by a non-owner. That
// is what a chmod in the wrong position cannot satisfy, and what a future
// change that checkpoints the nonce into a loose main file could not slip past
// either.
func TestNonceIsNeverInAGroupOrWorldReadableFile(t *testing.T) {
	pinUmask(t) // this test's 0644 premise is the mask's to grant — see pinUmask
	path := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	// The shape of a real one — serve.go's newNonce is 16 crypto/rand bytes,
	// hex — but a literal rather than a random value, so a failure can quote
	// exactly what was searched for.
	const nonce = "9b1e61b957c5e8f9252a95be54eea1d8"
	claimNonce(t, st, nonce)

	var carriers []string
	for _, f := range storeFiles(path) {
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
			t.Errorf("the dashboard nonce %q is in %s, and %s is mode %04o (%v): another local user reads the secret straight out of the bytes — no SQLite needed, `strings` finds it — and possession of the nonce is the whole of the proof /healthz serves, so they can impersonate the dashboard port-holder; want no group or other bits (perm&0o077 == 0)",
				nonce, name, name, perm, perm)
		}
	}
	if len(carriers) == 0 {
		t.Fatalf("the nonce %q is in none of store.db, store.db-wal or store.db-shm after ClaimDashboard, so this test asserted nothing and would pass for the wrong reason; the claim is not reaching disk the way the design measured it", nonce)
	}
	t.Logf("the nonce is carried by: %v", carriers)
}

// TestExistingLooseStoreIsTightenedOnOpen is acceptance criterion 2 and pins
// the design's decision (b): a store already on disk at 0644 — which is every
// store any previous build created — is tightened in place on the next Open,
// silently, and is NOT refused. The refusal alternative was rejected because
// the 0644 carries no ambiguity of intent (SQLite asked for it; no operator
// chose it), and because the sibling line at store.go:266-270 already tightens
// an existing 0755 directory on upgrade rather than refusing it. The chmod
// below is explicit rather than inherited so the test models 0644 under any
// ambient umask.
func TestExistingLooseStoreIsTightenedOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	claimNonce(t, first, "nonce-from-the-old-build")
	if err := first.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("loosen %s to 0644 (the state a pre-fix build leaves): %v", path, err)
	}

	second, err := Open(path)
	if err != nil {
		t.Fatalf("Open of an existing 0644 store returned %v; want no error — a pre-existing loose store is tightened in place, not refused, or every operator upgrading with a store on disk finds the server suddenly unstartable", err)
	}
	t.Cleanup(func() { second.Close() })
	claimNonce(t, second, "nonce-from-the-new-build")

	assertNoNonOwnerAccess(t, path, "reopened a store left at 0644 by a previous build")
}

// TestDefaultPathStoreFileIsTightened covers the branch that derives the path
// itself (MAGO_DB unset). Two assertions, and the first is a regression guard
// rather than the point: the directory must STILL be 0700, because the file's
// protection has to be added without disturbing the protection that already
// exists at store.go:263,268. The second is the point: inside that 0700
// directory the file is still 0644 today, so its confidentiality depends
// entirely on one ancestor's mode — measured on the live store of the machine
// this was written on, 644 store.db inside a 700 ~/.mago-mcp. One archive
// restore that drops modes, one chmod -R on ~, or one backup tool that copies
// the file out, and the only control is gone.
func TestDefaultPathStoreFileIsTightened(t *testing.T) {
	pinUmask(t) // this test's 0644 premise is the mask's to grant — see pinUmask
	home := t.TempDir()
	t.Setenv("HOME", home) // how os.UserHomeDir is redirected on Linux
	st, err := Open("")
	if err != nil {
		t.Fatalf("open default-path store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	claimNonce(t, st, "nonce-on-the-default-path")

	dir := filepath.Join(home, ".mago-mcp")
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Errorf("%s is mode %04o (%v), want 0700 — the directory protection at store.go:263,268 must survive the file fix", dir, perm, perm)
	}

	assertNoNonOwnerAccess(t, filepath.Join(dir, "store.db"), "store created on the default path")
}

// TestConcurrentHolderSidecarsAreTightened covers the one residual the
// sidecar-propagation argument does not reach. Propagation is what makes a
// single chmod of the db file sufficient — the live handle recreates the
// sidecars at the file's mode — but that only holds because the migration
// handle's close DELETED them first. When a second CONNECTION to the same inode
// is still open, the close deletes nothing, the 0644 sidecars survive, and a
// chmod of the db file alone never reaches them. It is NOT a second mago
// process — measured, that process's own Close() unlinks the pair and the live
// handle recreates it at the tight mode. It is an in-process second handle (what
// this test uses) or a third-party C-SQLite client: `sqlite3 $MAGO_DB`, a DB
// browser, python's sqlite3, a backup script. Measured with a db-file-only fix:
// db=0600 wal=0644 shm=0644 — so this test is RED against that fix as well as
// against today's absence of one, and an explicit best-effort chmod of any
// sidecar already on disk was measured to close it with both handles unharmed.
func TestConcurrentHolderSidecarsAreTightened(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")

	// Seed the store the way a pre-fix build left it, then close, so nothing of
	// ours is holding it when the stale holder arrives.
	seed, err := Open(path)
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	claimNonce(t, seed, "nonce-from-the-seed")
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("loosen %s to 0644: %v", path, err)
	}

	// The holder stands in for any second connection to the same inode — an
	// in-process handle, or a third-party C-SQLite client such as `sqlite3
	// $MAGO_DB`. A raw handle on the store's own DSN, whose write recreates both
	// sidecars and whose presence stops the close unlinking them. They are then
	// chmod-ed explicitly, exactly as the db file was, so the 0644 the scenario
	// is about does not depend on the ambient umask.
	stale, err := sql.Open("sqlite", dsn(path, "foreign_keys(ON)"))
	if err != nil {
		t.Fatalf("open the stale holder: %v", err)
	}
	t.Cleanup(func() { stale.Close() })
	if err := (&Store{db: stale}).ClaimDashboard(ctx, "nonce-from-the-stale-holder"); err != nil {
		t.Fatalf("stale holder write: %v", err)
	}
	for _, sidecar := range storeFiles(path)[1:] {
		if err := os.Chmod(sidecar, 0o644); err != nil {
			t.Fatalf("loosen %s to 0644 (the stale holder must leave loose sidecars for this test to mean anything): %v", filepath.Base(sidecar), err)
		}
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open with a stale 0644 holder still alive: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	assertNoNonOwnerAccess(t, path, "reopened a 0644 store while a stale holder keeps its sidecars alive")

	// And both handles still work: tightening files another process has open
	// must not disturb it, since the mode is checked at open, not per read.
	const after = "nonce-after-the-tightening"
	if err := st.ClaimDashboard(ctx, after); err != nil {
		t.Fatalf("the new handle's write after the tightening: %v", err)
	}
	got, err := (&Store{db: stale}).DashboardNonce(ctx)
	if err != nil {
		t.Fatalf("the stale holder's read after the tightening: %v", err)
	}
	if got != after {
		t.Errorf("the stale holder reads nonce %q, want %q — the two handles are no longer seeing the same database", got, after)
	}
}
