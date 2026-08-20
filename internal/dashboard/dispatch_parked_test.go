package dashboard

import (
	"context"
	"strings"
	"testing"
)

// These tests pin Half A's dashboard rendering of the parked state (task 105):
// a dispatch opened WITH a handle and then closed is "parked" (resumable) — it
// stops rendering as a running agent but renders as its own distinct chip, and
// the parked set feeds the ETag so parking busts the fingerprint. Written
// before the implementation — they open a dispatch with the NEW handle
// argument, so today they are a COMPILE boundary (OpenDispatch takes a handle
// now). The running-chip half of the state model is already covered green by
// TestAgentRunningChipRenders in dispatch_test.go; because this file uses the
// new OpenDispatch(handle) signature, the whole dashboard test binary won't
// build until GREEN lands, so that existing running-chip assertion cannot run
// alongside these until then.

// TestParkedChipRendersDistinctFromRunning: a closed-with-handle dispatch is
// parked — it must NOT render as running, and must render as its own chip
// carrying the label.
func TestParkedChipRendersDistinctFromRunning(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	id, err := st.OpenDispatch(ctx, 1, "review:security", "claude-code:sess-1:agent-9")
	if err != nil {
		t.Fatalf("open dispatch with handle: %v", err)
	}
	if err := st.CloseDispatch(ctx, id, nil, nil); err != nil {
		t.Fatalf("close (park) dispatch: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)

	// A parked dispatch is no longer running.
	if strings.Contains(body, `<span class="running">▶ review:security</span>`) {
		t.Errorf("a parked dispatch is still rendered as a running agent\n%s", body)
	}
	// It renders as a distinct parked chip carrying its label.
	if !strings.Contains(body, `class="parked"`) || !strings.Contains(body, "review:security") {
		t.Errorf("body missing the parked chip for a resumable agent\n%s", body)
	}
}

// TestRunningDispatchNotParked: a still-open dispatch is running, never parked.
func TestRunningDispatchNotParked(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	if _, err := st.OpenDispatch(ctx, 1, "investigate", "claude-code:sess-1:agent-1"); err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if !strings.Contains(body, `<span class="running">▶ investigate</span>`) {
		t.Errorf("an open dispatch should render as a running chip\n%s", body)
	}
	if strings.Contains(body, `class="parked"`) {
		t.Errorf("an open dispatch must not render as parked\n%s", body)
	}
}

// TestClosedNoHandleRendersNeither: a closed dispatch with NO handle is
// forgotten — neither running nor parked. Every pre-migration row is this case.
func TestClosedNoHandleRendersNeither(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	id, err := st.OpenDispatch(ctx, 1, "forgettable", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	if err := st.CloseDispatch(ctx, id, nil, nil); err != nil {
		t.Fatalf("close dispatch: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if strings.Contains(body, "forgettable") {
		t.Errorf("a closed handle-less dispatch should render no chip\n%s", body)
	}
	if strings.Contains(body, `class="parked"`) {
		t.Errorf("a closed handle-less dispatch must not render as parked\n%s", body)
	}
}

// TestFragmentETagChangesOnPark: parking (closing a handle-bearing dispatch)
// moves it running -> parked, and the parked set feeds the fingerprint, so the
// ETag must change on that transition — the dashboard redraws the chip.
func TestFragmentETagChangesOnPark(t *testing.T) {
	st := newStoreWithLane(t)
	s := New(st)
	noDiff(s)

	id, err := st.OpenDispatch(context.Background(), 1, "review:validity", "claude-code:sess-2:agent-3")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	running := getFragmentETag(t, s)
	if err := st.CloseDispatch(context.Background(), id, nil, nil); err != nil {
		t.Fatalf("close (park) dispatch: %v", err)
	}
	parked := getFragmentETag(t, s)
	if parked == running {
		t.Error("fingerprint unchanged after a dispatch parked (running -> parked)")
	}
}
