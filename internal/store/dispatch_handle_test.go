package store

import (
	"context"
	"path/filepath"
	"testing"
)

// These tests pin Half A of task 105: the dispatches table gains a nullable,
// opaque, harness-agnostic `handle`, and ListDispatches surfaces it so a lead
// that lost its context (compaction, crash, new session) can recover a
// resumable agent from mago alone. Written before the implementation, per the
// workflow — they reference the new OpenDispatch(handle) argument, the Dispatch
// Handle/EndedAt fields, and ListDispatches/DispatchFilter, so today they are a
// COMPILE boundary (those symbols do not exist yet).

// dispatchTaskStore is a fresh store with one un-started task — enough setup
// for a dispatch, which tracks a running subagent and needs no lane.
func dispatchTaskStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.CreateTask(context.Background(), "dispatch handle me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	return st
}

// C1 — recover after context loss: open a dispatch WITH a handle, close it, and
// read it back through ListDispatches. The handle plus enough identity (task,
// label, started_at) come back — exactly what a cold lead gets to know which
// agent it can resume. A closed row keeps its handle, so the read is non-empty
// after the close (that is the parked state).
func TestDispatchHandleRecoverAfterContextLoss(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	id, err := st.OpenDispatch(ctx, 1, "review:security", "claude-code:sess-abc:agent-42")
	if err != nil {
		t.Fatalf("open dispatch with handle: %v", err)
	}
	if err := st.CloseDispatch(ctx, id, nil, nil); err != nil {
		t.Fatalf("close dispatch: %v", err)
	}

	got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: "all"})
	if err != nil {
		t.Fatalf("list dispatches: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListDispatches = %v, want 1 row", got)
	}
	d := got[0]
	if d.ID != id {
		t.Errorf("id = %d, want %d", d.ID, id)
	}
	if d.TaskID != 1 {
		t.Errorf("task_id = %d, want 1", d.TaskID)
	}
	if d.Label != "review:security" {
		t.Errorf("label = %q, want %q", d.Label, "review:security")
	}
	if d.Handle == nil || *d.Handle != "claude-code:sess-abc:agent-42" {
		t.Errorf("handle = %v, want the recorded handle back", d.Handle)
	}
	if d.StartedAt == "" {
		t.Errorf("started_at is empty — the age a cold lead reads is gone")
	}
	// Closed, but the handle survived: the parked state a resume relies on.
	if d.EndedAt == nil || *d.EndedAt == "" {
		t.Errorf("ended_at = %v, want a close stamp on a closed dispatch", d.EndedAt)
	}
}

// C3 — harness-agnostic handle: a NON-Claude-Code handle round-trips
// byte-identical through ListDispatches. mago only measures the byte length; it
// never parses the token, so any harness's format is stored and returned
// unchanged.
func TestDispatchHandleHarnessAgnosticRoundTrip(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	const handle = "tmux:sess-7:pane-2"
	if _, err := st.OpenDispatch(ctx, 1, "investigate", handle); err != nil {
		t.Fatalf("open dispatch with a tmux handle: %v", err)
	}
	got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: "all"})
	if err != nil {
		t.Fatalf("list dispatches: %v", err)
	}
	if len(got) != 1 || got[0].Handle == nil || *got[0].Handle != handle {
		t.Fatalf("handle round-trip = %v, want %q byte-identical", got, handle)
	}
}

// C3 — the handle is nullable: an ABSENT handle (opened with the empty string)
// is accepted and reads back as null, not as an empty-string handle. A lead
// that cannot resume must still be able to open a dispatch.
func TestDispatchHandleAbsentIsNull(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	if _, err := st.OpenDispatch(ctx, 1, "green", ""); err != nil {
		t.Fatalf("open dispatch without a handle: %v", err)
	}
	got, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: "all"})
	if err != nil {
		t.Fatalf("list dispatches: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListDispatches = %v, want 1 row", got)
	}
	if got[0].Handle != nil {
		t.Errorf("handle = %v, want null for an absent handle", got[0].Handle)
	}
}

// C2 (store side) — the state model ListDispatches serves the dashboard:
// running = still open; parked = closed but the handle was kept; forgotten =
// closed with no handle. running and parked are disjoint, so a live running
// agent is never in the parked set nor a parked one in the running set.
func TestListDispatchesStateModel(t *testing.T) {
	st := dispatchTaskStore(t)
	ctx := context.Background()

	// running: open, never closed.
	running, err := st.OpenDispatch(ctx, 1, "running-seat", "h-running")
	if err != nil {
		t.Fatalf("open running: %v", err)
	}
	// parked: closed, but opened WITH a handle — resumable.
	parked, err := st.OpenDispatch(ctx, 1, "parked-seat", "h-parked")
	if err != nil {
		t.Fatalf("open parked: %v", err)
	}
	if err := st.CloseDispatch(ctx, parked, nil, nil); err != nil {
		t.Fatalf("close parked: %v", err)
	}
	// forgotten: closed, no handle.
	forgotten, err := st.OpenDispatch(ctx, 1, "forgotten-seat", "")
	if err != nil {
		t.Fatalf("open forgotten: %v", err)
	}
	if err := st.CloseDispatch(ctx, forgotten, nil, nil); err != nil {
		t.Fatalf("close forgotten: %v", err)
	}

	ids := func(ds []Dispatch) []int64 {
		out := []int64{}
		for _, d := range ds {
			out = append(out, d.ID)
		}
		return out
	}

	gotRunning, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: "running"})
	if err != nil {
		t.Fatalf("list running: %v", err)
	}
	if got := ids(gotRunning); len(got) != 1 || got[0] != running {
		t.Errorf("running set = %v, want just the open dispatch %d", got, running)
	}

	gotParked, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: "parked"})
	if err != nil {
		t.Fatalf("list parked: %v", err)
	}
	if got := ids(gotParked); len(got) != 1 || got[0] != parked {
		t.Errorf("parked set = %v, want just the closed-with-handle dispatch %d", got, parked)
	}

	gotAll, err := st.ListDispatches(ctx, DispatchFilter{TaskID: 1, State: "all"})
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if got := ids(gotAll); len(got) != 3 {
		t.Errorf("all set = %v, want all three dispatches", got)
	}
}
