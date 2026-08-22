package dashboard

// COMPILE-BOUNDARY red-stage file for task 106.
//
// These two tests assert behaviour only reachable through the new surface GREEN
// introduces, so they cannot compile against today's code:
//   - gitFullDiff's new signature:
//         func(worktree string) ([]fileDiff, []fileErr, error)
//   - the new type:  fileErr struct { Path, Msg string }
//
// Against today's git.go (gitFullDiff returns (string, error); no fileErr type)
// this file DOES NOT COMPILE — that is the intended RED evidence for finding 28
// (a failed per-file diff must be surfaced, not swallowed) and the surfacing
// half of finding 21 (a timed-out per-file diff appears in FileErrs). GREEN's
// signature change plus the fileErr type make this file compile and pass; GREEN
// writes NO new test code here — it only makes the symbols exist.
//
// findFileDiff and fifoReturnBudget are shared from git_canonical_test.go.

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// hasFileErr reports whether any surfaced per-file error is for path.
func hasFileErr(ferrs []fileErr, path string) bool {
	for _, fe := range ferrs {
		if fe.Path == path {
			return true
		}
	}
	return false
}

// TestGitFullDiffSurfacesUnreadableFile pins finding 28. Today an unreadable
// untracked file's per-file diff exits 128 and the `err == nil` guard silently
// drops it, so the reader gets a page that LOOKS complete. The fix surfaces the
// failure in FileErrs while the readable sibling still renders — a partial page
// that is visibly partial.
func TestGitFullDiffSurfacesUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses mode-000, the file would still be readable")
	}
	dir, git, write := argvTestRepo(t)

	write("seed.txt", "seed\n")
	git("add", "seed.txt")
	git("commit", "-m", "seed")

	write("ok.txt", "readable\n")   // sibling that must still render
	write("secret.txt", "secret\n") // per-file diff will exit 128
	secret := filepath.Join(dir, "secret.txt")
	if err := os.Chmod(secret, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(secret, 0o644) }) // let TempDir cleanup remove it

	files, ferrs, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff top-level err: %v", err)
	}
	if _, ok := findFileDiff(files, "ok.txt"); !ok {
		t.Errorf("readable sibling ok.txt was suppressed; a partial page must still show the good files")
	}
	if _, ok := findFileDiff(files, "secret.txt"); ok {
		t.Errorf("secret.txt leaked into the rendered files though its diff failed")
	}
	if !hasFileErr(ferrs, "secret.txt") {
		t.Errorf("secret.txt's failed per-file diff was swallowed, not surfaced in FileErrs; got %v", ferrs)
	}
}

// TestGitFullDiffFIFOSurfacesAsFileErr pins the surfacing half of finding 21.
// After the timeout reaps the per-file diff hung on a FIFO, the offending path
// must appear in FileErrs (never a silent drop) while the normal file still
// renders. Bounded by a select so a regression cannot hang the suite.
func TestGitFullDiffFIFOSurfacesAsFileErr(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	// gitTimeout is a package-level var (test seam, task 151) so this test can
	// bound the hang far below the 5s production default instead of paying it.
	orig := gitTimeout
	gitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { gitTimeout = orig })

	write("seed.txt", "seed\n")
	git("add", "seed.txt")
	git("commit", "-m", "seed")
	write("aaa.txt", "hello\n") // sorts before the FIFO; renders before the deadline

	fifo := filepath.Join(t.TempDir(), "thepipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := os.Symlink(fifo, filepath.Join(dir, "linktofifo")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	type result struct {
		files []fileDiff
		ferrs []fileErr
		err   error
	}
	done := make(chan result, 1)
	go func() {
		f, fe, e := gitFullDiff(dir)
		done <- result{f, fe, e}
	}()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("gitFullDiff top-level err: %v", r.err)
		}
		if _, ok := findFileDiff(r.files, "aaa.txt"); !ok {
			t.Errorf("normal untracked file aaa.txt did not render alongside the timed-out FIFO")
		}
		if !hasFileErr(r.ferrs, "linktofifo") {
			t.Errorf("the hung FIFO path was not surfaced in FileErrs; got %v", r.ferrs)
		}
	case <-time.After(fifoReturnBudget):
		t.Errorf("gitFullDiff did not return within %v", fifoReturnBudget)
	}
}
