package dashboard

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// gitTimeout bounds a single gitFullDiff invocation. An untracked symlink to a
// FIFO (or any hanging git child) would otherwise block the render forever, and
// each 2s dashboard poll would stack another blocked process. One shared
// deadline per call reaps such a hang; a reaped child surfaces as an error, so
// the timeout is never a silent drop.
//
// It is a var, not a const, purely as a test seam: a test that deliberately
// hangs a git child (a FIFO the child blocks opening) can lower it well below
// the 5s production default instead of paying that default in full, then
// restore it via t.Cleanup. Same precedent as chmodFile (store.go) and
// failNextReadBack (store.go) — an indirection tests can stub instead of
// invoking the real thing. Production code never assigns to it; only _test.go
// files do, always saving the prior value first and restoring it on cleanup so
// the override never leaks into a sibling test.
var gitTimeout = 5 * time.Second

// diffFunc returns the parsed per-file diffs for a worktree, plus one fileErr
// per untracked file whose own diff failed (surfaced, not swallowed). It's a
// field on Server so tests can stub it without invoking real git.
type diffFunc func(worktree string) ([]fileDiff, []fileErr, error)

// fileErr is one untracked file whose per-file diff could not be computed
// (unreadable, a FIFO that timed out, removed mid-loop, …). It renders alongside
// the good files so a partial page is visibly partial rather than looking
// complete. The fields are exported because the template reads them.
type fileErr struct {
	Path string
	Msg  string
}

// gitFullDiff returns the parsed diff of everything changed in the worktree:
// tracked changes (staged + unstaged) vs HEAD, plus each untracked file shown as
// an all-additions diff. Untracked files whose own diff fails are returned as
// fileErrs, never dropped. All git calls are read-only, and all share one
// deadline so the whole render is time-bounded.
func gitFullDiff(worktree string) ([]fileDiff, []fileErr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()

	var files []fileDiff
	var ferrs []fileErr

	tracked, err := runGitDiff(ctx, worktree, "diff", "HEAD")
	if err != nil {
		return nil, nil, err
	}
	files = append(files, parseUnifiedDiff(tracked)...)

	// Untracked files aren't in `git diff`; diff each against /dev/null (which
	// doesn't mutate the index) so new files show as additions too. `-z` makes
	// ls-files emit NUL-separated, UNQUOTED names, so a name carrying a
	// non-ASCII byte, a quote, a backslash, or leading/trailing whitespace
	// arrives byte-correct — no C-unquoting and no TrimSpace (which would eat a
	// legal leading/trailing space). The trailing NUL yields one empty final
	// element, skipped below. The `--` before the paths is load-bearing, not
	// decoration: a filename beginning with `-` sits in a path position but
	// git's parser still reads it as an option, and `--output=X` truncates X
	// while parsing the argv — so an untracked file with that name would destroy
	// X before git ever refused the command. More names reach the argv
	// option-shaped after `-z` (nothing is quote-hidden), so `--` matters more,
	// not less.
	others, err := runGit(ctx, worktree, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, nil, err
	}
	for _, f := range strings.Split(others, "\x00") {
		if f == "" {
			continue
		}
		d, derr := runGitDiff(ctx, worktree, "diff", "--no-index", "--", "/dev/null", f)
		if derr != nil {
			// Surface the failure instead of swallowing it: a page that hides a
			// file whose diff failed looks complete but isn't.
			ferrs = append(ferrs, fileErr{Path: f, Msg: derr.Error()})
			continue
		}
		// ls-files -z already gave the exact, unquoted name, so use it verbatim
		// as the authoritative path rather than parsing it back out of git's
		// (re-quoted) --no-index output.
		for _, fd := range parseUnifiedDiff(d) {
			fd.Path = f
			files = append(files, fd)
		}
	}
	return files, ferrs, nil
}

// canonicalGitEnv is the hermetic environment every dashboard git call runs
// with. It takes the process environment, strips EVERY GIT_-prefixed variable —
// so GIT_EXTERNAL_DIFF, GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE,
// GIT_OBJECT_DIRECTORY, GIT_CONFIG_COUNT/KEY_n/VALUE_n, GIT_PAGER, … cannot
// change what the dashboard parses — then pins the config files to os.DevNull so
// no global/system gitconfig knob (color.ui, diff.suppressBlankEmpty,
// diff.noprefix, core.pager, …) reshapes the machine-readable output. The GIT_*
// vars are FILTERED OUT, not set empty: an empty GIT_EXTERNAL_DIFF makes git try
// to run "" and error, so an empty override is not an unset.
func canonicalGitEnv() []string {
	src := os.Environ()
	env := make([]string, 0, len(src)+2)
	for _, kv := range src {
		if strings.HasPrefix(kv, "GIT_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
}

// runGitCtx is the canonical git runner both wrappers route through: it runs
// `git -C <worktree> --no-pager <args...>` (no shell) under ctx, with the
// hermetic canonicalGitEnv. When forgiveExit1 is set it tolerates a genuine exit
// code 1 (git's diff family uses it for "differences found"); a process killed
// by the ctx deadline is an *exec.ExitError with ExitCode()==-1, which is NOT
// exit 1, so a timeout still surfaces as an error rather than a silent success.
func runGitCtx(ctx context.Context, forgiveExit1 bool, worktree string, args ...string) (string, error) {
	full := append([]string{"-C", worktree, "--no-pager"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = canonicalGitEnv()
	out, err := cmd.CombinedOutput()
	if forgiveExit1 {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return string(out), nil
		}
	}
	return string(out), err
}

// runGit runs a read-only git command through the canonical runner and returns
// its output. A non-zero exit is an error.
func runGit(ctx context.Context, worktree string, args ...string) (string, error) {
	return runGitCtx(ctx, false, worktree, args...)
}

// runGitDiff is like runGit but tolerates exit code 1, which git's diff family
// uses to mean "differences found" (e.g. --no-index) rather than a real error.
func runGitDiff(ctx context.Context, worktree string, args ...string) (string, error) {
	return runGitCtx(ctx, true, worktree, args...)
}
