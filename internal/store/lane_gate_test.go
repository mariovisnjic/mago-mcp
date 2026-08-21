package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestAdvanceStageNeedsLane: the app-level half of the lane gate — a task
// with no open lane doesn't move through stages, it gets ErrNoLane.
func TestAdvanceStageNeedsLane(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "gate me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "design", "investigated"); !errors.Is(err, ErrNoLane) {
		t.Fatalf("advance without lane: err = %v, want ErrNoLane", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-gate-me", "/tmp/lane", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "design", "investigated"); err != nil {
		t.Fatalf("advance with lane should succeed: %v", err)
	}
}

// White-box on purpose (the pattern of the other gate backstops): the trigger
// is a backstop BEHIND AdvanceStage's check, so prove the database refuses a
// stage move without a lane even when written past the app layer.
func TestStageMoveNeedsLaneBackstop(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "gate me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	_, err = st.db.ExecContext(ctx, `UPDATE tasks SET stage = 'design' WHERE id = 1`)
	if err == nil || !strings.Contains(err.Error(), "lane gate") {
		t.Fatalf("direct stage move without lane: err = %v, want the lane-gate refusal", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-gate-me", "/tmp/lane", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET stage = 'design' WHERE id = 1`); err != nil {
		t.Fatalf("direct stage move with lane should pass the trigger: %v", err)
	}
}
