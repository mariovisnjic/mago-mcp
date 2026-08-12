package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Tests 5 and 6 of task 98's test plan: the REFUSAL path, and its inverse.
//
// These two are the reason the design specifies a package-level seam,
// `var chmodFile = os.Chmod` (precedent: internal/dashboard/git.go:8-10, a
// stubbable function so tests need not invoke the real thing). Both need
// os.Chmod to FAIL, and there is no hermetic way to make a real one fail on a
// file we own — measured, `chmod of a file inside a r-x dir (we own the file):
// err=<nil>`. Producing a genuine failure takes a foreign owner, a read-only
// mount, or root, none of which a `go test` may assume.
//
// They therefore reference two symbols the implementation introduces —
// chmodFile and ErrUnprotectedStore — and cannot compile until it does. They
// were kept OUT of the lane at RED for that reason: Go compiles a package's
// test files as one unit, so landing them would have made the whole
// internal/store test binary unbuildable and destroyed the RED evidence of the
// five tests that carry the defect. This file is the specified-but-unlanded
// obligation handed to GREEN; land it verbatim alongside the fix.

// TestOpenRefusesAStoreItCannotProtect is the fail-closed half: when the store
// is loose and mago cannot tighten it, Open refuses rather than serving a
// world-readable nonce. The measured real-world cause is a store owned by
// another uid — a planted file in a world-writable directory, or a shared store
// — where chmod returns EPERM and the mode stays 0644. The stub reproduces
// exactly that: an error, and no change to the mode.
func TestOpenRefusesAStoreItCannotProtect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	seed, err := Open(path)
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	claimNonce(t, seed, "nonce-a-foreign-owner-would-keep")
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("loosen %s to 0644: %v", path, err)
	}

	restore := chmodFile
	chmodFile = func(string, os.FileMode) error { return syscall.EPERM }
	t.Cleanup(func() { chmodFile = restore })

	st, err := Open(path)
	if !errors.Is(err, ErrUnprotectedStore) {
		t.Fatalf("Open of a 0644 store that cannot be tightened: err = %v, want ErrUnprotectedStore — a store whose nonce is readable by other local users must fail closed, not start", err)
	}
	if st != nil {
		st.Close()
		t.Errorf("Open returned a *Store alongside the refusal; a refused Open must hand back nothing usable")
	}
	// Which file and what mode, then WHY mago could not fix it and WHAT to do —
	// round 1's finding 38, which measured that shortening the refusal to
	// "%w: %s is mode %04o, want %04o" deletes both remedies and the explanation
	// with the whole package staying green. The design's own standard for a
	// fail-closed refusal was all four; a refusal the operator cannot act on is
	// a dead end, not a protection.
	for _, want := range []string{path, "0644", "mago could not change the mode", "chmod it to 0600", "MAGO_DB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not contain %q — the operator has to be told which file, what mode was observed, why mago could not fix it and what to do about it, or they cannot act on it", err, want)
		}
	}
}

// TestOpenSucceedsWhenTheFilesystemAlreadyReportsTightBits is the inverse, and
// it pins "the re-stat decides, not the chmod's error" as behaviour rather than
// as a comment. Some filesystems refuse or ignore a mode they cannot represent
// (FAT/exFAT mounted with fmask=, some FUSE mounts): with fmask=0077 every file
// reports 0600 while every chmod fails, and an implementation that failed on the
// chmod's error would refuse to start on a store that is not exposed at all.
func TestOpenSucceedsWhenTheFilesystemAlreadyReportsTightBits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	seed, err := Open(path)
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	claimNonce(t, seed, "nonce-on-a-mount-that-refuses-chmod")
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("tighten %s to 0600: %v", path, err)
	}

	restore := chmodFile
	chmodFile = func(string, os.FileMode) error { return syscall.EPERM }
	t.Cleanup(func() { chmodFile = restore })

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open of a store already at 0600 on a filesystem whose chmod fails: err = %v, want no error — the bits observed by the re-stat are the verdict, and these bits are tight", err)
	}
	t.Cleanup(func() { st.Close() })

	assertNoNonOwnerAccess(t, path, "store already at 0600 on a filesystem whose chmod fails")
}

