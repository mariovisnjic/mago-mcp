package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// discoveryVarsNeutralized removes git's four repository-discovery vars —
// GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE, GIT_OBJECT_DIRECTORY — from the test
// process environment for the duration of the test, restoring each to its prior
// value at test end. Every fixture builder that shells `git init/add/commit`
// inherits the ambient environment, so if any of these four is exported — a
// developer or CI shell that already has a git worktree environment, or a
// sibling test that t.Setenv's them (as TestGitFullDiffHermeticAgainstDiscoveryVars
// does) — git operates on THAT repository instead of the fixture and the build
// reddens (`git add` → "pathspec did not match any files"). Neutralizing them
// where the fixture's git actually runs makes the builder hermetic regardless of
// the ambient environment.
//
// Only the four discovery vars are dropped. The author/committer identity vars
// (GIT_AUTHOR_*/GIT_COMMITTER_*) a fixture builder pins for its commits are left
// intact — stripping them would break commits with "Author identity unknown" —
// which is why this is NOT the production canonicalGitEnv (that strips every
// GIT_* var wholesale). An empty string is NOT an unset for these: git 2.55
// rejects GIT_DIR="" with "fatal: The empty string is not a valid path", so each
// var is genuinely removed with os.Unsetenv and its original value restored via
// t.Cleanup.
func discoveryVarsNeutralized(t *testing.T) {
	t.Helper()
	for _, v := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY"} {
		if prev, had := os.LookupEnv(v); had {
			t.Cleanup(func() { os.Setenv(v, prev) })
		} else {
			t.Cleanup(func() { os.Unsetenv(v) })
		}
		os.Unsetenv(v)
	}
}

// argvTestRepo makes a throwaway git repo for the untracked-file diff path and
// returns its directory plus a git runner and a file writer scoped to it.
//
// It is deliberately hermetic. The git commands this helper runs to BUILD the
// fixture (init/add/commit, via the returned runner) shell out with the test
// process's own environment, so it pins GIT_CONFIG_GLOBAL/SYSTEM to os.DevNull
// and the author/committer identity here to keep fixture construction
// deterministic (core.quotePath and diff.external would otherwise change how git
// records the paths under test), and it neutralizes the four repository-discovery
// vars (discoveryVarsNeutralized) so init/add/commit target THIS fixture even
// when the ambient shell exports GIT_DIR/GIT_WORK_TREE/… at an unrelated repo.
// The code under test, gitFullDiff, no longer trusts this environment at all:
// its wrappers strip every GIT_* var AND pin the config files, so both the
// ambient config and the ambient env are neutralized in production — which is
// why a test may set a hostile GIT_CONFIG_GLOBAL or GIT_EXTERNAL_DIFF after this
// helper precisely to prove that neutralization, and why this helper is never
// weakened to hide it. The initial branch is pinned so the branch name and git's
// advice output are deterministic too.
func argvTestRepo(t *testing.T) (dir string, git func(args ...string), write func(name, body string)) {
	t.Helper()
	dir = t.TempDir()

	discoveryVarsNeutralized(t)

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
	if _, _, err := gitFullDiff(dir); err != nil {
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

	files, _, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}

	byPath := make(map[string]fileDiff)
	var paths []string
	for _, f := range files {
		byPath[f.Path] = f
		paths = append(paths, f.Path)
	}

	hasAdded := func(f fileDiff, body string) bool {
		for _, r := range f.Rows {
			if (r.Kind == rowAdd || r.Kind == rowChange) && r.NewText == body {
				return true
			}
		}
		return false
	}

	for _, c := range cases {
		f, ok := byPath[c.name]
		if !ok {
			t.Errorf("untracked %q missing from the diff; got entries %q", c.name, paths)
			continue
		}
		if f.Added != 1 {
			t.Errorf("untracked %q: Added = %d, want 1", c.name, f.Added)
		}
		if !hasAdded(f, c.body) {
			t.Errorf("diff for %q missing the added line %q", c.name, c.body)
		}
	}

	// Paths must stay repo-relative: neither absolute nor ./-prefixed.
	for _, p := range paths {
		if filepath.IsAbs(p) || strings.HasPrefix(p, "./") {
			t.Errorf("diff entry path %q is not repo-relative", p)
		}
	}
}
