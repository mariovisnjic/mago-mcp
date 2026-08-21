package store

import (
	"context"
	"slices"
	"testing"
)

// Task 146, round 2 — the fix for findings 271 and 272. Written before the
// implementation, per the workflow; every test here is BEHAVIORAL against the
// round-1 lane code (no new symbol), so the red is wrong answers, not compile
// errors.
//
// Finding 271 (refuter): the tier guard never compares the delta's class to the
// previous round's operative class, so a class-ESCALATING delta — a 500-line
// rewrite classifying full after a small round, a leaf round flipping to small
// — still excuses every previously-passed seat: the required roster shrinks as
// the delta grows. Finding 272 (coverage): optionality derives from
// delta_numstat alone though the brief says the tier "needs delta_name_status",
// so a file deleted in the prior round and re-added rewritten shows A at a path
// inside the cleared set and the A is ignored even when honestly declared.
//
// The contract these tests pin: prevClearedPaths carries the prior round's
// STORED class column out beside the paths (never re-derived from the stored
// cumulative — a prior delta-narrowed round stored the narrow class on
// purpose, and re-parsing would resurrect 271 through it); the delta's
// cross-check additionally reports whether a name-status was declared and
// whether any line is an A, in the SAME crossCheckNameStatus pass; and
// optionalSeats gains three suppressions, each missing proof failing toward
// required — no delta name-status declared; any A line; and the delta class's
// canonical seat set not a subset of the prior class's (docs-only→{coverage},
// small→{security,validity,refuter}, leaf→{validity,coverage,refuter},
// full→all four; an unrecognized class maps to EMPTY, which suppresses).
// Pass-evidence, carry-wins and the never-empty floor are unchanged.

// optionalRound1Roster is optionalRound1 with an explicit reporter list: only
// the named seats report (all pass), so a probe can distinguish "the roster's
// seats passed" from "every seat passed". The round still closes REVISE.
func optionalRound1Roster(t *testing.T, numstat, nameStatus string, reporters []string) *Store {
	t.Helper()
	st := scopedGreenTask(t) // green + passing drift check
	ctx := context.Background()
	if _, err := st.RecordScope(ctx, 1, numstat, nameStatus, "", "", ScopeOptions{}); err != nil {
		t.Fatalf("round-1 scope: %v", err)
	}
	for _, c := range reporters {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", c+" report"); err != nil {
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

// TestRecordScopeClassEscalationSuppressesOptional — finding 271, probe 1: a
// SMALL round 1 heard from its roster seats only; round 2's delta is a
// 500-line rewrite of a cleared file, classifying FULL. The full class demands
// a seat set the small prior never carried, so the tier is suppressed and the
// whole full roster is required — the roster must never shrink as the delta
// GROWS.
func TestRecordScopeClassEscalationSuppressesOptional(t *testing.T) {
	st := optionalRound1Roster(t,
		"2\t1\tinternal/store/a.go\n2\t1\tinternal/store/b.go",
		"M\tinternal/store/a.go\nM\tinternal/store/b.go",
		[]string{"security", "validity", "refuter"}) // the small roster, nothing volunteered
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"300\t200\tinternal/store/a.go\n2\t1\tinternal/store/b.go", "",
		"300\t200\tinternal/store/a.go", "M\tinternal/store/a.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — the delta classifies FULL after a SMALL prior "+
			"(finding 271: class escalation); a class the prior round never carried has cleared nothing", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, ValidCheckers) {
		t.Errorf("roster = %v, want the full ValidCheckers %v all required — the required roster must "+
			"never shrink as the delta grows", sc.Roster, ValidCheckers)
	}
}

// TestRecordScopeClassEscalationWithVolunteeredPass — finding 271, probe 2:
// same escalation, but coverage ALSO passed round 1 as a volunteered
// extra-roster report, so every full-class seat holds a prior pass and
// pass-evidence alone cannot save the round. Only the class comparison can.
func TestRecordScopeClassEscalationWithVolunteeredPass(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "M\tinternal/store/store.go", nil) // all four pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"300\t200\tinternal/store/store.go", "",
		"300\t200\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — every seat passed round 1, and that is exactly why "+
			"pass-evidence cannot be the only guard (finding 271): a 500-line rewrite is not the diff "+
			"those passes cleared", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, ValidCheckers) {
		t.Errorf("roster = %v, want the full ValidCheckers %v all required", sc.Roster, ValidCheckers)
	}
}

