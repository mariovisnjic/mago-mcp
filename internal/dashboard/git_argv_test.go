package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// argvTestRepo makes a throwaway git repo for the untracked-file diff path and
// returns its directory plus a git runner and a file writer scoped to it.
//
// It is deliberately hermetic. gitFullDiff shells out with the test process's
// OWN environment, so the only place to neutralize the developer's ambient git
// config is the test process itself (core.quotePath and diff.external both
// change how git handles the paths under test). The initial branch is pinned so
// the branch name and git's advice output are deterministic too.
func argvTestRepo(t *testing.T) (dir string, git func(args ...string), write func(name, body string)) {
	t.Helper()
	dir = t.TempDir()

	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")

	git = func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write = func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("writing %q: %v", name, err)
		}
	}

	git("init", "-b", "main")
	return dir, git, write
}

// TestGitFullDiffKeepsCommittedFileIntact pins the destructive half of the
// defect: an untracked file whose NAME is a git option lands in a path position
// of gitFullDiff's `git diff --no-index /dev/null <f>` argv with no `--`
// terminator, so git's option parser claims it. `--output=<file>` is opened
// truncating at parse time, before git rejects the argv — which silently
// destroys the committed contents of whatever the name points at.
func TestGitFullDiffKeepsCommittedFileIntact(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	const precious = "PRECIOUS-DATA-DO-NOT-TRUNCATE\n"
	write("victim.txt", precious)
	git("add", "victim.txt")
	git("commit", "-m", "commit the victim")

	write("--output=victim.txt", "attacker body\n")

	// No assertion on the error on purpose: gitFullDiff swallows the failing
	// per-file diff and returns a nil error both with and without the fix, so
	// asserting on it would pin nothing. The damage is on disk, not in the error.
	if _, err := gitFullDiff(dir); err != nil {
		t.Logf("gitFullDiff returned err=%v (not asserted on)", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "victim.txt"))
	if err != nil {
		t.Fatalf("reading victim.txt back: %v", err)
	}
	if string(got) != precious {
		t.Errorf("gitFullDiff destroyed committed data in victim.txt\n got %q (%d bytes)\nwant %q (%d bytes)",
			string(got), len(got), precious, len(precious))
	}
}

// TestGitFullDiffReportsUntrackedFilesNamedLikeOptions pins the reporting half:
// git exits 129 on the option-claimed argv, runGitDiff forgives only exit 1, and
// gitFullDiff's `err == nil` guard drops the file — so a real untracked file
// never reaches the dashboard. Each awkward name must appear as an addition
// under its repo-relative path AND its body must be in the raw diff, so a fix
// that merely filters awkward names out cannot satisfy this.
//
// ok.txt is the positive control: it passes today and must keep passing under
// its plain repo-relative name, which rules out "fixes" that pass an absolute
// path or a ./-prefixed path to git instead of adding the `--` terminator.
func TestGitFullDiffReportsUntrackedFilesNamedLikeOptions(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	write("seed.txt", "seed\n")
	git("add", "seed.txt")
	git("commit", "-m", "seed")

	cases := []struct{ name, body string }{
		{"--output=victim.txt", "body-of-the-output-named-file"},
		{"-dash.txt", "body-of-the-dash-named-file"},
		{"ok.txt", "body-of-the-ordinary-file"}, // positive control
	}
	for _, c := range cases {
		write(c.name, c.body+"\n")
	}

	raw, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}

	byPath := make(map[string]fileDiff)
	var paths []string
	for _, f := range parseUnifiedDiff(raw) {
		byPath[f.Path] = f
		paths = append(paths, f.Path)
	}

	for _, c := range cases {
		f, ok := byPath[c.name]
		if !ok {
			t.Errorf("untracked %q missing from the diff; got entries %q\n---raw---\n%s", c.name, paths, raw)
			continue
		}
		if f.Added != 1 {
			t.Errorf("untracked %q: Added = %d, want 1\n---raw---\n%s", c.name, f.Added, raw)
		}
		if !strings.Contains(raw, "+"+c.body) {
			t.Errorf("raw diff missing the added line %q for %q\n---raw---\n%s", "+"+c.body, c.name, raw)
		}
	}

	// Paths must stay repo-relative: neither absolute nor ./-prefixed.
	for _, p := range paths {
		if filepath.IsAbs(p) || strings.HasPrefix(p, "./") {
			t.Errorf("diff entry path %q is not repo-relative\n---raw---\n%s", p, raw)
		}
	}
}
