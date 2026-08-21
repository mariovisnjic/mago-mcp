package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// TestDispatchStore drives the dispatch record directly: OpenDispatch inserts
// an open row (ended_at NULL) and returns its id, ActiveDispatches lists the
// still-open rows in id order (many may run at once), CloseDispatch stamps
// ended_at so a row drops off the active set, and the status guard refuses a
// missing or closed task. Written before the implementation, per the workflow.
// A dispatch record needs no lane — it tracks a running build subagent, which
// starts before the first stage move, so a bare CreateTask is enough setup.
func TestDispatchStore(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "dispatch me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}

	id, err := st.OpenDispatch(ctx, 1, "investigate", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	if id != 1 {
		t.Errorf("first dispatch id = %d, want 1", id)
	}
	active, err := st.ActiveDispatches(ctx, 1)
	if err != nil {
		t.Fatalf("active dispatches: %v", err)
	}
	if len(active) != 1 {
		t.Fatalf("active dispatches = %v, want 1 entry", active)
	}
	if active[0].Label != "investigate" {
		t.Errorf("dispatch label = %q, want %q", active[0].Label, "investigate")
	}

	// Many open at once: the review seats all run in parallel, so the active
	// set grows with each open.
	for _, label := range []string{"security", "validity", "coverage"} {
		if _, err := st.OpenDispatch(ctx, 1, label, ""); err != nil {
			t.Fatalf("open dispatch %s: %v", label, err)
		}
	}
	active, err = st.ActiveDispatches(ctx, 1)
	if err != nil {
		t.Fatalf("active dispatches after three opens: %v", err)
	}
	if len(active) != 4 {
		t.Fatalf("active dispatches = %v, want 4 entries", active)
	}

	// Closing the first one drops it from the active set; the rest stay.
	if err := st.CloseDispatch(ctx, id, nil, nil); err != nil {
		t.Fatalf("close dispatch: %v", err)
	}
	active, err = st.ActiveDispatches(ctx, 1)
	if err != nil {
		t.Fatalf("active dispatches after close: %v", err)
	}
	if len(active) != 3 {
		t.Fatalf("active dispatches = %v, want 3 after closing one", active)
	}
	for _, d := range active {
		if d.ID == id {
			t.Errorf("active dispatches still contain the closed id %d", id)
		}
	}

	// A dispatch on a missing task is not-found.
	if _, err := st.OpenDispatch(ctx, 999, "x", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("open dispatch on missing task: err = %v, want ErrNotFound", err)
	}

	// A closed task refuses a new dispatch. Abandon (via UpdateTask) rather
	// than complete: completion has its own review-round triggers, and the
	// status guard is what we're testing here.
	closed := "abandoned"
	if _, err := st.UpdateTask(ctx, 1, nil, &closed, nil, nil); err != nil {
		t.Fatalf("close task: %v", err)
	}
	if _, err := st.OpenDispatch(ctx, 1, "too late", ""); !errors.Is(err, ErrTaskClosed) {
		t.Errorf("open dispatch on closed task: err = %v, want ErrTaskClosed", err)
	}

	// Closing a dispatch that does not exist affects zero rows — not-found.
	if err := st.CloseDispatch(ctx, 999999, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("close missing dispatch: err = %v, want ErrNotFound", err)
	}
}

// TestOpenDispatchCeiling: a task's open dispatches are bounded — a runaway
// loop of opens without closes is refused past the ceiling, and closing one
// frees a slot again (the ceiling counts only OPEN rows).
func TestOpenDispatchCeiling(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "x", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}

	var firstID int64
	for i := 0; i < maxOpenDispatches; i++ {
		id, err := st.OpenDispatch(ctx, 1, "seat", "")
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if i == 0 {
			firstID = id
		}
	}
	// The ceiling-plus-one open is refused.
	if _, err := st.OpenDispatch(ctx, 1, "one too many", ""); !errors.Is(err, ErrTooManyDispatches) {
		t.Fatalf("open past the ceiling: err = %v, want ErrTooManyDispatches", err)
	}
	// Closing one frees a slot.
	if err := st.CloseDispatch(ctx, firstID, nil, nil); err != nil {
		t.Fatalf("close one: %v", err)
	}
	if _, err := st.OpenDispatch(ctx, 1, "now there is room", ""); err != nil {
		t.Fatalf("open after freeing a slot: %v", err)
	}
}
