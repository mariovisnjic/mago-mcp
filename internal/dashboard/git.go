package dashboard

import (
	"os/exec"
	"strings"
)

// diffFunc returns the raw unified diff for a worktree. It's a field on Server
// so tests can stub it without invoking real git.
type diffFunc func(worktree string) (string, error)

// gitFullDiff returns a unified diff of everything changed in the worktree:
// tracked changes (staged + unstaged) vs HEAD, plus each untracked file shown
// as an all-additions diff. All git calls are read-only.
func gitFullDiff(worktree string) (string, error) {
	var b strings.Builder

	tracked, err := runGitDiff(worktree, "diff", "HEAD")
	if err != nil {
		return "", err
	}
	b.WriteString(tracked)

	// Untracked files aren't in `git diff`; diff each against /dev/null (which
	// doesn't mutate the index) so new files show as additions too. The `--`
	// below is load-bearing, not decoration: a filename beginning with `-` sits
	// in a path position but git's parser still reads it as an option, and
	// `--output=X` truncates X while parsing the argv — so an untracked file
	// with that name would destroy X before git ever refused the command.
	others, err := runGit(worktree, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return "", err
	}
	for _, f := range strings.Split(others, "\n") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		if d, err := runGitDiff(worktree, "diff", "--no-index", "--", "/dev/null", f); err == nil {
			b.WriteString(d)
		}
	}
	return b.String(), nil
}

// runGit runs `git -C <worktree> <args...>` (no shell) and returns its output.
func runGit(worktree string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", worktree}, args...)...).CombinedOutput()
	return string(out), err
}

// runGitDiff is like runGit but tolerates exit code 1, which git's diff family
// uses to mean "differences found" (e.g. --no-index) rather than a real error.
func runGitDiff(worktree string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", worktree}, args...)...).CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return string(out), nil
	}
	return string(out), err
}
