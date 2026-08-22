package tools

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// safeRef matches a git ref we're willing to interpolate into a shell command.
// base_ref is caller-supplied, so anything outside this set is rejected before
// it can reach the git command line. The first char must be alphanumeric: a
// leading '-' would read as a git flag at the command's ref position (e.g.
// `--force`), silently force-resetting a branch even though it is shQuote'd
// (that is argv-level, not shell-level). Mirrors store.safeBranch.
var safeRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// composeBranch builds the branch name for a task from its obvious name,
// e.g. "mago/1-obvious-names". Both parts are controlled — a number and a
// store.DeriveName slug — so the result is ref-safe.
func composeBranch(id int64, name string) string {
	return fmt.Sprintf("mago/%d-%s", id, name)
}

// worktreePath is where the task's worktree lives: a sibling of the repo, so
// it never sits inside the main checkout, led by the task's obvious name.
// e.g. repo /a/b/proj -> /a/b/proj.worktrees/1-obvious-names
func worktreePath(repoPath string, id int64, name string) string {
	repoPath = filepath.Clean(repoPath)
	return filepath.Join(filepath.Dir(repoPath), filepath.Base(repoPath)+".worktrees", fmt.Sprintf("%d-%s", id, name))
}

// shQuote wraps s in single quotes for safe use in a POSIX shell, escaping any
// embedded single quotes. This is the seam that keeps a path with spaces or
// shell metacharacters from breaking (or injecting into) a composed command.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// worktreeAddCommand is the git command the human runs to create the worktree.
// The server stays git-blind — it composes this string but never executes it.
func worktreeAddCommand(repoPath, branch, worktree, base string) string {
	return "git -C " + shQuote(repoPath) + " worktree add -b " + branch + " " + shQuote(worktree) + " " + shQuote(base)
}

// watchCommand is a paste-able, dependency-free live view of a worktree's diff:
// a simple loop that reprints the diff-stat + status every 2 seconds.
func watchCommand(worktree string) string {
	q := shQuote(worktree)
	return "while :; do clear; git -C " + q + " --no-pager diff --stat; echo; git -C " + q + " --no-pager status -s; sleep 2; done"
}

// cleanRepoArg validates an OPTIONAL target-repo path for task_create/task_update.
// A blank value means "no repo / leave unchanged" and returns ("", true, false). A
// non-blank value is canonicalised with filepath.Clean — so the stored key
// matches the one task_start writes, which finding_list scopes on by exact
// string equality ("/repo" and "/repo/." must not be two repos) — and must be
// ABSOLUTE; a relative path returns ("", false, false) for the caller to refuse.
//
// Unlike task_start it does NOT stat the path for existence: this records an
// INTENDED target (a pending task's future lane repo) that need not exist on disk
// yet — the directory check happens at task_start when the worktree is actually
// cut there. Mirrors the trim→Clean-when-non-empty→absolute shape of
// task_start's repo_path validation, minus that stat.
//
// The third return, `over`, is task 158 / finding 66's fix: repo was the one
// free-text field with no 64KB length screen (subject/brief/name all have one
// via tooLong; task_start's own repo_path is separately bounded by the os.Stat
// it runs, which fails fast on an over-length path — cleanRepoArg's callers
// skip that stat, so nothing else bounded it here). "too long" and "not
// absolute" are different failures and must not share one message — a 70KB
// absolute path is not "not a path", and a bad relative path is not "too
// long" — so a plain two-value bool cannot carry which one fired; `over`
// says so explicitly rather than leaving the two callers to guess or
// duplicate the length check themselves (and risk one of them forgetting it,
// reopening the exact asymmetry this fix exists to close).
func cleanRepoArg(raw string) (repo string, ok bool, over bool) {
	repo = strings.TrimSpace(raw)
	if repo == "" {
		return "", true, false
	}
	if tooLong(repo) {
		return "", false, true
	}
	repo = filepath.Clean(repo)
	if !filepath.IsAbs(repo) {
		return "", false, false
	}
	return repo, true, false
}

// laneURL is the clickable dashboard deep link for a task's lane — the page
// anchors each lane as #lane-<id>. Empty when the dashboard is unavailable,
// so callers can omit the field instead of returning a dead link.
func laneURL(base string, id int64) string {
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/#lane-%d", base, id)
}
