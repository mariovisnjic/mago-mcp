package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// Task 146: on round >= 2 the roster splits into REQUIRED and OPTIONAL tiers. A
// seat that PASSED the previous round becomes optional when the round delta
// stays within the file set that seat already cleared (the previous round's
// operative declared numstat) and introduces no new surface class; a failed
// seat stays required (the carry-forward, unchanged); and the consolidate/close
// gates demand only the required set. These tests pin the NEW contract — the
// ReviewScope.OptionalRoster field, RecordScope's trailing ScopeOptions
// parameter (the RoundMeta precedent: named at call sites, no silent swap), and
// the optional-eligibility rules — none of which exist against today's code, so
// this file fails to COMPILE until GREEN adds them (the scope_delta_test.go
// precedent). Once the symbols exist, every assertion is behavioral.
//
// The grounding record is task 139: security passed rounds 2-5 and its round-5
// run was ~70k tokens re-confirming lock-order analysis untouched by a
// same-critical-section edit; the round-4 consolidator explicitly recommended a
// reduced roster and the store had no way to express it.
//
// Eligibility (the design's rules 1-7): a seat S is optional for round N iff a
// parsed delta is a proven subset of the cumulative; a prior-round operative
// scope exists whose declared paths are the cleared set; S has an operative
// round-(N-1) PASS; delta paths ⊆ cleared set; the delta brings no binary and
// demands no seat absent from the prior roster; S was not carried as failed;
// and neither the force flag nor the never-empty floor claims S.

// optionalRound1 builds a task whose round 1 ran WITH a declared scope (so a
// cleared file set is on record), heard from all four seats (extra-roster
// reports are allowed and land before the consolidation), and closed REVISE.
// verdicts overrides a seat's verdict; unnamed seats pass. Sibling of
// revisedRound (round_guard_test.go), which declares no scope.
func optionalRound1(t *testing.T, numstat, nameStatus string, verdicts map[string]string) *Store {
	t.Helper()
	st := scopedGreenTask(t) // green + passing drift check
	ctx := context.Background()
	if _, err := st.RecordScope(ctx, 1, numstat, nameStatus, "", "", ScopeOptions{}); err != nil {
		t.Fatalf("round-1 scope: %v", err)
	}
	for _, c := range ValidCheckers {
		v := verdicts[c]
		if v == "" {
			v = "pass"
		}
		if _, _, err := st.RecordReview(ctx, 1, c, v, c+" report"); err != nil {
			t.Fatalf("round-1 %s report: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "one item to fix"); err != nil {
		t.Fatalf("round-1 consolidation: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", RoundMeta{}); err != nil {
		t.Fatalf("round-1 revise close: %v", err)
	}
	return st
}

// TestRecordScopeTagsPassedSeatsOptional — acceptance criterion 1, both halves
// in one flow: coverage failed round 1 so it is REQUIRED (carry-forward wins
// over any eligibility), while security/validity/refuter passed round 1 and the
// round-2 delta stays inside the file they cleared, so all three are OPTIONAL —
// each tagged with the reason.
func TestRecordScopeTagsPassedSeatsOptional(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "", map[string]string{"coverage": "fail"})
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "",
		"1\t1\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if sc.Round != 2 {
		t.Fatalf("round = %d, want 2", sc.Round)
	}
	// Roster keeps its existing meaning — the seats the round DEMANDS (what
	// review_scope_checkers stores and every gate reads). Here that is coverage
	// alone: the only carried fail, with every size-roster seat optional.
	if !slices.Equal(sc.Roster, []string{"coverage"}) {
		t.Errorf("roster = %v, want [coverage] — the required set is the carried fail alone; "+
			"the passed seats moved to the optional tier (criterion 1)", sc.Roster)
	}
	if !slices.Equal(sc.OptionalRoster, []string{"security", "validity", "refuter"}) {
		t.Errorf("optional_roster = %v, want [security validity refuter] — each passed round 1 and the "+
			"delta stays within the file set it cleared", sc.OptionalRoster)
	}
	if why := sc.RosterWhy["security"]; !strings.Contains(why, "passed round 1") ||
		!strings.Contains(why, "delta within cleared surface") {
		t.Errorf("roster_why[security] = %q, want it to say %q and %q", why,
			"passed round 1", "delta within cleared surface")
	}
	if why := sc.RosterWhy["coverage"]; !strings.Contains(why, "coverage: failed round 1") {
		t.Errorf("roster_why[coverage] = %q, want the carried reason %q", why, "coverage: failed round 1")
	}
}

// TestRecordScopeNoDeltaNoOptionalTier — acceptance criterion 3: without a
// declared delta nothing can be proven about what a seat already cleared, so
// EVERYTHING stays required and the roster is exactly today's cumulative
// derivation. The optional tier is opt-in via the delta, never a default.
func TestRecordScopeNoDeltaNoOptionalTier(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "", nil) // all four passed
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — no delta means no proof, so current behavior is "+
			"preserved (criterion 3)", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the cumulative's [security validity refuter], all required", sc.Roster)
	}
}

