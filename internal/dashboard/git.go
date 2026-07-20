package dashboard

import (
	"os/exec"
	"strings"
)

// laneDiff is what we show for one worktree: a diff-stat of tracked changes and
// a porcelain status (which also surfaces untracked files).
type laneDiff struct {
	Stat   string // `git diff --stat` — changed tracked files + line counts
	Status string // `git status --porcelain` — every change, incl. untracked
}

// diffFunc computes a laneDiff for a worktree. It's a field on Server so tests
// can stub it without invoking real git.
type diffFunc func(worktree string) (laneDiff, error)

// gitDiff is the real, read-only implementation. It only ever runs `git diff`
// and `git status` — never a mutating verb. Args are hard-coded; the only
// variable is the worktree path, passed via -C (not interpolated into a shell).
func gitDiff(worktree string) (laneDiff, error) {
	stat, err := runGit(worktree, "diff", "--stat")
	if err != nil {
		return laneDiff{}, err
	}
	status, err := runGit(worktree, "status", "--porcelain")
	if err != nil {
		return laneDiff{}, err
	}
	return laneDiff{Stat: strings.TrimRight(stat, "\n"), Status: strings.TrimRight(status, "\n")}, nil
}

// runGit runs `git -C <worktree> <args...>` and returns its combined output.
// There's no shell involved (exec.Command, not sh -c), so the worktree path
// can't inject anything.
func runGit(worktree string, args ...string) (string, error) {
	full := append([]string{"-C", worktree}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	return string(out), err
}
