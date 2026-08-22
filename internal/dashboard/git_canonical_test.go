package dashboard

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// These are the regression tests for task 106's canonical git invocation. They
// call gitFullDiff — signature (worktree string) ([]fileDiff, []fileErr, error)
// — and read the parsed []fileDiff directly. They were written to FAIL against
// the pre-fix code (which returned (string, error) and trusted the ambient
// environment and config) and to PASS once the canonical, hermetic runner lands.
//
// The config/env tests deliberately set a hostile ambient config/env AFTER
// argvTestRepo, overriding the helper's clean values — that hostile input is the
// whole point, since the production wrapper is what must neutralize it.
// argvTestRepo itself is left unweakened.

// fifoReturnBudget bounds the FIFO test's wait so a hang is a clean t.Errorf,
// not a stuck suite. It sits above the design's 5s gitTimeout so a fixed
// gitFullDiff (which reaps the hung child at the deadline) returns comfortably
// inside it. If GREEN retunes gitTimeout, keep this above it.
const fifoReturnBudget = 8 * time.Second

// writeHostileGitConfig writes a git config file OUTSIDE any repo (its own
// TempDir) and returns its path, for pointing GIT_CONFIG_GLOBAL at.
func writeHostileGitConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hostile.gitconfig")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write hostile gitconfig: %v", err)
	}
	return p
}

// writeExecScript writes an executable script OUTSIDE any repo and returns its
// path, for pointing an env hook (e.g. GIT_EXTERNAL_DIFF) at.
func writeExecScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatalf("write exec script: %v", err)
	}
	return p
}

// findFileDiff returns the parsed file whose Path is exactly path.
func findFileDiff(files []fileDiff, path string) (fileDiff, bool) {
	for _, f := range files {
		if f.Path == path {
			return f, true
		}
	}
	return fileDiff{}, false
}

// TestGitFullDiffPreservesAwkwardUntrackedNames pins findings 19/23/27. The
// untracked enumeration runs `git ls-files --others` WITHOUT `-z`, so git
// C-quotes any name carrying a non-ASCII byte, a `"`, or a `\`, and then
// TrimSpace eats a legitimate leading/trailing space. Every mangled name is
// handed to `git diff --no-index`, fails to resolve, and is silently dropped;
// only a plain name (ok.txt) survives today. The fix (ls-files -z + NUL split,
// no TrimSpace, path overridden from the enumeration) must return each name
// byte-correct.
//
// RED today: café/quote/backslash/leading-space/trailing-space all vanish.
func TestGitFullDiffPreservesAwkwardUntrackedNames(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	write("seed.txt", "seed\n")
	git("add", "seed.txt")
	git("commit", "-m", "seed")

	names := []string{
		"café.txt",        // non-ASCII → C-quoted by ls-files
		"zz\"quote.txt",   // embedded quote → C-quoted
		"back\\slash.txt", // embedded backslash → C-quoted
		" leadsp.txt",     // leading space → eaten by TrimSpace
		"trailsp.txt ",    // trailing space → eaten by TrimSpace
		"ok.txt",          // positive control: a plain name survives today
	}
	for _, n := range names {
		write(n, "body\n")
	}

	files, _, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}

	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	for _, n := range names {
		f, ok := findFileDiff(files, n)
		if !ok {
			t.Errorf("untracked %q missing from the diff (byte-correct path required); got %q", n, got)
			continue
		}
		if f.Added != 1 {
			t.Errorf("untracked %q: Added = %d, want 1", n, f.Added)
		}
	}
}

// TestGitFullDiffIgnoresAmbientColorUI pins finding 29. With color.ui=always in
// the operator's gitconfig, git prefixes every diff line with an ANSI escape, so
// `diff --git ` no longer begins the line and parseUnifiedDiff returns zero
// files for EVERY lane. The canonical runner must pin config so the parse does
// not depend on the operator's environment.
//
// RED today: the hostile GIT_CONFIG_GLOBAL leaks into gitFullDiff → 0 files.
func TestGitFullDiffIgnoresAmbientColorUI(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	write("f.txt", "line1\nline2\n")
	git("add", "f.txt")
	git("commit", "-m", "init")

	// Set the hostile config AFTER argvTestRepo so it overrides the helper's
	// clean GIT_CONFIG_GLOBAL (which would otherwise hide the bug). Do NOT weaken
	// argvTestRepo.
	t.Setenv("GIT_CONFIG_GLOBAL", writeHostileGitConfig(t, "[color]\n\tui = always\n"))

	write("f.txt", "line1\nCHANGED\n") // tracked change, diffed by `git diff HEAD`

	files, _, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}
	f, ok := findFileDiff(files, "f.txt")
	if !ok {
		t.Fatalf("f.txt missing: ambient color.ui reddened the parse (%d file(s), paths %q)", len(files), diffPathsOf(files))
	}
	if f.Added != 1 || f.Removed != 1 {
		t.Errorf("f.txt counts = +%d/-%d, want +1/-1", f.Added, f.Removed)
	}
}

