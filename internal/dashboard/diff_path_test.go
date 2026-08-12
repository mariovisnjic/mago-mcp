package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// These tests drive the REAL parse path — parseUnifiedDiff(gitFullDiff(dir)) on a
// live git repo — rather than unit-testing cleanDiffPath in isolation, so they
// prove the Path a dashboard reader actually sees (task 101, criterion 1).
//
// The defect: cleanDiffPath trims "a/" and then "b/" sequentially, and the
// unprefixed `rename to` payload is run through that stripper too. So a file
// under a top-level `b/` directory (an ordinary Go package or fixtures dir) that
// is DELETED, and any file PURE-RENAMED to under a top-level `a/` or `b/`, render
// under a truncated Path.

// writeMkFor returns a file writer scoped to dir that DOES create parent dirs —
// argvTestRepo's own `write` helper does not MkdirAll, so it cannot place a file
// at `b/doomed.txt`. This is additive: it does not touch the shared helper.
func writeMkFor(t *testing.T, dir string) func(name, body string) {
	t.Helper()
	return func(name, body string) {
		t.Helper()
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %q: %v", name, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("writing %q: %v", name, err)
		}
	}
}

// diffPaths runs the real gitFullDiff and indexes the parsed result by Path,
// surfacing any per-file errors so a failure can quote what git emitted.
func diffPaths(t *testing.T, dir string) (byPath map[string]fileDiff, paths []string, raw string) {
	t.Helper()
	files, ferrs, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff(%s): %v", dir, err)
	}
	byPath = make(map[string]fileDiff)
	for _, f := range files {
		byPath[f.Path] = f
		paths = append(paths, f.Path)
	}
	for _, fe := range ferrs {
		raw += fmt.Sprintf("file error: %s: %s\n", fe.Path, fe.Msg)
	}
	return byPath, paths, raw
}

// assertPath fails (naming the case and printing the Paths actually rendered)
// unless `want` is among the diff's Paths.
func assertPath(t *testing.T, caseName string, byPath map[string]fileDiff, paths []string, raw, want string) {
	t.Helper()
	if _, ok := byPath[want]; !ok {
		t.Errorf("[%s] no diff entry rendered under Path %q\n  rendered Paths: %q\n---raw diff---\n%s",
			caseName, want, paths, raw)
	}
}

// pathCase seeds a committed baseline and performs one working-tree operation,
// then the harness asserts each `wants` Path is rendered. `today` documents the
// (wrong) Path current lane code renders, for the RED cases.
type pathCase struct {
	name  string
	today string // what buggy lane code renders today (documentation only)
	wants []string
	build func(t *testing.T, git func(args ...string), writeMk func(name, body string))
}

func runPathCases(t *testing.T, cases []pathCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, git, _ := argvTestRepo(t)
			// Force pure-rename detection so `git mv` with no content change emits a
			// `rename to` line (and no correcting +++). Written to the repo-local
			// .git/config, which the hermetic GIT_CONFIG_GLOBAL/SYSTEM do not touch.
			git("config", "diff.renames", "true")
			writeMk := writeMkFor(t, dir)

			tc.build(t, git, writeMk)

			byPath, paths, raw := diffPaths(t, dir)
			for _, want := range tc.wants {
				assertPath(t, tc.name, byPath, paths, raw, want)
			}
		})
	}
}

