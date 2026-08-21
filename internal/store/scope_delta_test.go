package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// Task 85: the roster must derive from the round's DELTA (round >= 2), unioned
// with any seat that returned fail in the previous round, while round 1 stays
// byte-identical to today. These tests pin the NEW DeriveScope/RecordScope
// contract (a delta numstat/name_status pair + a round + a carry-forward seat
// set); they are the RED signal for the new symbols — DeriveScope's extended
// signature, RecordScope's two new delta parameters, and
// ErrBadDeltaNumstat/ErrBadDeltaNameStatus — none of which exist against
// today's code, so this whole file fails to COMPILE until GREEN adds them.

// TestDeriveScopeRound1Unchanged — criterion 3: round 1 has no previous round,
// so the cumulative IS the delta and no seat carries forward. The class and
// roster must be identical to the pre-delta behavior. This test is designed to
// PASS once GREEN lands — the "don't regress round 1" guard.
func TestDeriveScopeRound1Unchanged(t *testing.T) {
	cases := []struct {
		name       string
		numstat    string
		nameStatus string
		wantClass  string
		wantRoster []string
	}{
		{"docs-only", "2\t1\tREADME.md", "", "docs-only", []string{"coverage"}},
		{"small", "3\t1\tinternal/store/store.go", "", "small", []string{"security", "validity", "refuter"}},
		{"leaf", "112\t0\tpuzzles/day7.go", "A\tpuzzles/day7.go", "leaf", []string{"validity", "coverage", "refuter"}},
		{
			"full",
			"120\t40\tinternal/store/store.go\n80\t10\tinternal/tools/lane.go\n30\t5\tinternal/dashboard/dashboard.go",
			"", "full", []string{"security", "validity", "coverage", "refuter"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// round 1, empty delta, no carry-forward seats.
			class, roster, why, err := DeriveScope(tc.numstat, tc.nameStatus, "", "", 1, nil)
			if err != nil {
				t.Fatalf("round-1 derive: unexpected err %v", err)
			}
			if class != tc.wantClass {
				t.Errorf("class = %q, want %q (round 1 must match today)", class, tc.wantClass)
			}
			if !slices.Equal(roster, tc.wantRoster) {
				t.Errorf("roster = %v, want %v (round 1 must match today)", roster, tc.wantRoster)
			}
			if why == "" {
				t.Errorf("why is empty — the size derivation must still be reported")
			}
		})
	}
}

