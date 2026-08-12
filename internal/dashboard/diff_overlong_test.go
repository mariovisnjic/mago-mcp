package dashboard

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// overlongLineBytes is comfortably past parseUnifiedDiff's 8 MiB scanner token
// cap (diff.go:108), so a single diff line of this width aborts the scan.
const overlongLineBytes = 9 * 1024 * 1024

// diffPathsOf lists the parsed file paths in order — the thing that silently
// goes missing when the scan aborts, and what every failure message here prints.
func diffPathsOf(files []fileDiff) []string {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return paths
}

// TestGitFullDiffSurvivesOverlongLine is the end-to-end pin, through real git.
//
// parseUnifiedDiff scans with an 8 MiB token cap and never checks sc.Err()
// (diff.go:107-108, 169-170), so one over-cap line ends the scan and every file
// after it vanishes from the dashboard with no error and no banner. gitFullDiff
// writes the tracked `git diff HEAD` first and appends the untracked per-file
// diffs after (git.go:18-41), so a single minified tracked file can hide the
// whole rest of the page — including untracked work.
//
// The names are chosen so the long-lined file sorts FIRST: aaa-bundle.min.js
// (tracked, one 9 MiB line) < bbb-tracked.txt (tracked) < ccc-untracked.txt
// (untracked, appended last). That ordering is the point — it is what lets the
// truncation swallow the other two.
func TestGitFullDiffSurvivesOverlongLine(t *testing.T) {
	dir, git, write := argvTestRepo(t)

	write("aaa-bundle.min.js", "seed bundle\n")
	write("bbb-tracked.txt", "bbb original\n")
	git("add", "aaa-bundle.min.js", "bbb-tracked.txt")
	git("commit", "-m", "seed")

	// The minified-bundle case: one line, wider than the scanner's cap.
	longLine := strings.Repeat("z", overlongLineBytes)
	write("aaa-bundle.min.js", longLine+"\n")
	write("bbb-tracked.txt", "bbb modified\n")
	write("ccc-untracked.txt", "ccc untracked body\n")

	raw, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}

	files := parseUnifiedDiff(raw)
	got := diffPathsOf(files)
	want := []string{"aaa-bundle.min.js", "bbb-tracked.txt", "ccc-untracked.txt"}
	// The raw diff is ~9 MiB, so failures report its length, never its body.
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseUnifiedDiff dropped files after the overlong line\n got %q (%d files)\nwant %q (%d files)\n(raw diff was %d bytes)",
			got, len(got), want, len(want), len(raw))
	}

	byPath := make(map[string]fileDiff, len(files))
	for _, f := range files {
		byPath[f.Path] = f
	}

	// The overlong file itself must keep its content, not just its header: a
	// "fix" that skips the too-long line instead of reading it would lose the
	// only added line in the bundle.
	bundle := byPath["aaa-bundle.min.js"]
	if bundle.Added != 1 || bundle.Removed != 1 {
		t.Errorf("aaa-bundle.min.js: added/removed = %d/%d, want 1/1", bundle.Added, bundle.Removed)
	}
	var bundleNew string
	for _, r := range bundle.Rows {
		if r.Kind == rowChange || r.Kind == rowAdd {
			bundleNew = r.NewText
		}
	}
	if len(bundleNew) != overlongLineBytes {
		t.Errorf("aaa-bundle.min.js: new-side text is %d bytes, want %d (the whole overlong line)",
			len(bundleNew), overlongLineBytes)
	}

	// The files hidden behind it must be parsed for real, not merely listed.
	if f := byPath["bbb-tracked.txt"]; f.Added != 1 || f.Removed != 1 {
		t.Errorf("bbb-tracked.txt: added/removed = %d/%d, want 1/1", f.Added, f.Removed)
	}
	if f := byPath["ccc-untracked.txt"]; f.Added != 1 || f.Removed != 0 {
		t.Errorf("ccc-untracked.txt: added/removed = %d/%d, want 1/0", f.Added, f.Removed)
	}

	// Paths stay repo-relative, as the sibling argv tests require.
	for _, p := range got {
		if filepath.IsAbs(p) || strings.HasPrefix(p, "./") {
			t.Errorf("diff entry path %q is not repo-relative", p)
		}
	}
}