// TestRecordScopeRescopedRoundStillComparesPriorClass — finding 271, probe 3
// (the ship-voided-then-rescoped shape): round 2 declares TWICE at the same
// head — first with no delta, then again with a full-class delta. The
// prior-class evidence must come from ROUND 1's operative row (round-keyed at
// the prior decision head), never from round 2's own superseded re-declaration
// — an implementation that reads "the newest scope row before mine" would find
// the round-2 full-class row, call full ⊆ full satisfied, and excuse every
// seat.
func TestRecordScopeRescopedRoundStillComparesPriorClass(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "M\tinternal/store/store.go", nil)
	ctx := context.Background()

	// The rescope: a first round-2 declaration with no delta (full cumulative),
	// superseded by the real one that declares the delta.
	if _, err := st.RecordScope(ctx, 1, "300\t200\tinternal/store/store.go", "", "", "", ScopeOptions{}); err != nil {
		t.Fatalf("round-2 first declaration: %v", err)
	}
	sc, err := st.RecordScope(ctx, 1,
		"300\t200\tinternal/store/store.go", "",
		"300\t200\tinternal/store/store.go", "M\tinternal/store/store.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 re-declaration: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — the prior CLASS is round 1's stored 'small', not the "+
			"round-2 re-declaration's 'full' (finding 271, rescope shape)", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, ValidCheckers) {
		t.Errorf("roster = %v, want the full ValidCheckers %v all required", sc.Roster, ValidCheckers)
	}
}

// TestRecordScopeLeafToSmallFlipSuppressesOptional — finding 271, probe 4: a
// LEAF round 1 (additions-only; no security seat) followed by a small M-delta.
// Small demands security, which the leaf prior never carried — its volunteered
// pass notwithstanding, the class comparison must suppress: the seat SET of
// the delta's class is not a subset of the prior class's.
func TestRecordScopeLeafToSmallFlipSuppressesOptional(t *testing.T) {
	st := optionalRound1(t, "112\t0\tpuzzles/day7.go", "A\tpuzzles/day7.go", nil) // leaf; all four volunteer a pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"115\t3\tpuzzles/day7.go", "",
		"3\t1\tpuzzles/day7.go", "M\tpuzzles/day7.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — small demands security and the leaf prior carried no "+
			"security seat (finding 271: leaf→small flip)", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the small class's [security validity refuter] all required", sc.Roster)
	}
}

// TestRecordScopePriorFullSmallDeltaKeepsTier — the preserved narrowing, the
// task-139 case itself: a FULL round 1, then a small M-delta inside the
// cleared files WITH its name-status declared. small's seats are a subset of
// full's, nothing is added, the declaration is honest — the tier is earned
// exactly as round 1 of this task built it. Designed to pass today AND after
// the fix; it is the test that keeps the fix from over-suppressing.
func TestRecordScopePriorFullSmallDeltaKeepsTier(t *testing.T) {
	st := optionalRound1(t,
		"120\t40\tinternal/store/a.go\n80\t10\tinternal/store/b.go\n30\t5\tinternal/store/c.go",
		"M\tinternal/store/a.go\nM\tinternal/store/b.go\nM\tinternal/store/c.go",
		nil) // full class, all four pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"120\t40\tinternal/store/a.go\n80\t10\tinternal/store/b.go\n30\t5\tinternal/store/c.go", "",
		"3\t1\tinternal/store/a.go", "M\tinternal/store/a.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if !slices.Equal(sc.Roster, []string{"refuter"}) {
		t.Errorf("roster = %v, want [refuter] — a small M-delta inside a full prior's cleared files keeps "+
			"the tier (the task-139 saving the feature exists for)", sc.Roster)
	}
	if !slices.Equal(sc.OptionalRoster, []string{"security", "validity"}) {
		t.Errorf("optional_roster = %v, want [security validity]", sc.OptionalRoster)
	}
}

// TestRecordScopeNumstatOnlyDeltaEarnsNoTier — finding 272, the precondition:
// the brief says the tier "needs delta_name_status". A delta declared with the
// numstat alone proves nothing about ADDED files — an A and an M are
// indistinguishable in numstat counts — so no name-status means no tier, while
// the size narrowing (which never needed the proof) stands.
func TestRecordScopeNumstatOnlyDeltaEarnsNoTier(t *testing.T) {
	st := optionalRound1(t, "3\t1\tinternal/store/store.go", "M\tinternal/store/store.go", nil)
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "",
		"1\t1\tinternal/store/store.go", "", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — no delta_name_status was declared, and the tier's "+
			"whole proof of \"no new files\" lives in that declaration (finding 272)", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the delta class's [security validity refuter] all required — the size "+
			"narrowing stands; only the tier needs the name-status proof", sc.Roster)
	}
}

