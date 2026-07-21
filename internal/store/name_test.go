package store

import (
	"context"
	"path/filepath"
	"testing"
)

// These tests define the task name: one derivation (DeriveName) shared by
// every surface, an optionally explicit name stored at create, and a
// derived-at-read fallback so rows from before the name column render named
// without any backfill. Written before the implementation, per the workflow.

func TestDeriveName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Statusline surface: the dashboard lane link", "statusline-surface-the-da"},
		{"Step 12: consolidator seat", "step-12-consolidator-seat"},
		{"  UPPER  case &&& punctuation!!!  ", "upper-case-punctuation"},
		{"", "task"},
		{"---", "task"},
	}
	for _, c := range cases {
		if got := DeriveName(c.in); got != c.want {
			t.Errorf("DeriveName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// The cap: no derived name exceeds 25 chars and none ends in a hyphen.
	long := DeriveName("a very long subject that keeps going and going and going")
	if len(long) > 25 {
		t.Errorf("derived name should be length-capped, got %d chars: %q", len(long), long)
	}
	if long[len(long)-1] == '-' {
		t.Errorf("derived name must not end in a hyphen: %q", long)
	}
}

func TestCreateTaskStoresNormalizedExplicitName(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	task, err := st.CreateTask(ctx, "some subject", "", "My Fancy Name!")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if task.DisplayName() != "my-fancy-name" {
		t.Errorf("explicit name should be normalized and stored, got %q", task.DisplayName())
	}
}

func TestDisplayNameDerivedWhenUnset(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	// A pre-name-column row: insert past the app layer with no name value,
	// the shape every task created before migration 0010 has.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO tasks (subject, brief) VALUES ('Old Row Subject', '')`); err != nil {
		t.Fatalf("insert legacy-shaped row: %v", err)
	}
	task, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.DisplayName() != "old-row-subject" {
		t.Errorf("unset name should fall back to the derived subject slug, got %q", task.DisplayName())
	}
}