// TestParseUnifiedDiffOverlongLine is the same defect at the unit seam: no git,
// a hand-built three-file diff whose FIRST file carries one over-cap added line.
// Everything after it must still parse.
func TestParseUnifiedDiffOverlongLine(t *testing.T) {
	var b strings.Builder
	b.WriteString("diff --git a/first.txt b/first.txt\n")
	b.WriteString("index 111..222 100644\n")
	b.WriteString("--- a/first.txt\n")
	b.WriteString("+++ b/first.txt\n")
	b.WriteString("@@ -1 +1 @@\n")
	b.WriteString("-short\n")
	b.WriteString("+" + strings.Repeat("z", overlongLineBytes) + "\n")
	b.WriteString(`diff --git a/second.txt b/second.txt
index 333..444 100644
--- a/second.txt
+++ b/second.txt
@@ -1 +1 @@
-alpha
+bravo
diff --git a/third.txt b/third.txt
index 555..666 100644
--- a/third.txt
+++ b/third.txt
@@ -1,2 +1,2 @@
 keep
-charlie
+delta
`)
	raw := b.String()

	files := parseUnifiedDiff(raw)
	got := diffPathsOf(files)
	want := []string{"first.txt", "second.txt", "third.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseUnifiedDiff dropped files after the overlong line\n got %q (%d files)\nwant %q (%d files)\n(raw diff was %d bytes)",
			got, len(got), want, len(want), len(raw))
	}

	// first.txt's over-cap line must survive whole.
	var firstNew string
	for _, r := range files[0].Rows {
		if r.Kind == rowChange || r.Kind == rowAdd {
			firstNew = r.NewText
		}
	}
	if len(firstNew) != overlongLineBytes {
		t.Errorf("first.txt: new-side text is %d bytes, want %d (the whole overlong line)",
			len(firstNew), overlongLineBytes)
	}

	// And the files behind it must be parsed, not just named.
	if files[1].Added != 1 || files[1].Removed != 1 {
		t.Errorf("second.txt: added/removed = %d/%d, want 1/1", files[1].Added, files[1].Removed)
	}
	if files[2].Added != 1 || files[2].Removed != 1 {
		t.Errorf("third.txt: added/removed = %d/%d, want 1/1", files[2].Added, files[2].Removed)
	}
}

// TestParseUnifiedDiffLineSplittingParity is a characterization guard, not a red
// test: it PASSES on today's bufio.Scanner code by design. Lifting the token cap
// means replacing the scanner with a different line splitter, so this pins the
// three edges where the splitting behaviour could silently change underneath the
// parser — a missing final newline, empty input, and CRLF line endings (which
// bufio.ScanLines strips the trailing CR from).
func TestParseUnifiedDiffLineSplittingParity(t *testing.T) {
	const body = `diff --git a/f.txt b/f.txt
index 111..222 100644
--- a/f.txt
+++ b/f.txt
@@ -1,2 +1,2 @@
 alpha
-bravo
+bravo2`

	t.Run("NoTrailingNewline", func(t *testing.T) {
		withNL := parseUnifiedDiff(body + "\n")
		withoutNL := parseUnifiedDiff(body)
		if !reflect.DeepEqual(withoutNL, withNL) {
			t.Fatalf("input without a trailing newline parsed differently\n without newline: %#v\n with newline:    %#v",
				withoutNL, withNL)
		}
		if got := diffPathsOf(withoutNL); !reflect.DeepEqual(got, []string{"f.txt"}) {
			t.Errorf("paths = %q, want [\"f.txt\"]", got)
		}
		if len(withoutNL) == 1 && (withoutNL[0].Added != 1 || withoutNL[0].Removed != 1) {
			t.Errorf("f.txt: added/removed = %d/%d, want 1/1", withoutNL[0].Added, withoutNL[0].Removed)
		}
	})

	t.Run("EmptyInput", func(t *testing.T) {
		files := parseUnifiedDiff("")
		if len(files) != 0 {
			t.Fatalf("empty input parsed to %d files %q, want 0", len(files), diffPathsOf(files))
		}
	})

	t.Run("CRLF", func(t *testing.T) {
		raw := strings.ReplaceAll(body, "\n", "\r\n") + "\r\n"
		files := parseUnifiedDiff(raw)
		if got := diffPathsOf(files); !reflect.DeepEqual(got, []string{"f.txt"}) {
			t.Fatalf("CRLF diff: paths = %q, want [\"f.txt\"]", got)
		}
		for i, r := range files[0].Rows {
			for _, s := range []struct{ name, text string }{
				{"OldText", r.OldText}, {"NewText", r.NewText}, {"HunkTxt", r.HunkTxt},
			} {
				if strings.HasSuffix(s.text, "\r") {
					t.Errorf("CRLF diff: row %d %s = %q, want no trailing CR", i, s.name, s.text)
				}
			}
		}
	})
}