// TestDiffPathRealParse_RedToday holds the three cases that FAIL on current lane
// code and must pass once GREEN lands both fixes (alternative prefix trim +
// stop-stripping-the-rename-payload).
func TestDiffPathRealParse_RedToday(t *testing.T) {
	runPathCases(t, []pathCase{
		{
			// git: `--- a/b/doomed.txt` / `+++ /dev/null`. cleanDiffPath strips a/
			// then b/, leaving "doomed.txt"; the /dev/null side falls back to it.
			name:  "delete_b_doomed",
			today: "doomed.txt",
			wants: []string{"b/doomed.txt"},
			build: func(t *testing.T, git func(args ...string), writeMk func(name, body string)) {
				writeMk("b/doomed.txt", "del b\n")
				git("add", "-A")
				git("commit", "-m", "seed b/doomed.txt")
				git("rm", "-q", "b/doomed.txt")
			},
		},
		{
			// git: unprefixed `rename to b/moved.txt` (similarity index 100%, no +++).
			// cleanDiffPath strips b/, leaving "moved.txt".
			name:  "pure_rename_to_b_moved",
			today: "moved.txt",
			wants: []string{"b/moved.txt"},
			build: func(t *testing.T, git func(args ...string), writeMk func(name, body string)) {
				writeMk("src.txt", "move-b-body\nline2\nline3\n")
				writeMk("b/keep.txt", "keep b\n") // ensure b/ exists as a mv target dir
				git("add", "-A")
				git("commit", "-m", "seed for rename to b/")
				git("mv", "src.txt", "b/moved.txt")
			},
		},
		{
			// git: unprefixed `rename to a/moved.txt`. cleanDiffPath strips a/,
			// leaving "moved.txt" — the a/ mirror of the rename bug (criterion 3).
			name:  "pure_rename_to_a_moved",
			today: "moved.txt",
			wants: []string{"a/moved.txt"},
			build: func(t *testing.T, git func(args ...string), writeMk func(name, body string)) {
				writeMk("src.txt", "move-a-body\nlineA\nlineB\n")
				writeMk("a/keep.txt", "keep a\n") // ensure a/ exists as a mv target dir
				git("add", "-A")
				git("commit", "-m", "seed for rename to a/")
				git("mv", "src.txt", "a/moved.txt")
			},
		},
	})
}

// TestDiffPathRealParse_RegressionGuards holds cases that are GREEN today and
// must stay green after the fix — the "correct-by-luck" a/ cases and ordinary
// paths, so GREEN's alternative-trim + rename change cannot over-reach.
func TestDiffPathRealParse_RegressionGuards(t *testing.T) {
	runPathCases(t, []pathCase{
		{
			// modify a tracked b/ file (+++ b/b/keep.txt → "b/keep.txt") and add an
			// untracked b/ file (git diff --no-index → +++ b/b/new.txt → "b/new.txt").
			name:  "modify_and_add_under_b",
			wants: []string{"b/keep.txt", "b/new.txt"},
			build: func(t *testing.T, git func(args ...string), writeMk func(name, body string)) {
				writeMk("b/keep.txt", "keep b\n")
				git("add", "-A")
				git("commit", "-m", "seed b/keep.txt")
				writeMk("b/keep.txt", "keep b, edited\n") // modify tracked
				writeMk("b/new.txt", "brand new\n")       // untracked add
			},
		},
		{
			// delete under a top-level a/ dir: git emits `--- a/a/doomed.txt`;
			// cleanDiffPath trims a/ → "a/doomed.txt", then the b/ trim misses —
			// correct-by-luck. The alternative-trim change must keep it correct.
			name:  "delete_under_a_correct_by_luck",
			wants: []string{"a/doomed.txt", "a/x.go"},
			build: func(t *testing.T, git func(args ...string), writeMk func(name, body string)) {
				writeMk("a/doomed.txt", "del a\n")
				writeMk("a/x.go", "package a\n")
				git("add", "-A")
				git("commit", "-m", "seed a/ files")
				git("rm", "-q", "a/doomed.txt", "a/x.go")
			},
		},
		{
			// ordinary paths with no top-level a/ or b/ component: a top-level
			// modify, a sub-dir modify, and a pure rename into a sub-dir. The
			// rename change (stop stripping the payload) is a no-op here.
			name:  "ordinary_paths_unaffected",
			wants: []string{"foo.txt", "sub/foo.txt", "sub/dest.txt"},
			build: func(t *testing.T, git func(args ...string), writeMk func(name, body string)) {
				writeMk("foo.txt", "top\n")
				writeMk("sub/foo.txt", "subfoo\n")
				writeMk("src.txt", "move-sub-body\nl2\nl3\n")
				git("add", "-A")
				git("commit", "-m", "seed ordinary files")
				writeMk("foo.txt", "top, edited\n")        // modify top-level
				writeMk("sub/foo.txt", "subfoo, edited\n") // modify sub-dir
				git("mv", "src.txt", "sub/dest.txt")       // pure rename into sub/
			},
		},
	})
}
