package tools

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// safeRef matches a git ref we're willing to interpolate into a shell command.
// base_ref is caller-supplied, so anything outside this set is rejected before
// it can reach the git command line.
var safeRef = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// slugify turns arbitrary text into a lowercase, hyphen-separated token safe for
// a git branch name (letters/digits only, runs of anything else become one '-').
func slugify(s string) string {
	var b strings.Builder
	prevHyphen := false
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevHyphen = false
		case !prevHyphen:
			b.WriteByte('-')
			prevHyphen = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" {
		slug = "task"
	}
	return slug
}

// composeBranch builds the branch name for a task, e.g. "mago/1-fix-the-thing".
// Both parts are controlled (a number and a slug), so the result is ref-safe.
func composeBranch(id int64, subject string) string {
	return fmt.Sprintf("mago/%d-%s", id, slugify(subject))
}

// worktreePath is where the task's worktree lives: a sibling of the repo, so it
// never sits inside the main checkout. e.g. repo /a/b/proj -> /a/b/proj.worktrees/task-1
func worktreePath(repoPath string, id int64) string {
	repoPath = filepath.Clean(repoPath)
	return filepath.Join(filepath.Dir(repoPath), filepath.Base(repoPath)+".worktrees", fmt.Sprintf("task-%d", id))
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

// laneURL is the clickable dashboard deep link for a task's lane — the page
// anchors each lane as #lane-<id>. Empty when the dashboard is unavailable,
// so callers can omit the field instead of returning a dead link.
func laneURL(base string, id int64) string {
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/#lane-%d", base, id)
}
