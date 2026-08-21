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
		// Task 111: DeriveName now prefers a word boundary over a mid-word cut,
		// so a slug that would be cut inside a word backs up to the last hyphen
		// within the 25-char budget. This UPDATES the old expected value
		// ("statusline-surface-the-da", the mid-word cut) to the intended new
		// behavior — a fix of the derivation, not a weakening of the test.
		{"Statusline surface: the dashboard lane link", "statusline-surface-the"},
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
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	task, err := st.CreateTask(ctx, "some subject", "", "My Fancy Name!", "", "")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if task.DisplayName() != "my-fancy-name" {
		t.Errorf("explicit name should be normalized and stored, got %q", task.DisplayName())
	}
}

func TestDisplayNameDerivedWhenUnset(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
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

// newNameStore opens a fresh temp-file store for the collision tests below,
// registering cleanup — the same open dance the other store tests use inline.
func newNameStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st, context.Background()
}

// TestDeriveNameWordBoundary pins the word-boundary rule (criterion 5): on a
// len>25 slug, prefer the last hyphen within the 25-char budget over a mid-word
// cut where one exists, hard-cutting only when the budget lands mid a single
// unbroken word; a budget landing exactly on a hyphen keeps the clean 25-char
// prefix without over-trimming; and no derived name ever exceeds 25 chars or
// ends in a hyphen.
func TestDeriveNameWordBoundary(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{
			// slug "statusline-surface-the-dashboard-lane-link"; the byte at
			// index 25 ('s' of "dashboard") is mid-word, so back up to the last
			// hyphen in budget → drop the partial "da".
			name: "mid-word cut backs up (dashboard subject)",
			in:   "Statusline surface: the dashboard lane link",
			want: "statusline-surface-the",
		},
		{
			// slug "piece-complete-before-write-path-is-done"; index 25 ('t' of
			// "write") is mid-word → back up to the last hyphen, dropping "wri".
			// This is the task-79 failure mode (its name was the mid-word cut
			// "piece-complete-before-wri").
			name: "mid-word cut backs up (task-79 shape)",
			in:   "Piece complete-before-write path is done",
			want: "piece-complete-before",
		},
		{
			// A single 30-char unbroken alnum run: no hyphen within budget, so
			// the boundary rule has nothing to back up to — hard cut at 25.
			name: "no hyphen within budget falls back to hard cut",
			in:   "abcdefghijklmnopqrstuvwxyz0123",
			want: "abcdefghijklmnopqrstuvwxy",
		},
		{
			// slug "fix-complete-before-write-a-piece-is-marked-done"; the byte
			// at index 25 is the '-' after "write", so the 25-char prefix is
			// already a clean word boundary — keep it, no over-trim.
			name: "budget landing on a hyphen keeps the clean prefix",
			in:   "Fix complete-before-write: a piece is marked done",
			want: "fix-complete-before-write",
		},
	}
	for _, c := range cases {
		got := DeriveName(c.in)
		if got != c.want {
			t.Errorf("%s: DeriveName(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
		if len(got) > 25 {
			t.Errorf("%s: derived name over 25 chars (%d): %q", c.name, len(got), got)
		}
		if len(got) > 0 && got[len(got)-1] == '-' {
			t.Errorf("%s: derived name must not end in a hyphen: %q", c.name, got)
		}
	}
}

// TestCreateTaskDisambiguatesCollidingNames pins the collision pass (criterion
// 1): two tasks whose effective names would collide must not silently share a
// name — the second gets a numeric suffix, kept within the 25-char budget, and
// the suffix is STORED (not re-derived at read, which would collide again).
func TestCreateTaskDisambiguatesCollidingNames(t *testing.T) {
	t.Run("auto-named subjects colliding in first 25 chars", func(t *testing.T) {
		st, ctx := newNameStore(t)
		// Both subjects derive to the same 22-char slug "statusline-surface-the"
		// under the word-boundary rule; auto-naming (name="") stores name=''
		// for both, so without a collision pass both DisplayName the same.
		a, err := st.CreateTask(ctx, "Statusline surface: the dashboard lane link", "", "", "", "")
		if err != nil {
			t.Fatalf("create A: %v", err)
		}
		b, err := st.CreateTask(ctx, "Statusline surface: the docks overflow now", "", "", "", "")
		if err != nil {
			t.Fatalf("create B: %v", err)
		}
		if a.DisplayName() == b.DisplayName() {
			t.Fatalf("colliding auto-named tasks must not share a name: both %q", a.DisplayName())
		}
		if a.DisplayName() != "statusline-surface-the" {
			t.Errorf("A name = %q, want %q", a.DisplayName(), "statusline-surface-the")
		}
		if b.DisplayName() != "statusline-surface-the-2" {
			t.Errorf("B name = %q, want suffixed %q", b.DisplayName(), "statusline-surface-the-2")
		}
		if len(a.DisplayName()) > 25 || len(b.DisplayName()) > 25 {
			t.Errorf("both names must stay within 25 chars: A=%q B=%q", a.DisplayName(), b.DisplayName())
		}
		// STORED, not re-derived: a re-fetch returns the same suffixed name.
		got, err := st.GetTask(ctx, b.ID)
		if err != nil {
			t.Fatalf("re-get B: %v", err)
		}
		if got.Name != "statusline-surface-the-2" {
			t.Errorf("B stored name = %q, want %q (the suffix must persist in the name column)", got.Name, "statusline-surface-the-2")
		}
	})

	t.Run("explicit names colliding", func(t *testing.T) {
		st, ctx := newNameStore(t)
		a, err := st.CreateTask(ctx, "first subject", "", "shared-name", "", "")
		if err != nil {
			t.Fatalf("create A: %v", err)
		}
		b, err := st.CreateTask(ctx, "second subject", "", "shared-name", "", "")
		if err != nil {
			t.Fatalf("create B: %v", err)
		}
		if a.DisplayName() != "shared-name" {
			t.Errorf("A name = %q, want %q", a.DisplayName(), "shared-name")
		}
		if b.DisplayName() != "shared-name-2" {
			t.Errorf("B name = %q, want suffixed %q", b.DisplayName(), "shared-name-2")
		}
	})

	t.Run("suffix respects the 25-char budget", func(t *testing.T) {
		st, ctx := newNameStore(t)
		// Both subjects derive to the FULL 25-char slug — the suffix must trim
		// the base so the final name still fits the budget.
		const base = "step-12-consolidator-seat"
		if DeriveName("Step 12: consolidator seat") != base ||
			DeriveName("Step 12: consolidator seat now") != base {
			t.Fatalf("test premise broken: both subjects must derive to %q", base)
		}
		a, err := st.CreateTask(ctx, "Step 12: consolidator seat", "", "", "", "")
		if err != nil {
			t.Fatalf("create A: %v", err)
		}
		b, err := st.CreateTask(ctx, "Step 12: consolidator seat now", "", "", "", "")
		if err != nil {
			t.Fatalf("create B: %v", err)
		}
		if a.DisplayName() != base {
			t.Errorf("A name = %q, want %q", a.DisplayName(), base)
		}
		if a.DisplayName() == b.DisplayName() {
			t.Fatalf("colliding full-length tasks must not share a name: both %q", a.DisplayName())
		}
		if len(b.DisplayName()) > 25 {
			t.Errorf("suffixed name must stay within 25 chars, got %d: %q", len(b.DisplayName()), b.DisplayName())
		}
	})
}

// TestCollisionLeavesExistingRowsUntouched pins criterion 6: the collision pass
// READS existing rows to build the taken-set but never rewrites them. A legacy
// row with an empty name column keeps it (deriving at read); only the
// newly-created colliding task carries the suffix.
func TestCollisionLeavesExistingRowsUntouched(t *testing.T) {
	st, ctx := newNameStore(t)
	// A pre-0010 legacy row (name=''), inserted past the app layer, whose
	// subject derives to "shared-subject" — the slug the new task collides on.
	res, err := st.db.ExecContext(ctx,
		`INSERT INTO tasks (subject, brief) VALUES ('Shared subject', '')`)
	if err != nil {
		t.Fatalf("insert legacy-shaped row: %v", err)
	}
	legacyID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("legacy insert id: %v", err)
	}

	fresh, err := st.CreateTask(ctx, "Shared subject", "", "", "", "")
	if err != nil {
		t.Fatalf("create colliding task: %v", err)
	}
	// The new task collides with the legacy row's derived name and takes the suffix.
	if fresh.Name != "shared-subject-2" {
		t.Errorf("new task stored name = %q, want suffixed %q", fresh.Name, "shared-subject-2")
	}
	// The legacy row's name column stays '' — no backfill, no rewrite.
	var legacyName string
	if err := st.db.QueryRowContext(ctx,
		`SELECT name FROM tasks WHERE id = ?`, legacyID).Scan(&legacyName); err != nil {
		t.Fatalf("read legacy name: %v", err)
	}
	if legacyName != "" {
		t.Errorf("legacy row name must stay '' (no backfill), got %q", legacyName)
	}
	// And it keeps deriving its original name at read time.
	legacy, err := st.GetTask(ctx, legacyID)
	if err != nil {
		t.Fatalf("get legacy: %v", err)
	}
	if legacy.DisplayName() != "shared-subject" {
		t.Errorf("legacy DisplayName = %q, want derived %q", legacy.DisplayName(), "shared-subject")
	}
}
