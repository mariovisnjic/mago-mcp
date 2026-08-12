package dashboard

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestGitFullDiffHermeticAgainstDiscoveryVars pins criterion 4's discovery-var
// half (finding 47): `go test ./internal/dashboard/` must pass with git's four
// repository-discovery vars — GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE,
// GIT_OBJECT_DIRECTORY — exported. That is the real finding-25 hazard: a
// developer or CI whose shell already has a git worktree environment exported
// runs the suite, and every git-shelling test that trusts the ambient env
// operates on the WRONG repository.
//
// This test models that environment in-process: it stands up an UNRELATED
// throwaway repo and points the four vars at it, then builds a fixture via
// argvTestRepo and drives gitFullDiff over it, asserting the fixture's own diff.
//
// RED today: argvTestRepo builds its fixture with `git init/add/commit` that
// inherit the four exported vars, so those commands operate on the alien repo
// instead of the fixture — `git add` fails with
//
//	fatal: pathspec 'tracked.txt' did not match any files
//
// and argvTestRepo's runner t.Fatalf's before gitFullDiff is ever reached.
//
// GREEN makes it pass by neutralizing the four discovery vars in the fixture
// builder (argvTestRepo), so its git calls target the fixture regardless of the
// ambient env — the same "canonical invocation" discipline the production
// wrapper (canonicalGitEnv, which strips every GIT_* var) already applies, which
// is why gitFullDiff itself is already hermetic and the correct diff falls out
// once the fixture builds. A process-start TestMain that unsets the vars is not
// sufficient for THIS test on its own: the vars are re-exported here, after
// TestMain, so the neutralization must live where the fixture's git runs.
//
// The alien repo is built with the production canonicalGitEnv (GIT_*-stripped),
// so this test constructs it deterministically even when the whole suite is run
// with those four vars ALSO exported ambiently — which is exactly criterion 4's
// acceptance run.
func TestGitFullDiffHermeticAgainstDiscoveryVars(t *testing.T) {
	alien := t.TempDir()
	aliens := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", alien}, args...)...)
		cmd.Env = canonicalGitEnv() // hermetic: unaffected by any ambient GIT_*
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("building the alien repo: git %v: %v\n%s", args, err, out)
		}
	}
	aliens("init", "-b", "main")

	// The hostile environment: point every repository-discovery var at the
	// unrelated alien repo. t.Setenv restores them at test end.
	t.Setenv("GIT_DIR", filepath.Join(alien, ".git"))
	t.Setenv("GIT_WORK_TREE", alien)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(alien, ".git", "index"))
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(alien, ".git", "objects"))

	// Build the fixture and mutate it: a tracked file changed (+1/-1) and an
	// untracked file added (+1/-0). Under the exported vars this is where today's
	// suite reddens — argvTestRepo's git add/commit hit the alien repo.
	dir, git, write := argvTestRepo(t)
	write("tracked.txt", "one\n")
	git("add", "tracked.txt")
	git("commit", "-m", "seed tracked")
	write("tracked.txt", "two\n") // tracked modification
	write("cafe.txt", "new\n")    // untracked addition

	files, ferrs, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}
	if len(ferrs) != 0 {
		t.Errorf("unexpected per-file errors: %v", ferrs)
	}

	tracked, ok := findFileDiff(files, "tracked.txt")
	if !ok {
		t.Fatalf("tracked.txt missing from the diff; got paths %q", diffPathsOf(files))
	}
	if tracked.Added != 1 || tracked.Removed != 1 {
		t.Errorf("tracked.txt counts = +%d/-%d, want +1/-1", tracked.Added, tracked.Removed)
	}

	untracked, ok := findFileDiff(files, "cafe.txt")
	if !ok {
		t.Fatalf("cafe.txt missing from the diff; got paths %q", diffPathsOf(files))
	}
	if untracked.Added != 1 || untracked.Removed != 0 {
		t.Errorf("cafe.txt counts = +%d/-%d, want +1/-0", untracked.Added, untracked.Removed)
	}
}
