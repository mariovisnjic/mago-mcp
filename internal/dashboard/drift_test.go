package dashboard

import (
	"context"
	"strings"
	"testing"
)

// These tests define the drift step of the lane timeline: it sits between
// green and review, is the current step while green code awaits its drift
// check (or after a drift fail), and hands off to review once the current
// head has a passing check. Checker chips belong to the review step, so they
// don't render while drift is still the current step.

func TestTimelineDriftCurrentAtGreen(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="step done">green</span>`,
		`<span class="step current">drift</span>`,
		`<span class="step todo">review</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("timeline awaiting drift check missing %q", want)
		}
	}
	if strings.Contains(body, `<span class="checker pending">security</span>`) {
		t.Error("checker chips should not render before the drift check passes")
	}
}

func TestTimelineReviewAfterDriftPass(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	if _, err := st.RecordDrift(context.Background(), 1, "pass", "no drift"); err != nil {
		t.Fatalf("record drift pass: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="step done">drift</span>`,
		`<span class="step current">review</span>`,
		`<span class="checker pending">security</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("timeline after drift pass missing %q", want)
		}
	}
}

func TestTimelineDriftFailStaysAtDrift(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	if _, err := st.RecordDrift(context.Background(), 1, "fail", "implements Y, brief asks X"); err != nil {
		t.Fatalf("record drift fail: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if !strings.Contains(body, `<span class="step current">drift</span>`) {
		t.Error("a drift fail should keep the lane at the drift step")
	}
}
