package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// scopedGreenTask builds a task at green with a lane and a passing drift
// check — the state every scope scenario starts from. Implemented in terms of
// the newTaskFixture family (helpers_test.go): same subject, same StopAt.
func scopedGreenTask(t *testing.T) *Store {
	t.Helper()
	st, _ := newTaskFixture(t, taskFixtureOpts{Subject: "scope me", StopAt: "green"})
	return st
}

// White-box on purpose (the pattern of the other gate backstops): the swapped
// review_decisions_fresh_reports trigger must honor a recorded reduced
// roster, so prove it from straight SQL past the app layer.
func TestScopeTriggerAllowsReducedRoster(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	if _, err := st.RecordScope(ctx, 1, "2\t1\tREADME.md", "", "", "", ScopeOptions{}); err != nil {
		t.Fatalf("record docs-only scope: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "coverage", "pass", "doc ok"); err != nil {
		t.Fatalf("record coverage report: %v", err)
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	// One coverage report satisfies a docs-only round — for the consolidation
	// (whose trigger walks the same reduced roster) and then, straight into
	// the table, for the decision.
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "coverage clean"); err != nil {
		t.Fatalf("consolidation over a satisfied reduced roster should land: %v", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', ?)`, head); err != nil {
		t.Fatalf("decision over a satisfied reduced roster should pass the trigger: %v", err)
	}
}

func TestScopeTriggerRefusesMissingRequired(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	if _, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", ScopeOptions{}); err != nil {
		t.Fatalf("record small scope: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "security", "pass", "no findings"); err != nil {
		t.Fatalf("record security report: %v", err)
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	// A passing verify so the verify gate (0019) is satisfied and the roster
	// trigger is the one under test.
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	// validity is required by the small roster and missing — refused.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "review gate") {
		t.Fatalf("decision missing a required checker: err = %v, want the review-gate refusal", err)
	}
}

// The leaf class (roadmap step 34: additions-only, proven by a name_status
// declaration cross-checked against the numstat) drops the security seat —
// the same swapped trigger must honor its recorded validity + coverage +
// refuter roster: refuse the decision while coverage is missing, pass it
// once all three reports are in.
func TestScopeTriggerHonorsLeafRoster(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	if _, err := st.RecordScope(ctx, 1, "112\t0\tpuzzles/day7.go", "A\tpuzzles/day7.go", "", "", ScopeOptions{}); err != nil {
		t.Fatalf("record leaf scope: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "validity", "pass", "no findings"); err != nil {
		t.Fatalf("record validity report: %v", err)
	}
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	// A passing verify so the verify gate (0019) is satisfied for both raw
	// inserts below and the leaf-roster trigger is the one under test.
	if _, err := st.RecordVerify(ctx, 1, "static", "ran the artifact", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	// coverage is required by the leaf roster and missing — refused.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "review gate") {
		t.Fatalf("decision missing coverage: err = %v, want the review-gate refusal", err)
	}

	// validity + coverage + refuter satisfy a leaf round — no security seat
	// needed — for the consolidation (whose trigger walks the same reduced
	// roster) and then, straight into the table, for the decision.
	if _, _, err := st.RecordReview(ctx, 1, "coverage", "pass", "brief covered"); err != nil {
		t.Fatalf("record coverage report: %v", err)
	}
	if _, _, err := st.RecordReview(ctx, 1, "refuter", "pass", "tried and could not"); err != nil {
		t.Fatalf("record refuter report: %v", err)
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "leaf roster clean"); err != nil {
		t.Fatalf("consolidation over a satisfied leaf roster should land: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, stage_log_id) VALUES (1, 1, 'ship', ?)`, head); err != nil {
		t.Fatalf("decision over a satisfied leaf roster should pass the trigger: %v", err)
	}
}

// Revise-round security finding: duplicate paths collapse last-wins in the
// parser maps, so a garbled double-paste whose LAST numstat line removes
// nothing defeats the A-implies-no-removals cross-check and classes leaf over
// a hidden modification. Both parsers must refuse a path declared twice; a
// clean single-path pair still derives leaf (guard against over-refusal).
func TestDeriveScopeRefusesDuplicatePaths(t *testing.T) {
	// The reproduced bypass pair: the collapsed removedByPath["x.go"] = 0
	// hides the first line's 3 removed lines from the cross-check.
	_, _, _, _, _, err := deriveScope("5\t3\tx.go\n100\t0\tx.go", "A\tx.go", "", "", 1, nil, optionalInputs{})
	if !errors.Is(err, ErrBadNumstat) {
		t.Errorf("duplicate numstat path: err = %v, want ErrBadNumstat", err)
	}

	// The same collapse in the name_status parser.
	_, _, _, _, _, err = deriveScope("10\t0\tx.go", "A\tx.go\nA\tx.go", "", "", 1, nil, optionalInputs{})
	if !errors.Is(err, ErrBadNameStatus) {
		t.Errorf("duplicate name_status path: err = %v, want ErrBadNameStatus", err)
	}

	// A binary-first duplicate is caught only by the guard's binaryByPath
	// arm: removedByPath is populated for text lines, so the second (text)
	// line's path is already in binaryByPath but not removedByPath. Without
	// that arm the pair silently classes 'full' instead of refusing.
	_, _, _, _, _, err = deriveScope("-\t-\tx.go\n10\t0\tx.go", "", "", "", 1, nil, optionalInputs{})
	if !errors.Is(err, ErrBadNumstat) {
		t.Errorf("binary-first duplicate numstat path: err = %v, want ErrBadNumstat", err)
	}

	// A clean single-path pair still derives leaf.
	class, _, _, _, _, err := deriveScope("112\t0\tpuzzles/day7.go", "A\tpuzzles/day7.go", "", "", 1, nil, optionalInputs{})
	if err != nil || class != "leaf" {
		t.Errorf("clean pair: class = %q, err = %v, want leaf with no error", class, err)
	}
}
