package dashboard

import "testing"

func TestParseUnifiedDiffChange(t *testing.T) {
	raw := `diff --git a/f.txt b/f.txt
index 111..222 100644
--- a/f.txt
+++ b/f.txt
@@ -1,3 +1,3 @@
 alpha
-bravo
+bravo2
 charlie
`
	files := parseUnifiedDiff(raw)
	if len(files) != 1 {
		t.Fatalf("got %d files, want 1", len(files))
	}
	f := files[0]
	if f.Path != "f.txt" {
		t.Errorf("path = %q, want f.txt", f.Path)
	}
	if f.Added != 1 || f.Removed != 1 {
		t.Errorf("added/removed = %d/%d, want 1/1", f.Added, f.Removed)
	}

	// Expect: hunk, context(alpha), change(bravo->bravo2), context(charlie).
	var change *diffRow
	var sawAlphaContext bool
	for i := range f.Rows {
		r := f.Rows[i]
		if r.Kind == rowChange {
			change = &f.Rows[i]
		}
		if r.Kind == rowContext && r.OldText == "alpha" && r.OldNum == 1 && r.NewNum == 1 {
			sawAlphaContext = true
		}
	}
	if !sawAlphaContext {
		t.Error("missing context row for 'alpha' at 1/1")
	}
	if change == nil {
		t.Fatal("missing change row")
	}
	if change.OldText != "bravo" || change.NewText != "bravo2" {
		t.Errorf("change = %q -> %q, want bravo -> bravo2", change.OldText, change.NewText)
	}
	if change.OldNum != 2 || change.NewNum != 2 {
		t.Errorf("change line nums = %d/%d, want 2/2", change.OldNum, change.NewNum)
	}
}

func TestParseUnifiedDiffNewFile(t *testing.T) {
	raw := `diff --git a/new.txt b/new.txt
new file mode 100644
--- /dev/null
+++ b/new.txt
@@ -0,0 +1,2 @@
+line1
+line2
`
	files := parseUnifiedDiff(raw)
	if len(files) != 1 {
		t.Fatalf("got %d files, want 1", len(files))
	}
	f := files[0]
	if f.Path != "new.txt" {
		t.Errorf("path = %q, want new.txt (from +++ when --- is /dev/null)", f.Path)
	}
	if f.Added != 2 || f.Removed != 0 {
		t.Errorf("added/removed = %d/%d, want 2/0", f.Added, f.Removed)
	}
	adds := 0
	for _, r := range f.Rows {
		if r.Kind == rowAdd {
			adds++
			if r.OldNum != 0 {
				t.Errorf("add row should have no old line, got OldNum=%d", r.OldNum)
			}
		}
	}
	if adds != 2 {
		t.Errorf("got %d add rows, want 2", adds)
	}
}

func TestParseUnifiedDiffMultipleFiles(t *testing.T) {
	raw := `diff --git a/a.txt b/a.txt
--- a/a.txt
+++ b/a.txt
@@ -1 +1 @@
-x
+y
diff --git a/b.txt b/b.txt
--- a/b.txt
+++ b/b.txt
@@ -1,2 +1,1 @@
 keep
-gone
`
	files := parseUnifiedDiff(raw)
	if len(files) != 2 {
		t.Fatalf("got %d files, want 2", len(files))
	}
	if files[0].Path != "a.txt" || files[1].Path != "b.txt" {
		t.Errorf("paths = %q, %q; want a.txt, b.txt", files[0].Path, files[1].Path)
	}
	// b.txt has a pure deletion → a one-sided delete row.
	var sawDelete bool
	for _, r := range files[1].Rows {
		if r.Kind == rowDelete && r.OldText == "gone" {
			sawDelete = true
		}
	}
	if !sawDelete {
		t.Error("b.txt should have a delete row for 'gone'")
	}
}
