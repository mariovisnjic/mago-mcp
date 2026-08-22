package store

import (
	"context"
	"testing"
)

// This file exercises the two base fixtures task 162's design evidence
// proposes for helpers_test.go: newStore(t) and the parameterized
// newTaskFixture(t, taskFixtureOpts) family that replaces scopedGreenTask,
// classedTask, dispatchTaskStore and mutationHostStore.
//
// Building helpers_test.go itself is explicitly the green stage's job (per
// the dispatch brief for this red stage) — this file only proves the NEW
// symbols behave correctly once they exist; it does not create
// helpers_test.go and does not touch scopedGreenTask/classedTask/
// dispatchTaskStore/mutationHostStore, which stay exactly where they are
// today (scope_test.go, riskclass_test.go, dispatch_handle_test.go,
// mutation_test.go) until the green stage relocates them.
//
// None of newStore, newTaskFixture or taskFixtureOpts exist yet — this file
// does not compile until the green stage adds them.
func TestNewStoreOpensACleanWorkingStore(t *testing.T) {
	st := newStore(t)
	if st == nil {
		t.Fatal("newStore returned nil")
	}
	ctx := context.Background()
	task, err := st.CreateTask(ctx, "newStore round trip", "", "", "", "")
	if err != nil {
		t.Fatalf("CreateTask on a newStore-opened store: %v", err)
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil || got.Subject != "newStore round trip" {
		t.Errorf("GetTask after CreateTask = %+v, %v; want the row just written", got, err)
	}
}

// TestNewTaskFixtureStopAtCreatedMatchesNoLaneNoAdvance mirrors
// dispatchTaskStore/mutationHostStore's current shape (dispatch_handle_test.go:19,
// mutation_test.go:23): CreateTask only, no lane, no stage advance.
func TestNewTaskFixtureStopAtCreatedMatchesNoLaneNoAdvance(t *testing.T) {
	st, ctx := newTaskFixture(t, taskFixtureOpts{Subject: "dispatch host", StopAt: "created"})

	task, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("GetTask(1): %v", err)
	}
	if task.Stage != "plan" {
		t.Errorf("Stage = %q, want %q (StopAt:\"created\" must not advance)", task.Stage, "plan")
	}
	if task.LaneOpen() {
		t.Errorf("LaneOpen() = true, want false — StopAt:\"created\" opens no lane")
	}
	if task.Subject != "dispatch host" {
		t.Errorf("Subject = %q, want %q", task.Subject, "dispatch host")
	}
}

// TestNewTaskFixtureStopAtGreenMatchesScopedGreenTask cross-checks the new
// family's "green" stop point directly against the EXISTING scopedGreenTask
// fixture (scope_test.go:13) it is meant to replace — same stage, same
// passing drift check at the current head — so this is a genuine behavioral
// pin, not just a shape assertion against the new symbol alone.
func TestNewTaskFixtureStopAtGreenMatchesScopedGreenTask(t *testing.T) {
	want := scopedGreenTask(t) // existing fixture, unmodified
	wantTask, err := want.GetTask(context.Background(), 1)
	if err != nil {
		t.Fatalf("GetTask on scopedGreenTask's store: %v", err)
	}
	wantDrift, err := want.DriftPassCurrent(context.Background(), 1)
	if err != nil {
		t.Fatalf("DriftPassCurrent on scopedGreenTask's store: %v", err)
	}

	st, ctx := newTaskFixture(t, taskFixtureOpts{StopAt: "green"})
	got, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("GetTask on newTaskFixture's store: %v", err)
	}
	gotDrift, err := st.DriftPassCurrent(ctx, 1)
	if err != nil {
		t.Fatalf("DriftPassCurrent on newTaskFixture's store: %v", err)
	}

	if got.Stage != wantTask.Stage {
		t.Errorf("Stage = %q, want %q (matching scopedGreenTask)", got.Stage, wantTask.Stage)
	}
	if !got.LaneOpen() || !wantTask.LaneOpen() {
		t.Errorf("LaneOpen() = %v, want true on both (got) and (want)", got.LaneOpen())
	}
	if gotDrift != true || gotDrift != wantDrift {
		t.Errorf("DriftPassCurrent = %v, want true and equal to scopedGreenTask's %v", gotDrift, wantDrift)
	}
}

// TestNewTaskFixtureStopAtLaneMatchesClassedTaskExactly is the specific case
// flagged in the class sweep: StopAt and RiskClass must be independent,
// explicit parameters, so a risk-classed task built with the new family
// stops at EXACTLY classedTask's stopping point (plan, lane open, NOT
// advanced) rather than silently reaching green because a risk class was
// set. Cross-checked directly against the existing classedTask fixture
// (riskclass_test.go:51), unmodified, for the same risk class.
func TestNewTaskFixtureStopAtLaneMatchesClassedTaskExactly(t *testing.T) {
	for _, riskClass := range []string{"", "concurrent", "destructive", "pure"} {
		t.Run("risk_class="+riskClass, func(t *testing.T) {
			wantStore, wantCtx := classedTask(t, riskClass) // existing fixture, unmodified
			want, err := wantStore.GetTask(wantCtx, 1)
			if err != nil {
				t.Fatalf("GetTask on classedTask's store: %v", err)
			}

			st, ctx := newTaskFixture(t, taskFixtureOpts{RiskClass: riskClass, StopAt: "lane"})
			got, err := st.GetTask(ctx, 1)
			if err != nil {
				t.Fatalf("GetTask on newTaskFixture's store: %v", err)
			}

			if got.Stage != "plan" || got.Stage != want.Stage {
				t.Errorf("Stage = %q, want %q (both must stay at plan — classedTask exists specifically "+
					"to test the design-advance gate BEFORE any advance)", got.Stage, "plan")
			}
			if !got.LaneOpen() || !want.LaneOpen() {
				t.Errorf("LaneOpen() = %v, want true — a risk-classed task built with StopAt:\"lane\" "+
					"must still open its lane, exactly like classedTask", got.LaneOpen())
			}
			if got.RiskClass != riskClass {
				t.Errorf("RiskClass = %q, want %q", got.RiskClass, riskClass)
			}

			// The failure this test exists to catch: a StopAt that gets silently
			// inferred from RiskClass (e.g. "any risk class implies advancing to
			// green because that's where review-round tests usually want it")
			// would make this assertion false for every non-empty riskClass above.
			if got.Stage == "green" {
				t.Fatal("newTaskFixture with StopAt:\"lane\" reached green — StopAt must never be " +
					"silently overridden by RiskClass being set")
			}
		})
	}
}