// observedModes renders the store's three files and their modes for a failure
// message — absent ones included, because which files EXIST is half of what
// distinguishes one chmod position from another.
func observedModes(path string) string {
	var parts []string
	for _, f := range storeFiles(path) {
		fi, err := os.Stat(f)
		if err != nil {
			parts = append(parts, filepath.Base(f)+" absent")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %04o", filepath.Base(f), fi.Mode().Perm()))
	}
	return strings.Join(parts, ", ")
}

// TestTheChmodRunsBetweenTheTwoHandles is round 1's finding 36: a guard on
// WHERE the protection runs, not on whether it works.
//
// The whole fix depends on the call sitting between the migration handle's close
// and the live handle's open. Round 1's suite could not tell that position from
// "after the live handle is up and Ping-ed" — a variant that passed all seven
// tests — and moving it there is the single most plausible refactor a future
// reader makes, because "protect the store once everything is open" reads like
// tidying. What it actually does is give up the propagation the fix rests on: at
// the correct position the sidecars DO NOT EXIST (the migration handle's close
// deleted them) and the live handle recreates them at the tight mode it finds,
// whereas after the live handle is up they are already on disk at the OLD mode
// and their protection depends entirely on the best-effort sidecar loop —
// existing at 0644, carrying the nonce (which lives in the -wal until a
// checkpoint), for the window in between. A later reader who then drops that
// loop as redundant, propagation being what protects the sidecars, re-exposes
// the -wal with the suite still green.
//
// The observation costs no new production seam: chmodFile is already stubbable
// for tests 5 and 6, and the call log's LENGTH is the position. One at the
// correct position — the database file alone, the sidecars not being there to
// stat. Three after the live handle's open. Zero if the call is gone.
//
// This test therefore PASSES against today's implementation by design: it is a
// position guard, and today's position is correct. Its RED evidence is
// discrimination rather than failure — moved to after the live handle's Ping, it
// is the only test in the package that fails.
//
// The premise is set with an explicit os.Chmod (a store reopened at 0644) rather
// than by letting a fresh create inherit 0644 from the ambient mask, so the log
// means the same thing on a 0077 host — finding 35's lesson applied here.
func TestTheChmodRunsBetweenTheTwoHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	seed, err := Open(path)
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	claimNonce(t, seed, "nonce-from-the-previous-build")
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("loosen %s to 0644 (so there is a mode to fix, under any ambient umask): %v", path, err)
	}

	// Record and then delegate: the real chmod still has to happen, or the
	// re-stat that decides Open's verdict would see the loose bits and refuse.
	var calls []string
	restore := chmodFile
	chmodFile = func(name string, mode os.FileMode) error {
		calls = append(calls, name)
		return restore(name, mode)
	}
	t.Cleanup(func() { chmodFile = restore })

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open of an existing 0644 store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	if len(calls) != 1 || calls[0] != path {
		t.Errorf("the store's mode was changed by %d chmod call(s) — %q — want exactly one, of %q. Three (the database and both sidecars) means the protection ran after the live handle opened: the sidecars only exist to be stat-ed once that handle has created them, so they came up at the old loose mode and the nonce-bearing -wal was readable by any local user for the window before the best-effort loop reached it — and a later reader who drops that loop as redundant re-exposes it with every test still green. Zero means the protection did not run at all. This guard pins the call BELOW the live handle, not above it: a chmod placed before the migration handle logs one call here too (it finds no sidecars either, because the seed's close deleted them), and that position is caught by the umask-pinned fresh-create tests instead — the two guards are complementary, not redundant. Modes on disk now: %s",
			len(calls), calls, path, observedModes(path))
	}
}