// TestDeriveScopeDeltaNarrows — the behavioral core (task-84 round-7 shape): the
// cumulative lane diff is huge, but the round's actual change is tiny and its
// path is a subset of the cumulative. The roster must derive from the DELTA
// (small), not the cumulative (full). Against today's code this cannot even be
// expressed — DeriveScope has no delta parameter — so it is a new-signature
// (compile-boundary) test.
func TestDeriveScopeDeltaNarrows(t *testing.T) {
	cum := "120\t40\tinternal/store/store.go\n80\t10\tinternal/tools/lane.go\n30\t5\tinternal/dashboard/dashboard.go"
	delta := "3\t1\tinternal/store/store.go" // path is a subset of the cumulative
	class, roster, _, err := DeriveScope(cum, "", delta, "", 2, nil)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	if class != "small" {
		t.Errorf("class = %q, want small — the roster derives from the DELTA, not the cumulative", class)
	}
	if !slices.Equal(roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want [security validity refuter] (the delta's class)", roster)
	}
}

// TestDeriveScopeDeltaOutsideCumulativeWidens — criterion 5, the most important
// test. A delta whose path is NOT in the cumulative's path set is unresolvable
// (a wrong base, or a revert to base-identical), so it cannot be trusted to
// narrow. The classifier MUST widen to the full roster, never honor the delta's
// smaller class. Narrowing here would silently drop a checker seat over a real
// change — the worst failure this codebase can have.
func TestDeriveScopeDeltaOutsideCumulativeWidens(t *testing.T) {
	cum := "3\t1\tinternal/store/store.go"   // small on its own
	delta := "3\t1\tinternal/tools/other.go" // path absent from the cumulative
	class, roster, _, err := DeriveScope(cum, "", delta, "", 2, nil)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	if !slices.Equal(roster, ValidCheckers) {
		t.Fatalf("roster = %v, want the full ValidCheckers %v — a delta path absent from the cumulative must WIDEN, "+
			"never narrow to the delta's class; honoring it would silently skip a checker seat over an unverifiable change",
			roster, ValidCheckers)
	}
	if class != "full" {
		t.Errorf("class = %q, want full (the fail-safe class)", class)
	}
}

// TestDeriveScopeEmptyDeltaKeepsCumulative — criterion 6: a re-scope at the same
// head with no new work (empty/absent delta) must fall back to the cumulative's
// classification, and must NEVER derive an empty roster.
func TestDeriveScopeEmptyDeltaKeepsCumulative(t *testing.T) {
	cum := "3\t1\tinternal/store/store.go" // small
	class, roster, _, err := DeriveScope(cum, "", "", "", 2, nil)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	if len(roster) == 0 {
		t.Fatalf("empty delta produced an EMPTY roster — criterion 6: a round with no delta keeps the cumulative's roster, never []")
	}
	if !slices.Equal(roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("roster = %v, want the cumulative's [security validity refuter]", roster)
	}
	_ = class
}

// TestDeriveScopeBadDeltaRefused — criterion 5, strictest direction: a delta
// declaration that does not parse is refused (ErrBadDeltaNumstat /
// ErrBadDeltaNameStatus), and no roster is derived from it.
func TestDeriveScopeBadDeltaRefused(t *testing.T) {
	cum := "3\t1\tinternal/store/store.go"

	class, roster, why, err := DeriveScope(cum, "", "this is not numstat", "", 2, nil)
	if !errors.Is(err, ErrBadDeltaNumstat) {
		t.Errorf("bad delta numstat: err = %v, want ErrBadDeltaNumstat", err)
	}
	if roster != nil {
		t.Errorf("a bad delta must derive no roster, got %v", roster)
	}
	_, _ = class, why

	// A delta name_status that does not parse is refused the same way, tagged as
	// the DELTA declaration so the tool can point at the right paste.
	if _, _, _, err := DeriveScope(cum, "", "3\t1\tinternal/store/store.go", "Z\tinternal/store/store.go", 2, nil); !errors.Is(err, ErrBadDeltaNameStatus) {
		t.Errorf("bad delta name_status: err = %v, want ErrBadDeltaNameStatus", err)
	}
}

// revisedRoundCoverageFailed builds a task whose round 1 is fully satisfied and
// closed REVISE, with COVERAGE returning fail — the state that must carry the
// coverage seat forward into round 2 (criterion 11). Sibling of revisedRound
// (round_guard_test.go), which closes all-pass.
func revisedRoundCoverageFailed(t *testing.T) *Store {
	t.Helper()
	st := scopedGreenTask(t) // green + passing drift check
	ctx := context.Background()
	if _, _, err := st.RecordReview(ctx, 1, "security", "pass", "no findings"); err != nil {
		t.Fatalf("security report: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "validity", "pass", "no findings"); err != nil {
		t.Fatalf("validity report: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "coverage", "fail", "criterion 3 uncovered"); err != nil {
		t.Fatalf("coverage report: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "refuter", "pass", "tried and could not"); err != nil {
		t.Fatalf("refuter report: %v", err)
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "coverage failed — fix and re-review"); err != nil {
		t.Fatalf("consolidation: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "close criterion 3", RoundMeta{}); err != nil {
		t.Fatalf("close revise: %v", err)
	}
	return st
}

// TestRecordScopeCarriesForwardFailedSeat — criterion 11 through the store: a
// round-2 delta that classes small (security+validity) must still carry the
// coverage seat because coverage failed round 1, and the why must say so
// (criterion 12). RecordScope computes the round and the carry-forward set
// internally.
func TestRecordScopeCarriesForwardFailedSeat(t *testing.T) {
	st := revisedRoundCoverageFailed(t)
	ctx := context.Background()
	// Empty delta -> falls back to the cumulative's class (small); coverage
	// still carries forward from its round-1 fail.
	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{})
	if err != nil {
		t.Fatalf("record round-2 scope: %v", err)
	}
	if !slices.Contains(sc.Roster, "coverage") {
		t.Fatalf("round-2 roster = %v, want coverage carried forward from its round-1 fail (criterion 11)", sc.Roster)
	}
	if !strings.Contains(sc.Why, "coverage: failed round 1") {
		t.Errorf("why = %q, want the per-seat reason %q (criterion 12)", sc.Why, "coverage: failed round 1")
	}
}

// TestRecordScopeAllPassRoundDoesNotWiden — carry-forward may only ever WIDEN:
// an all-pass round 1 carries no seat, so round 2's roster is the size class
// alone, with no spurious additions.
func TestRecordScopeAllPassRoundDoesNotWiden(t *testing.T) {
	st := revisedRound(t) // round 1 all-pass, closed revise
	ctx := context.Background()
	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{})
	if err != nil {
		t.Fatalf("record round-2 scope: %v", err)
	}
	if !slices.Equal(sc.Roster, []string{"security", "validity", "refuter"}) {
		t.Errorf("round-2 roster = %v, want [security validity refuter] — an all-pass round widens by nothing", sc.Roster)
	}
}

// TestScopeTriggerHonorsCarriedForwardRoster — the trigger backstop (white-box
// SQL, like TestScopeTriggerHonorsLeafRoster). RecordScope writes the
// carried-forward roster — small's {security, validity, refuter} plus the
// carried coverage, i.e. all of ValidCheckers — into
// review_scope_checkers; the UNTOUCHED review_decisions_fresh_reports trigger
// must enforce it through that single stored source: a round-2 decision missing
// coverage's report is refused, and passes once coverage is in. Proves
// criterion 7 holds by construction — the derivation changed, the trigger did
// not.
func TestScopeTriggerHonorsCarriedForwardRoster(t *testing.T) {
	st := revisedRoundCoverageFailed(t)
	ctx := context.Background()

	sc, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{})
	if err != nil {
		t.Fatalf("record round-2 scope: %v", err)
	}
	if !slices.Equal(sc.Roster, ValidCheckers) {
		t.Fatalf("round-2 roster = %v, want the full roster (coverage carried) for the trigger to enforce", sc.Roster)
	}

	// Round-2 reports for security + validity + refuter — coverage still missing.
	for _, c := range []string{"security", "validity", "refuter"} {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("round-2 %s report: %v", c, err)
		}
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	// A passing verify so the verify gate (0019) is satisfied and the
	// fresh-reports trigger is the one under test.
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}

	// coverage is required by the carried-forward roster and missing — refused.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 2, 'ship', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "review gate") {
		t.Fatalf("round-2 decision missing carried-forward coverage: err = %v, want the review-gate refusal", err)
	}

	// With coverage's report and a consolidation over the satisfied roster, the
	// same trigger passes.
	if _, _, err := st.RecordReview(ctx, 1, "coverage", "pass", "criterion 3 now covered"); err != nil {
		t.Fatalf("round-2 coverage report: %v", err)
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "carried-forward coverage clean"); err != nil {
		t.Fatalf("round-2 consolidation over a satisfied roster should land: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 2, 'ship', ?)`, head); err != nil {
		t.Fatalf("round-2 decision over a satisfied carried roster should pass the trigger: %v", err)
	}
}