// TestGitFullDiffIgnoresAmbientSuppressBlankEmpty pins finding 30. With
// diff.suppressBlankEmpty=true, git emits a bare empty line for a blank context
// line instead of " ", which trips parseUnifiedDiff's `default: inHunk = false`
// branch and drops every change after it. The file below has a blank context
// line BEFORE the change, so the whole edit vanishes.
//
// RED today: the counts collapse to +0/-0.
func TestGitFullDiffIgnoresAmbientSuppressBlankEmpty(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	write("g.txt", "top\n\nbottom\n") // a blank line sits before the eventual change
	git("add", "g.txt")
	git("commit", "-m", "init")

	t.Setenv("GIT_CONFIG_GLOBAL", writeHostileGitConfig(t, "[diff]\n\tsuppressBlankEmpty = true\n"))

	write("g.txt", "top\n\nBOTTOM\n") // change AFTER the blank context line

	files, _, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}
	f, ok := findFileDiff(files, "g.txt")
	if !ok {
		t.Fatalf("g.txt missing from parse (%d file(s), paths %q)", len(files), diffPathsOf(files))
	}
	if f.Added != 1 || f.Removed != 1 {
		t.Errorf("g.txt counts = +%d/-%d, want +1/-1 (suppressBlankEmpty desynced the hunk parser)", f.Added, f.Removed)
	}
}

// TestGitFullDiffHermeticAgainstHostileEnv pins finding 25 / criterion 4. The
// wrappers never set cmd.Env, so a working GIT_EXTERNAL_DIFF hijacks `git diff
// HEAD` (its stdout replaces the unified diff) and the repository-discovery vars
// leak in too. The canonical runner must strip every GIT_* var, not just pin
// config.
//
// RED today: the external-diff hook leaks in → the parse finds no f.txt.
func TestGitFullDiffHermeticAgainstHostileEnv(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	write("f.txt", "one\n")
	git("add", "f.txt")
	git("commit", "-m", "init")
	write("f.txt", "one\ntwo\n") // tracked change

	// A working external-diff hook: git runs it per changed file and its stdout
	// becomes the diff, so no "diff --git" line ever reaches the parser.
	ext := writeExecScript(t, "#!/bin/sh\necho \"EXTERNAL-DIFF-HIJACK $1\"\n")
	t.Setenv("GIT_EXTERNAL_DIFF", ext)
	// The repository-discovery vars are set too (criterion 4's enumeration),
	// pointed at the real repo so only the hook drives the RED — the fix must
	// strip these regardless.
	t.Setenv("GIT_DIR", filepath.Join(dir, ".git"))
	t.Setenv("GIT_WORK_TREE", dir)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(dir, ".git", "index"))
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(dir, ".git", "objects"))

	files, _, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}
	f, ok := findFileDiff(files, "f.txt")
	if !ok {
		t.Fatalf("f.txt missing: a hostile GIT_EXTERNAL_DIFF leaked into the render (%d file(s), paths %q)", len(files), diffPathsOf(files))
	}
	if f.Added != 1 {
		t.Errorf("f.txt Added = %d, want 1", f.Added)
	}
}

// TestGitFullDiffReturnsDespiteHangingFIFO pins the DoS half of finding 21. An
// untracked symlink to a FIFO makes the per-file `git diff --no-index` block
// forever opening it (verified). Today gitFullDiff has no timeout, so it never
// returns and every 2s dashboard poll stacks another blocked git child. The
// canonical runner must bound each invocation so the render returns.
//
// The wait is bounded by a select so RED is a clean "did not return" failure,
// NOT a hung suite; the goroutine that called gitFullDiff leaks (blocked on the
// FIFO), which mirrors today's real failure mode and does not stall `go test`.
//
// RED today: gitFullDiff never sends → the select fires fifoReturnBudget later.
func TestGitFullDiffReturnsDespiteHangingFIFO(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	// gitTimeout is a package-level var (test seam, task 151) so this test can
	// bound the hang far below the 5s production default instead of paying it.
	orig := gitTimeout
	gitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { gitTimeout = orig })

	write("seed.txt", "seed\n")
	git("add", "seed.txt")
	git("commit", "-m", "seed")

	// A normal untracked file that sorts BEFORE the FIFO (ls-files is ordered),
	// so a fixed gitFullDiff renders it before the FIFO consumes the deadline.
	write("aaa.txt", "hello\n")

	// A real FIFO outside the repo, reached by an untracked symlink inside it.
	fifo := filepath.Join(t.TempDir(), "thepipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := os.Symlink(fifo, filepath.Join(dir, "linktofifo")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	type result struct {
		files []fileDiff
		err   error
	}
	done := make(chan result, 1)
	go func() {
		files, _, err := gitFullDiff(dir)
		done <- result{files, err}
	}()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("gitFullDiff returned err: %v", r.err)
		}
		if _, ok := findFileDiff(r.files, "aaa.txt"); !ok {
			t.Errorf("normal untracked file aaa.txt did not render alongside the hung FIFO")
		}
	case <-time.After(fifoReturnBudget):
		t.Errorf("gitFullDiff did not return within %v; a hung untracked FIFO blocks the whole render (finding 21)", fifoReturnBudget)
	}
}
