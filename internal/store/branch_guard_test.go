package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// White-box for task 22: the branch is validated at the write. The composed
// worktree_add_command interpolates the branch unquoted (it is ref-safe by
// construction today), so StartLane is the seam that must refuse a hostile
// branch before it can be stored and handed out — protecting against any
// future name writer or out-of-band edit.
func TestStartLaneRefusesUnsafeBranch(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "seam", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}

	for _, branch := range []string{
		"mago/1-x; rm -rf ~",
		"mago/1-x$(reboot)",
		"mago/1-x y",
		"",
		// Leading-dash branches are git argument-injection primitives at the
		// unquoted -b seam: `worktree add -b --force …` silently force-resets
		// the base branch. The guard's alphabet must reject them.
		"--force",
		"-b",
		"-D",
	} {
		if _, err := st.StartLane(ctx, 1, branch, "/tmp/wt/1-x", ""); !errors.Is(err, ErrUnsafeBranch) {
			t.Errorf("StartLane(%q) err = %v, want ErrUnsafeBranch", branch, err)
		}
	}

	// The legal shape still lands.
	if _, err := st.StartLane(ctx, 1, "mago/1-seam", "/tmp/wt/1-seam", ""); err != nil {
		t.Errorf("legal branch refused: %v", err)
	}
}