// TestRecordScopeRecreatedFileSuppressesOptional — finding 272, the core
// probe: round 1 DELETED foo.go (declared D, inside the cleared set); the
// round-2 delta re-adds it rewritten — an honest A at a path every seat
// "cleared". The path-subset check passes by construction, which is exactly
// the hole: an A line means new content no prior pass ever read, so the tier
// is suppressed.
func TestRecordScopeRecreatedFileSuppressesOptional(t *testing.T) {
	st := optionalRound1(t,
		"0\t30\tinternal/store/foo.go\n3\t1\tinternal/store/bar.go",
		"D\tinternal/store/foo.go\nM\tinternal/store/bar.go",
		nil) // small class, all four pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"40\t0\tinternal/store/foo.go\n3\t1\tinternal/store/bar.go", "",
		"40\t0\tinternal/store/foo.go", "A\tinternal/store/foo.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — foo.go was deleted in round 1 and re-added rewritten: "+
			"the path is inside the cleared set but the CONTENT is new, and the honest A says so "+
			"(finding 272)", sc.OptionalRoster)
	}
	// Within the small thresholds the small class outranks leaf
	// (TestReviewScopeLeafSmallStaysSmall), so this 40-line delta classifies
	// small — same class as the prior — and it is the A LINE alone that
	// suppresses.
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the small class's [security validity refuter] all required", sc.Roster)
	}
}

// TestRecordScopeAllAddsDeltaNeverEarnsTier — the deltaAnyAdds rule isolated:
// after a FULL prior the delta's class (small — it outranks leaf inside the
// small thresholds) is a strict subset of full's seats, so the class
// comparison alone would let this additions-only delta earn the tier. The A
// line must suppress it by itself — an all-adds delta never earns a tier,
// whatever class its size lands in.
func TestRecordScopeAllAddsDeltaNeverEarnsTier(t *testing.T) {
	st := optionalRound1(t,
		"120\t40\tinternal/store/a.go\n80\t10\tinternal/store/b.go\n40\t0\tinternal/store/new.go",
		"M\tinternal/store/a.go\nM\tinternal/store/b.go\nA\tinternal/store/new.go",
		nil) // full class, all four pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"120\t40\tinternal/store/a.go\n80\t10\tinternal/store/b.go\n40\t0\tinternal/store/new.go", "",
		"40\t0\tinternal/store/new.go", "A\tinternal/store/new.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — an all-A delta is new content by definition; its class "+
			"being a subset of full's must not save it (finding 272: the A rule stands alone)", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the small class's [security validity refuter] all required", sc.Roster)
	}
}

// TestRecordScopeDeletionOnlyDeltaKeepsTier — the fix's precision, the other
// direction: a deletion-only delta (all D, inside the cleared paths, same
// class) adds nothing and stays within what every seat read, so it still earns
// the tier. Designed to pass today AND after — it is what keeps the A-rule
// from being implemented as "any name-status line suppresses".
func TestRecordScopeDeletionOnlyDeltaKeepsTier(t *testing.T) {
	st := optionalRound1(t,
		"3\t1\tinternal/store/a.go\n0\t20\tinternal/store/b.go",
		"M\tinternal/store/a.go\nD\tinternal/store/b.go",
		nil) // small class, all four pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"3\t1\tinternal/store/a.go\n0\t20\tinternal/store/b.go", "",
		"0\t10\tinternal/store/a.go", "D\tinternal/store/a.go", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if !slices.Equal(sc.Roster, []string{"refuter"}) {
		t.Errorf("roster = %v, want [refuter] — a deletion-only delta inside the cleared surface adds "+
			"nothing and keeps the tier", sc.Roster)
	}
	if !slices.Equal(sc.OptionalRoster, []string{"security", "validity"}) {
		t.Errorf("optional_roster = %v, want [security validity]", sc.OptionalRoster)
	}
}

// TestRecordScopeDocsDeltaAfterCodePriorStaysRequired — the mutually-non-subset
// direction: docs-only demands coverage, which small never carried, so a docs
// delta after a small prior earns nothing. NOTE: this test passes against the
// round-1 code too, by coincidence — the never-empty floor already re-requires
// the single docs seat — so it is a direction pin, not a red discriminator:
// after the fix the same observable holds for the RIGHT reason (the class
// comparison), and this test is what notices if a later change removes the
// floor and leaves the direction unguarded.
func TestRecordScopeDocsDeltaAfterCodePriorStaysRequired(t *testing.T) {
	st := optionalRound1(t,
		"3\t1\tinternal/store/a.go\n2\t1\tREADME.md",
		"M\tinternal/store/a.go\nM\tREADME.md",
		nil) // small class (docs+code mix), all four pass
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1,
		"3\t1\tinternal/store/a.go\n2\t1\tREADME.md", "",
		"2\t1\tREADME.md", "M\tREADME.md", ScopeOptions{})
	if err != nil {
		t.Fatalf("round-2 scope: %v", err)
	}
	if len(sc.OptionalRoster) != 0 {
		t.Errorf("optional_roster = %v, want none — docs-only demands coverage, which the small prior "+
			"never carried", sc.OptionalRoster)
	}
	if !slices.Equal(sc.Roster, []string{"coverage"}) {
		t.Errorf("roster = %v, want the docs-only [coverage] required", sc.Roster)
	}
}
