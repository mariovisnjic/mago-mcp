// Task 156: a byte budget for static `next` guidance. This file holds the
// TARGETED tests for the conditional big sites the generic registry walk
// (TestEveryReplyNextIsBounded, tests/reply_budget_test.go) cannot reach on
// its own — each constructs the precondition the way the sibling fixture
// files already do (createClassed/startLane in risk_class_test.go,
// reviseRound/newGreenTask in premortem_test.go, reviseClose/scopeAt/
// greenTask in round_metadata_test.go and round_metadata_round2_test.go),
// reusing those fixtures rather than reinventing them.
//
// Written before the implementation, per the workflow. maxNextBytes
// (tests/reply_budget_test.go) references tools.MaxNextBytes, which does not
// exist yet — the whole `tests` package is RED (a build failure) until the
// green stage adds it. That is deliberate: see reply_budget_test.go's own
// comment on maxNextBytes.
package tests

import (
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// no-premortem refusal
// ---------------------------------------------------------------------------

// TestNoPremortemRefusalUnderBudget is task 156 AC1 at the no-premortem site
// (task_advance.go's ErrNoPremortem case): the refusal must still name
// premortem_record (the remedy) and "round" (the one-per-round rule
// TestReviseThenRedWithoutPremortemRefused and
// TestReviseThenRedWithoutPremortemRefused's siblings in premortem_test.go
// and premortem_round_test.go already require), but must fit the new
// next-text budget — today it does not (measured 644 B in design evidence,
// almost entirely restated rationale that premortem_record's own tool
// description already carries).
func TestNoPremortemRefusalUnderBudget(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	newGreenTask(t, cs, "no-premortem budget")
	reviseRound(t, cs, 1, "fix the ordering before the next round")

	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "FAIL: TestOrdering"})
	if env["ok"] != false || env["reason"] != "no-premortem" {
		t.Fatalf("want a no-premortem refusal, got: %v", env)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "premortem_record") {
		t.Errorf("no-premortem next does not name premortem_record: %q", next)
	}
	if !strings.Contains(strings.ToLower(next), "round") {
		t.Errorf("no-premortem next does not mention round: %q", next)
	}
	if n := len(next); n > maxNextBytes {
		t.Errorf("no-premortem next is %d bytes, over the %d-byte budget (task 156, AC1): %q",
			n, maxNextBytes, next)
	}
}

// ---------------------------------------------------------------------------
// greenCloseProtocol — both emission sites
// ---------------------------------------------------------------------------

// TestGreenStageHintUnderBudget is task 156 AC1 at greenCloseProtocol's first
// emission site (green_next.go:19, reached via task_advance's green-stage
// hint). Existing pins (tests/green_next_test.go's
// assertNextWalksProtocol, internal/tools/green_next_test.go's
// TestGreenNextStrings) require the substrings review_scope, drift_check,
// review_report, review_consolidate, review_close, 'red' to survive — this
// test additionally bounds the byte count, which today it does not
// (measured 484 B).
func TestGreenStageHintUnderBudget(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "green hint budget"})
	green := toGreenEnv(t, cs, 1)
	next, _ := green["next"].(string)
	if n := len(next); n > maxNextBytes {
		t.Errorf("green-stage next (task_advance) is %d bytes, over the %d-byte budget (task 156, AC1): %q",
			n, maxNextBytes, next)
	}
}

// TestReviewGateRefusalUnderBudget is greenCloseProtocol's second emission
// site (task_update.go:109, the review-gate refusal on an attempted
// completion with no ship). Existing pins
// (tests/green_next_test.go:TestTaskUpdateReviewGateNamesFullProtocol)
// require review_scope, drift_check, review_consolidate to survive — this
// test additionally bounds the byte count.
func TestReviewGateRefusalUnderBudget(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "review-gate budget"})
	toGreen(t, cs, 1)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "review-gate" {
		t.Fatalf("want a review-gate refusal, got: %v", env)
	}
	next, _ := env["next"].(string)
	if n := len(next); n > maxNextBytes {
		t.Errorf("review-gate next (task_update) is %d bytes, over the %d-byte budget (task 156, AC1): %q",
			n, maxNextBytes, next)
	}
}

// ---------------------------------------------------------------------------
// deltaGuidance — both variants (review_scope.go, round >= 2, no delta declared)
// ---------------------------------------------------------------------------

// deltaGuidanceIssue picks the deltaGuidance-shaped entry out of a
// review_scope reply's `issues` — the one naming delta_numstat or
// round_commit, as opposed to the (currently absent, in these fixtures) risk-
// class advisory entry.
func deltaGuidanceIssue(t *testing.T, env map[string]any) string {
	t.Helper()
	raw, _ := env["issues"].([]any)
	for _, is := range raw {
		s, _ := is.(string)
		if strings.Contains(s, "delta_numstat") || strings.Contains(s, "round_commit") {
			return s
		}
	}
	t.Fatalf("no deltaGuidance-shaped issues entry found: %v", raw)
	return ""
}

