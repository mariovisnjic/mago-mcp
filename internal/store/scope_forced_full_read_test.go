package store

import (
	"context"
	"testing"
)

// Task 165, item 4: review_scopes.forced_full (migration 0030) is written at
// RecordScope time — ScopeOptions.ForceFullRoster true stores forced_full=1
// (scope.go:772-780) — but neither read surface carries it back: ScopeLog and
// ScopeLogManifest select every other 0030 column (optional_roster included)
// except this one, and neither ReviewScope nor ReviewScopeManifest has a field
// for it. RecordScope's own reply is silent on it too (ReviewScope has no such
// field), so today the only proof a "force_full_roster" declaration ever
// happened is the raw column — unreachable through any Go API.
//
// This file pins the NEW contract — ReviewScope.ForcedFull and
// ReviewScopeManifest.ForcedFull — which does not exist against today's code,
// so it fails to COMPILE until GREEN adds the field to both structs and
// threads it through scanScopeLogRow/ScopeLog and
// scanScopeLogManifestRow/ScopeLogManifest (the scope_optional_test.go /
// scope_delta_test.go precedent: a red file that fails the build, not just an
// assertion, until the symbols exist).
//
// Two independent tasks (each its own store, task id 1) rather than two
// rounds of one task: forced_full is a round-1-reachable flag with no
// round-2 bookkeeping (carry-forward, optional tier) needed to exercise it,
// so a same-task round-2 setup (the optionalRound1 precedent) would only add
// unrelated ceremony to what this test actually pins.

// TestScopeLogReportsForcedFull proves the verbatim reader (ScopeLog) round-trips
// forced_full both ways: true when ForceFullRoster was set, false when it
// wasn't — so a reader can't mistake "not forced" for "the flag isn't wired".
func TestScopeLogReportsForcedFull(t *testing.T) {
	forced := scopedGreenTask(t)
	ctx := context.Background()
	if _, err := forced.RecordScope(ctx, 1, "5\t3\tinternal/store/scope.go", "",
		"", "", ScopeOptions{ForceFullRoster: true}); err != nil {
		t.Fatalf("record forced scope: %v", err)
	}

	unforced := scopedGreenTask(t)
	if _, err := unforced.RecordScope(ctx, 1, "5\t3\tinternal/store/scope.go", "",
		"", "", ScopeOptions{}); err != nil {
		t.Fatalf("record unforced scope: %v", err)
	}

	forcedLog, err := forced.ScopeLog(ctx, 1)
	if err != nil {
		t.Fatalf("ScopeLog (forced): %v", err)
	}
	if len(forcedLog) != 1 {
		t.Fatalf("ScopeLog (forced) returned %d rows, want 1", len(forcedLog))
	}
	if !forcedLog[0].ForcedFull {
		t.Errorf("ScopeLog (forced).ForcedFull = false, want true — RecordScope was called with ForceFullRoster: true")
	}

	unforcedLog, err := unforced.ScopeLog(ctx, 1)
	if err != nil {
		t.Fatalf("ScopeLog (unforced): %v", err)
	}
	if len(unforcedLog) != 1 {
		t.Fatalf("ScopeLog (unforced) returned %d rows, want 1", len(unforcedLog))
	}
	if unforcedLog[0].ForcedFull {
		t.Errorf("ScopeLog (unforced).ForcedFull = true, want false — RecordScope was called with the zero-value ScopeOptions{}")
	}
}

// TestScopeLogManifestReportsForcedFull is ScopeLog's manifest twin: the same
// round-trip, through the projection task_read's manifest detail actually
// serves (manifest.go:206-226).
func TestScopeLogManifestReportsForcedFull(t *testing.T) {
	forced := scopedGreenTask(t)
	ctx := context.Background()
	if _, err := forced.RecordScope(ctx, 1, "5\t3\tinternal/store/scope.go", "",
		"", "", ScopeOptions{ForceFullRoster: true}); err != nil {
		t.Fatalf("record forced scope: %v", err)
	}

	unforced := scopedGreenTask(t)
	if _, err := unforced.RecordScope(ctx, 1, "5\t3\tinternal/store/scope.go", "",
		"", "", ScopeOptions{}); err != nil {
		t.Fatalf("record unforced scope: %v", err)
	}

	forcedManifest, err := forced.ScopeLogManifest(ctx, 1)
	if err != nil {
		t.Fatalf("ScopeLogManifest (forced): %v", err)
	}
	if len(forcedManifest) != 1 {
		t.Fatalf("ScopeLogManifest (forced) returned %d rows, want 1", len(forcedManifest))
	}
	if !forcedManifest[0].ForcedFull {
		t.Errorf("ScopeLogManifest (forced).ForcedFull = false, want true — RecordScope was called with ForceFullRoster: true")
	}

	unforcedManifest, err := unforced.ScopeLogManifest(ctx, 1)
	if err != nil {
		t.Fatalf("ScopeLogManifest (unforced): %v", err)
	}
	if len(unforcedManifest) != 1 {
		t.Fatalf("ScopeLogManifest (unforced) returned %d rows, want 1", len(unforcedManifest))
	}
	if unforcedManifest[0].ForcedFull {
		t.Errorf("ScopeLogManifest (unforced).ForcedFull = true, want false — RecordScope was called with the zero-value ScopeOptions{}")
	}
}
