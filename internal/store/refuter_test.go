package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// Task 114: the REFUTER seat — a fourth review-swarm checker spawned with a
// purely adversarial framing ("this code has a bug; find it") alongside
// security / validity / coverage whenever the roster contains a code seat.
// The accepted design (task 114's design evidence):
//
//   - ValidCheckers gains "refuter", appended LAST — order is display and
//     missing-report order everywhere (store.go:75's contract).
//   - Roster rule (b): refuter joins every roster containing security OR
//     validity — small, leaf, full — and a docs-only round stays
//     coverage-only (there is no code to refute).
//   - Carry-forward needs no special-casing: a refuter fail in round N forces
//     refuter into round N+1's roster through the existing carriedSeats path.
//   - The two fresh_reports trigger fallbacks (no scope declared) move from
//     `< 3` to `< 4` so the DB backstop matches the widened Go fail-safe.
//
// These tests are the RED signal for that design. They compile against
// today's API — the string "refuter" is data, not a symbol — and fail on
// today's behavior; TestDeriveScopeDocsOnlyExcludesRefuter is the deliberate
// GREEN pin for the rule's negative half.

// TestValidCheckersGainRefuterLast — RED today. Pins both membership and
// placement: refuter is appended LAST so the lens seats keep their existing
// order in rosters, missing lists, and dashboard chips.
func TestValidCheckersGainRefuterLast(t *testing.T) {
	want := []string{"security", "validity", "coverage", "refuter"}
	if !slices.Equal(ValidCheckers, want) {
		t.Fatalf("ValidCheckers = %v, want %v — the refuter seat appended LAST (task 114 design: "+
			"order is the missing-report and display order everywhere)", ValidCheckers, want)
	}
	if !IsValidChecker("refuter") {
		t.Fatalf("IsValidChecker(refuter) = false, want true")
	}
}

// TestValidFindingSeatsIncludeRefuter — RED today. A refuter finding must
// carry correct provenance through finding_record.
func TestValidFindingSeatsIncludeRefuter(t *testing.T) {
	if !slices.Contains(ValidFindingSeats, "refuter") {
		t.Fatalf("ValidFindingSeats = %v, want it to include refuter — a refuter finding recorded "+
			"with a lens seat's name falsifies its provenance", ValidFindingSeats)
	}
	if !IsValidFindingSeat("refuter") {
		t.Fatalf("IsValidFindingSeat(refuter) = false, want true")
	}
}

// TestDeriveScopeRefuterPerClass — roster rule (b) per size class. The three
// code classes are RED today; the docs-only subtest is the deliberate GREEN
// pin discriminating rule (b) from "refuter on every roster".
func TestDeriveScopeRefuterPerClass(t *testing.T) {
	cases := []struct {
		name       string
		numstat    string
		nameStatus string
		wantClass  string
		wantRoster []string
	}{
		// RED today: roster = [security validity].
		{"small", "3\t1\tinternal/store/store.go", "", "small",
			[]string{"security", "validity", "refuter"}},
		// RED today: roster = [validity coverage]. Leaf IS a code diff — new
		// code carries concrete-bug potential, so the refuter joins.
		{"leaf", "112\t0\tpuzzles/day7.go", "A\tpuzzles/day7.go", "leaf",
			[]string{"validity", "coverage", "refuter"}},
		// RED today: roster = the three lens seats.
		{"full", "120\t40\tinternal/store/store.go\n80\t10\tinternal/tools/lane.go\n30\t5\tinternal/dashboard/dashboard.go",
			"", "full", []string{"security", "validity", "coverage", "refuter"}},
		// GREEN PIN (must pass today AND after green): docs-only has no code
		// to refute — rule (b)'s negative half.
		{"docs-only", "2\t1\tREADME.md", "", "docs-only", []string{"coverage"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			class, roster, _, why, _, err := deriveScope(tc.numstat, tc.nameStatus, "", "", 1, nil, optionalInputs{})
			if err != nil {
				t.Fatalf("derive: unexpected err %v", err)
			}
			if class != tc.wantClass {
				t.Errorf("class = %q, want %q", class, tc.wantClass)
			}
			if !slices.Equal(roster, tc.wantRoster) {
				t.Errorf("roster = %v, want %v — rule (b): refuter joins every roster containing "+
					"security OR validity; docs-only stays coverage-only", roster, tc.wantRoster)
			}
			if why == "" {
				t.Errorf("why is empty — the size derivation must still be reported")
			}
		})
	}
}