// TestRecordScopeDeltaBeyondClearedSurfaceStaysRequired — eligibility rule 4:
// the delta is a valid subset of the CUMULATIVE (so the size narrowing holds),
// but touches a file the previous round's declaration never contained. No seat
// cleared that file, so no seat may go optional over it.
func TestRecordScopeDeltaBeyondClearedSurfaceStaysRequired(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/a.go", "", nil) // round 1 cleared a.go only
	ctx := context.Background()

	// Round 2's cumulative grew a second file; the delta is exactly that new
	// file — inside the cumulative, outside the cleared surface.
	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/a.go\n5\t2\tinternal/store/b.go", "",
		"5\t2\tinternal/store/b.go", "M\tinternal/store/b.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — the delta touches %s, which round 1's declaration "+
			"never contained, so no seat has cleared it", sc.OptionalRoster, "internal/store/b.go")
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want [security validity refuter] all required", sc.Roster)
	}
}

// TestRecordScopeNoPriorScopeNoOptionalTier — the fail-safe for rule 2: round 1
// ran the undeclared full roster (revisedRound declares no scope), so all four
// seats hold operative passes but the file set they cleared is UNKNOWN. The
// delta still narrows the size class — that mechanism predates this task — but
// no seat goes optional.
func TestRecordScopeNoPriorScopeNoOptionalTier(t *testing.T) {
	st := revisedRound(t) // round 1: no scope, all four pass, closed revise
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "",
		"1\t1\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — round 1 declared no scope, so the cleared file set "+
			"is unknown and nothing may be proven optional against it", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the delta's [security validity refuter], all required", sc.Roster)
	}
}

// TestRecordScopeBinaryDeltaSuppressesOptional — eligibility rule 5: a binary
// in the delta makes its size unknowable from numstat, which already forces the
// conservative full class; it must ALSO suppress the optional tier, or the
// tier would hand back with one hand what the binary fail-safe took with the
// other.
func TestRecordScopeBinaryDeltaSuppressesOptional(t *testing.T) {
	cum := "3\t1\tinternal/store/a.go\n-\t-\tassets/logo.png"
	st := optionalRound1(t, cum, "", nil) // round 1: full class (binary), all four pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, cum, "", "-\t-\tassets/logo.png", "M\tassets/logo.png", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — a binary delta is unknowable from numstat, so "+
			"nothing about it is provably within a cleared surface", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, ValidCheckers) {
		t.Errorf("roster = %v, want the full ValidCheckers %v, all required", sc.Roster, ValidCheckers)
	}
}

// TestRecordScopeOptionalNeverEmptiesRequired — the never-empty floor: after an
// all-pass round 1, every size-roster seat is eligible, and honoring them all
// would leave a round with ZERO required reports — a consolidation over an
// empty pile and a close over nothing, the extreme form of "a narrowing bug
// silently skips a checker seat" (scope.go's own worst-failure line). The
// refuter — the adversarial seat that joins every code roster — stays required.
func TestRecordScopeOptionalNeverEmptiesRequired(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "", nil) // all four passed
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "",
		"1\t1\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.Roster) == 0 {
		t.Fatalf("roster is EMPTY — the optional tier may never empty the required set; a zero-seat " +
			"round would close over an empty report pile")
	}
	if !slices.Equal(sc.Roster, []string{"refuter"}) {
		t.Errorf("roster = %v, want [refuter] — when every size seat is eligible the refuter holds the "+
			"floor on a code class", sc.Roster)
	}
	if !slices.Equal(sc.OptionalRoster, []string{"security", "validity"}) {
		t.Errorf("optional_roster = %v, want [security validity]", sc.OptionalRoster)
	}
}