// TestDeltaGuidanceNoCommitUnderBudget is task 156 AC1 at deltaGuidance's
// no-commit variant (review_scope.go, round >= 2, nothing ever recorded a
// round_commit): round 1 closes revise with no round_commit, round 2 scopes
// with no delta_numstat, and the resulting issues entry must fit the budget
// — today it does not (design evidence measured ~1,009 B).
func TestDeltaGuidanceNoCommitUnderBudget(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "delta guidance no-commit budget")
	scopeAt(t, cs, id, "3\t1\tinternal/store/review.go", nil)
	reviseClose(t, cs, id, "round 1 revise", nil)

	scope2 := scopeAt(t, cs, id, "1\t1\tinternal/store/review.go", nil) // round 2, no delta declared
	guidance := deltaGuidanceIssue(t, scope2)
	if n := len(guidance); n > maxNextBytes {
		t.Errorf("deltaGuidance (no-commit variant) is %d bytes, over the %d-byte budget (task 156, AC1): %q",
			n, maxNextBytes, guidance)
	}
}

// TestDeltaGuidanceWithCommitUnderBudget is deltaGuidance's with-commit
// variant: round 1 closes revise WITH a round_commit recorded, round 2
// scopes with no delta_numstat, and the resulting issues entry (which names
// the recorded hash) must fit the budget — today it does not (design
// evidence measured ~700-900 B, hash-length dependent).
func TestDeltaGuidanceWithCommitUnderBudget(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "delta guidance with-commit budget")
	scopeAt(t, cs, id, "3\t1\tinternal/store/review.go", nil)
	reviseClose(t, cs, id, "round 1 revise", map[string]any{"round_commit": "abc1234"})

	scope2 := scopeAt(t, cs, id, "1\t1\tinternal/store/review.go", nil) // round 2, no delta declared
	guidance := deltaGuidanceIssue(t, scope2)
	if !strings.Contains(guidance, "abc1234") {
		t.Fatalf("the deltaGuidance entry does not name the recorded round_commit: %q", guidance)
	}
	if n := len(guidance); n > maxNextBytes {
		t.Errorf("deltaGuidance (with-commit variant) is %d bytes, over the %d-byte budget (task 156, AC1): %q",
			n, maxNextBytes, guidance)
	}
}

// ---------------------------------------------------------------------------
// review_close(revise) next — the one documented allow-list entry
// ---------------------------------------------------------------------------

// TestReviewCloseReviseNextStaticProseUnderBudget is task 156 AC1's allow-list
// case, DEFAULT-floor branch: with nothing ever recorded, the revise `next`
// carries no fence at all now (tests/round_metadata_round2_test.go's
// TestReviseNextEndsWithTheActiveRule Half 1 pins that), so
// instructionRegion(next) is the WHOLE string — and it must fit
// reviewCloseReviseNextBudget (850 B), the one documented exception to the
// flat maxNextBytes budget. Today it does not: design evidence measured
// ~1,736 B for this exact case.
func TestReviewCloseReviseNextStaticProseUnderBudget(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "revise next static-prose budget")
	next := nextOf(t, reviseClose(t, cs, id, "round 1 revise", nil), "review_close(revise)")

	instr := instructionRegion(next)
	if n := len(instr); n > reviewCloseReviseNextBudget {
		t.Errorf("review_close(revise) next's static prose is %d bytes, over the documented %d-byte "+
			"allow-list budget (task 156, AC1): %q", n, reviewCloseReviseNextBudget, instr)
	}
}

// TestReviewCloseReviseNextStaticProseUnderBudgetWithCustomRule is the
// allow-list case's CUSTOM-rule branch: AC3 requires a recorded rule still
// echo in full (fenced, as caller data), so this proves two things at once —
// the fence still fires for a custom rule (unchanged from before task 156),
// and the STATIC PROSE around it (instructionRegion, which excludes the
// fenced rule) still fits the same 850 B budget as the default case,
// because the caller-recorded rule's own bytes (up to maxTerminationRuleBytes
// = 2048) are excluded from this measurement by design — they are bounded
// separately, at write time. Today the static prose does not fit: design
// evidence measured ~1,033 B of it before the fence, over budget regardless
// of what the fence itself holds.
func TestReviewCloseReviseNextStaticProseUnderBudgetWithCustomRule(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "revise next static-prose budget, custom rule")
	rule := "FLOOR: a pessimistic-direction or cosmetic finding is recorded latent, never fixed."
	next := nextOf(t, reviseClose(t, cs, id, "round 1 revise", map[string]any{"termination_rule": rule}),
		"review_close(revise)")

	if _, fenced := fencedRule(next); !fenced {
		t.Errorf("review_close(revise) next carries no fenced rule when a CUSTOM termination_rule is on "+
			"record — task 156 AC3: a recorded rule must still echo in full, fenced as caller data: %q", next)
	}
	instr := instructionRegion(next)
	if n := len(instr); n > reviewCloseReviseNextBudget {
		t.Errorf("review_close(revise) next's static prose (excluding the fenced custom rule) is %d bytes, "+
			"over the %d-byte allow-list budget — the fenced custom rule must be EXCLUDED from this "+
			"measurement (task 156, AC1/AC3): %q", n, reviewCloseReviseNextBudget, instr)
	}
}