// TestRecordReviewAcceptsRefuter — RED today: the store has no Go-level
// checker validation (that is the tool layer), so this dies at the
// review_reports.checker CHECK constraint until migration 0024 widens it.
// A refuter fail = it found and narrated a concrete bug; both verdicts must
// record like any other seat's.
func TestRecordReviewAcceptsRefuter(t *testing.T) {
	st := scopedGreenTask(t) // green + lane + passing drift check
	ctx := context.Background()

	round, missing, err := st.RecordReview(ctx, 1, "refuter",
		"fail", "concrete failure: X happens at store.go:42, then Y breaks")
	if err != nil {
		t.Fatalf("RecordReview(refuter) = %v, want nil — the review_reports.checker CHECK must "+
			"admit the refuter seat (migration 0024)", err)
	}
	if round != 1 {
		t.Errorf("round = %d, want 1", round)
	}
	// No scope declared: the fail-safe roster is all of ValidCheckers, so the
	// three lens seats are still missing after the refuter reported.
	for _, c := range []string{"security", "validity", "coverage"} {
		if !slices.Contains(missing, c) {
			t.Errorf("missing = %v, want it to still list %s (fail-safe roster)", missing, c)
		}
	}
}

// TestRecordScopeCarriesForwardRefuterFail — RED today (dies at the CHECK on
// the refuter's round-1 report). A refuter fail carries forward through the
// EXISTING carriedSeats path with no special-casing: round 2's roster must
// re-hear the seat regardless of the delta's size, and roster_why must say
// why. Mirrors TestRecordScopeCarriesForwardFailedSeat (scope_delta_test.go).
func TestRecordScopeCarriesForwardRefuterFail(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	// Round 1, no scope declared (fail-safe roster = all of ValidCheckers):
	// three lens passes and a refuter FAIL.
	for _, c := range []string{"security", "validity", "coverage"} {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("%s report: %v", c, err)
		}
	}
	if _, _, err := st.RecordReview(ctx, 1, "refuter", "fail",
		"concrete failure: X happens at store.go:42, then Y breaks"); err != nil {
		t.Fatalf("refuter report: %v — the seat cannot even report until the CHECK widens", err)
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "the refuter's finding is a valid-input defect"); err != nil {
		t.Fatalf("consolidation: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix the refuter's finding", RoundMeta{}); err != nil {
		t.Fatalf("close revise: %v", err)
	}

	// Round 2: a small cumulative — the size class alone would be
	// {security, validity, refuter}; the carry-forward is what this pins, so
	// assert the WHY names the round-1 fail, not just membership.
	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{})
	if err != nil {
		t.Fatalf("record round-2 scope: %v", err)
	}
	if !slices.Contains(sc.Roster, "refuter") {
		t.Fatalf("round-2 roster = %v, want refuter carried forward from its round-1 fail", sc.Roster)
	}
	if !strings.Contains(sc.Why, "refuter: failed round 1") {
		t.Errorf("why = %q, want the per-seat reason %q", sc.Why, "refuter: failed round 1")
	}
}

// TestNoScopeConsolidationTriggerRequiresFourSeats — RED today. White-box on
// the review_consolidations_fresh_reports trigger's ELSE fallback (no scope
// declared): today `< 3` lets a consolidation land over three lens reports;
// after the widening the fail-safe roster is four seats and the recreated
// trigger must refuse until the refuter reported too.
func TestNoScopeConsolidationTriggerRequiresFourSeats(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	for _, c := range []string{"security", "validity", "coverage"} {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("%s report: %v", c, err)
		}
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	var watermark int64
	if err := st.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM review_reports WHERE task_id = 1 AND round = 1 AND stage_log_id = ?`,
		head).Scan(&watermark); err != nil {
		t.Fatalf("reports watermark: %v", err)
	}

	// Straight into the table, past the app layer: with no scope declared and
	// only three of the four fail-safe seats reported, the trigger must abort.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_consolidations (task_id, round, proposal, report, stage_log_id, reports_head)
		 VALUES (1, 1, 'ship', 'three-seat pile', ?, ?)`, head, watermark)
	if err == nil || !strings.Contains(err.Error(), "consolidation gate") {
		t.Fatalf("consolidation over 3 of 4 fail-safe seats: err = %v, want the consolidation-gate "+
			"refusal — the trigger's no-scope fallback must count 4, not 3", err)
	}
}

// TestNoScopeDecisionTriggerRequiresFourSeats — RED today. The
// review_decisions side of the same fallback: today a raw ship decision over
// three lens reports (with a consolidation and a verify pass in place)
// satisfies every decision trigger; after the widening the DB must refuse it.
//
// Residual, documented for green: after the change a three-seat consolidation
// cannot land either (the test above), so this decision insert is refused by
// review_decisions_need_consolidation and/or the `< 4` fallback — the two
// cannot be isolated from each other by any reachable state. Green must still
// flip BOTH triggers' fallbacks; the migration recreates both.
func TestNoScopeDecisionTriggerRequiresFourSeats(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	for _, c := range []string{"security", "validity", "coverage"} {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("%s report: %v", c, err)
		}
	}
	// Today this lands (3 >= 3); after the widening it is legitimately refused
	// (ErrReviewIncomplete) — either way the decision below must not land.
	_, _, _ = st.RecordConsolidation(ctx, 1, "ship", "three-seat pile")
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}

	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "gate") {
		t.Fatalf("ship decision over 3 of 4 fail-safe seats: err = %v, want a gate refusal — "+
			"with no scope declared the DB must demand all four seats' reports", err)
	}
}