// TestRecordScopeForceFullRosterSuppressesOptional — the escape hatch: the
// caller (a lead on a destructive-risk task, typically) forces every derived
// seat back into the required tier. The flag suppresses the TIER, not the size
// narrowing — the delta's class still picks the seats; they are all simply
// required.
func TestRecordScopeForceFullRosterSuppressesOptional(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "", nil) // all four passed
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "",
		"1\t1\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{ForceFullRoster: true})
	if err != nil {
		t.Fatalf("round-2 forced scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — force_full_roster suppresses the optional tier", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the delta class's [security validity refuter], all required", sc.Roster)
	}
}

// TestConsolidateAndCloseNeedOnlyRequiredSeats — acceptance criterion 2, first
// half, through both enforcement layers: with the required set at [refuter]
// alone, the refuter's report satisfies missingCheckers (the consolidate gate)
// AND the untouched review_decisions_fresh_reports trigger — proven white-box
// with a raw decision INSERT, the TestScopeTriggerHonorsCarriedForwardRoster
// pattern. The trigger reads review_scope_checkers, so storing only required
// seats there is what makes the DB backstop agree with the Go gate by
// construction.
func TestConsolidateAndCloseNeedOnlyRequiredSeats(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "", nil)
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "",
		"1\t1\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if !slices.Equal(sc.Roster, []string{"refuter"}) {
		t.Fatalf("roster = %v, want [refuter] — the fixture needs a one-seat required set", sc.Roster)
	}

	// The one required report closes the missing list.
	_, missing, err := st.RecordReview(ctx, 1, "refuter", "pass", "tried and could not")
	if err != nil {
		t.Fatalf("round-2 refuter report: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("missing = %v after the only required seat reported — the gate must count required "+
			"seats only (criterion 2)", missing)
	}

	// The consolidator proceeds without the optional seats.
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "required seat clean"); err != nil {
		t.Fatalf("consolidation with only the required seat reported: %v — optional seats must not "+
			"block the round", err)
	}

	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	// White-box: the decision trigger honors the stored required-only roster.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 2, 'ship', ?)`, head); err != nil {
		t.Fatalf("round-2 decision with only required seats reported should pass the trigger: %v", err)
	}
}

// TestOptionalLateReportStillRecordsAndVoidsConsolidation — acceptance
// criterion 2, second half: running an optional seat is always allowed
// (review_report accepts it exactly as before), and its late report voids a
// stale consolidation exactly as any report does today — the roster-blind
// reports_head watermark is what preserves this with no change.
func TestOptionalLateReportStillRecordsAndVoidsConsolidation(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "", nil)
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "",
		"1\t1\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if !slices.Contains(sc.OptionalRoster, "security") {
		t.Fatalf("optional_roster = %v, want security in it — the fixture needs an optional seat to run late", sc.OptionalRoster)
	}

	if _, _, err := st.RecordReview(ctx, 1, "refuter", "pass", "tried and could not"); err != nil {
		t.Fatalf("round-2 refuter report: %v", err)
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "required seat clean"); err != nil {
		t.Fatalf("consolidation over the required set: %v", err)
	}

	// The optional seat runs anyway — allowed, recorded, and it voids the
	// consolidation that never read it.
	if _, _, err := st.RecordReview(ctx, 1, "security", "pass", "lock order re-confirmed"); err != nil {
		t.Fatalf("an optional seat's report must still record: %v", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); !errors.Is(err, ErrNoConsolidation) {
		t.Fatalf("close after an optional seat's late report: err = %v, want ErrNoConsolidation — the "+
			"late report voids the stale consolidation as today (criterion 2)", err)
	}

	// The seat re-runs over the grown pile and the round closes.
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "optional security also clean"); err != nil {
		t.Fatalf("re-consolidation over the grown pile: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); err != nil {
		t.Fatalf("close after the re-consolidation: %v", err)
	}
}
