package dashboard

import (
	"context"
	"strings"
	"testing"
)

// These tests define the 'agent running' chip: while a build subagent runs,
// its dispatch renders as a chip on the lane, independent of the TDD stage
// (it closes the one-step lag between the step tracker and the live diff).
// The active-dispatch set also feeds the fingerprint, so a chip appearing or
// clearing busts the ETag on the 2s poll. Written before the implementation,
// per the workflow.

// TestAgentRunningChipRenders: an open dispatch shows as a running chip. The
// lane sits at plan (no advance) — proving the chip is not green-gated like
// the review chips are.
func TestAgentRunningChipRenders(t *testing.T) {
	st := newStoreWithLane(t)
	if _, err := st.OpenDispatch(context.Background(), 1, "investigate", ""); err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if !strings.Contains(body, `<span class="running">▶ investigate</span>`) {
		t.Errorf("body missing the agent-running chip for 'investigate'\n%s", body)
	}
}

// TestAgentRunningChipAbsentWhenIdle: with no open dispatch, no running chip.
func TestAgentRunningChipAbsentWhenIdle(t *testing.T) {
	st := newStoreWithLane(t)
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if strings.Contains(body, `class="running"`) {
		t.Errorf("idle lane should not render a running chip\n%s", body)
	}
}

// TestFragmentETagChangesOnDispatch: the active-dispatch set is rendered
// state, so opening and closing a dispatch must each bust the fingerprint —
// like a review report does.
func TestFragmentETagChangesOnDispatch(t *testing.T) {
	st := newStoreWithLane(t)
	s := New(st)
	noDiff(s)

	e1 := getFragmentETag(t, s)
	id, err := st.OpenDispatch(context.Background(), 1, "investigate", "")
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	e2 := getFragmentETag(t, s)
	if e2 == e1 {
		t.Error("fingerprint unchanged after a dispatch opened")
	}
	if err := st.CloseDispatch(context.Background(), id, nil, nil); err != nil {
		t.Fatalf("close dispatch: %v", err)
	}
	e3 := getFragmentETag(t, s)
	if e3 == e2 {
		t.Error("fingerprint unchanged after a dispatch closed")
	}
}
