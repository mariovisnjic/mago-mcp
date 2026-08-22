package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// These tests define the lane timeline: a step tracker rendered above the
// diff (plan → design → red → green → drift → review → done), checker chips
// for the current review round, and a revise banner naming which checker
// denied and why — written before the implementation, per the workflow.

// noDiff stubs git so progress tests exercise only the timeline rendering.
func noDiff(s *Server) { s.diff = func(string) ([]fileDiff, []fileErr, error) { return nil, nil, nil } }

// getFragmentETag returns the current /fragment fingerprint.
func getFragmentETag(t *testing.T, s *Server) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/fragment", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/fragment = %d, want 200", rec.Code)
	}
	return rec.Header().Get("ETag")
}

// advance moves the fixture task (id 1) through TDD stages.
func advance(t *testing.T, st *store.Store, stages ...string) {
	t.Helper()
	for _, stage := range stages {
		if _, err := st.AdvanceStage(context.Background(), 1, stage, "evidence: "+stage); err != nil {
			t.Fatalf("advance to %s: %v", stage, err)
		}
	}
}

// driftPass records a passing drift check for task 1 — the gate between
// green and the review state the fixtures render.
func driftPass(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.RecordDrift(context.Background(), 1, "pass", "no drift"); err != nil {
		t.Fatalf("record drift pass: %v", err)
	}
}

// report records one checker's verdict for task 1.
func report(t *testing.T, st *store.Store, checker, verdict, text string) {
	t.Helper()
	if _, _, err := st.RecordReview(context.Background(), 1, checker, verdict, text); err != nil {
		t.Fatalf("record %s: %v", checker, err)
	}
}

// premortem records the pre-mortem task 142's gate requires before a green→red
// loop-back that follows a revise close. The fixtures that close revise and then
// advance need it as a PRECONDITION of the move — none of their assertions is
// about the pre-mortem — so it lives here rather than inline in each.
func premortem(t *testing.T, st *store.Store, verdict string) {
	t.Helper()
	if _, err := st.RecordPremortem(context.Background(), 1, verdict,
		"1 apply the fix the round asked for; 2 re-run the roster at the new head",
		"attacked the proposed fix; nothing in this fixture's shape breaks under it"); err != nil {
		t.Fatalf("record premortem: %v", err)
	}
}

func TestTimelineAtRed(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red")
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="step done">plan</span>`,
		`<span class="step done">design</span>`,
		`<span class="step current">red</span>`,
		`<span class="step ">green</span>`,
		`<span class="step ">review</span>`,
		`<span class="step ">done</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("timeline at red missing %q", want)
		}
	}
}

func TestCheckerChipsOnGreen(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	report(t, st, "security", "pass", "no findings")
	report(t, st, "validity", "fail", "tx leak in review.go")
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="step current">review</span>`,
		`<span class="checker pass">security</span>`,
		`<span class="checker fail">validity</span>`,
		`<span class="checker pending">coverage</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("review chips missing %q", want)
		}
	}
}

func TestReviseBannerNamesDenierAndWhy(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	report(t, st, "security", "fail", "concrete injection hole in lane.go")
	report(t, st, "validity", "pass", "no findings")
	report(t, st, "coverage", "pass", "all cases covered")
	report(t, st, "refuter", "pass", "tried and could not")
	consolidateStore(t, st, "revise")
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix the injection before re-review", store.RoundMeta{}); err != nil {
		t.Fatalf("close revise: %v", err)
	}
	premortem(t, st, "pass") // task 142's gate: the loop-back needs one first
	advance(t, st, "red")    // the loop-back the banner must explain

	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="step current">red</span>`,          // back on a previous step…
		"round 1: revise",                                 // …because round 1 said revise
		"fix the injection before re-review",              // the closer's notes
		"security",                                        // who denied
		"concrete injection hole in lane.go",              // and why
	} {
		if !strings.Contains(body, want) {
			t.Errorf("revise banner missing %q", want)
		}
	}
	// The passing checkers' reports are not what explains the loop-back.
	if strings.Contains(body, "all cases covered") {
		t.Error("revise banner should show only the denying checkers' reports")
	}
}

func TestStaleChipAfterCodeMoved(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	report(t, st, "security", "pass", "reviewed v1")
	advance(t, st, "red", "green") // code moved; the report is stale now
	driftPass(t, st)

	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if !strings.Contains(body, `<span class="checker stale">security</span>`) {
		t.Error("a report from before the code moved should render as stale")
	}
	if !strings.Contains(body, `<span class="checker pending">validity</span>`) {
		t.Error("unreported checkers stay pending")
	}
}

func TestShippedShowsDone(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "no findings")
	}
	consolidateStore(t, st, "ship")
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", store.RoundMeta{}); err != nil {
		t.Fatalf("close ship: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="step done">review</span>`,
		`<span class="step current">done</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("shipped lane missing %q", want)
		}
	}
}

// TestFragmentETagChangesOnReview: review events are rendered state, so they
// must bust the no-flicker fingerprint like any diff change.
func TestFragmentETagChangesOnReview(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	s := New(st)
	noDiff(s)

	etag := getFragmentETag(t, s)
	report(t, st, "security", "pass", "no findings")
	if getFragmentETag(t, s) == etag {
		t.Error("fingerprint unchanged after a review report landed")
	}
}

// TestPendingStepsRenderEmptyClassNotTodo — task 165 item 6: a pending step
// gets Class = "todo" (progress.go), but no CSS rule targets `.step.todo`
// (only `.step.done` and `.step.current` exist in templates/page.html) — the
// base `.step` rule alone already gives it its look, so the "todo" class name
// is dead weight on the wire. The fix emits "" instead, which the template
// (`<span class="step {{$s.Class}}">`, templates/lanes.html:7) renders as
// `class="step "` — a bare, no-op class list.
//
// This currently FAILS: the pending steps below render `class="step todo"`
// today. TestTimelineAtRed (this file) and TestTimelineAdvancesThenDrifts
// (drift_test.go) pin that same literal string for other pending steps and
// must be updated alongside progress.go at GREEN — they are not touched here
// because changing them now would make this red assertion's failure the only
// signal, rather than pre-emptively silencing the very pins this task means
// to retire.
func TestPendingStepsRenderEmptyClassNotTodo(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red") // green, review, done are all still pending
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="step ">green</span>`,
		`<span class="step ">review</span>`,
		`<span class="step ">done</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("pending step missing %q — want an empty (no-op) class, not \"todo\"", want)
		}
	}
	if strings.Contains(body, `class="step todo"`) {
		t.Error(`a pending step still renders class="step todo" — no CSS rule targets it, emit "" instead`)
	}
}
