package store

import (
	"os"
	"strings"
	"testing"
)

// Task 155 (context diet), AC1: incident narrative — the task-139/83
// war-story sentences that JUSTIFY a rule, as opposed to the rule itself —
// moves out of CLAUDE.md into docs/rationale.md, with a one-line pointer left
// behind at each excision point. The RULES stay in CLAUDE.md and stay
// complete (AC5); only the round-by-round incident history relocates.
//
// The 8 spans below were identified during design (task 155 investigation) by
// a STRUCTURAL marker — a sentence anchored to a task/round/finding number —
// the same discipline CLAUDE.md's own matrix-recognizer convention uses
// ("every other gate here records shape and never judges content"), not a
// subjective read of what feels verbose. Each is matched on a short,
// distinctive substring rather than the whole span verbatim, so a paraphrase
// that keeps the same incident content still satisfies the test — the point
// is that the STORY moved, not that rationale.md quotes CLAUDE.md
// byte-for-byte.
//
// RED right now: docs/rationale.md does not exist (TestNarrativeSpansLiveIn
// RationaleDoc fails on the read), and CLAUDE.md still carries every span
// inline (TestNarrativeSpansLeaveCLAUDEMd fails because each needle is still
// found where it should have been replaced by a pointer).

// repoRoot is CLAUDE.md/docs/rationale.md's location relative to this
// package's test binary — go test runs with CWD = the package dir, so the
// repo root is one level up (internal/store is directly under it), matching
// TestNoLaneFileIsAMatrixSection's own "../.." convention two directories up
// for that test's deeper nesting note: that test also uses "../.." because it
// SkipDirs into the same internal/store directory — see riskclass_test.go.
const repoRoot = "../.."

// narrativeSpans are the 8 incident-narrative sentences design evidence found
// in CLAUDE.md, byte-verified against the live pristine file during
// investigation (task 155). needle is a short substring unique to that span —
// verified not to collide with any sibling span's wording (e.g. span F's
// "paid a full four-seat round to" vs. span B's "paid a full four-seat panel"
// and span E's "cost a full four-seat round" — three different verbs/nouns in
// the same bullet family).
var narrativeSpans = []struct {
	name   string
	needle string
}{
	{"risk-class: Task 139 rounds 2-5 missed-cell story (CLAUDE.md:93-98)", "rounds 2-5 were each"},
	{"risk-class: Task 139 round-1 drift-check story (CLAUDE.md:107-110)", "Task 139's round-1 drift check passed"},
	{"review_scope: task 83 git-add-A story (CLAUDE.md:196-199)", "79% of the added lines"},
	{"termination_rule: task 139 five-rounds story (CLAUDE.md:280-284)", "task 139 ran five rounds"},
	{"pre-mortem: Task 139 round-3/round-4 defect story (CLAUDE.md:302-307)", "its round-3 defect (finding 223"},
	{"pre-mortem: stage_log_id keying defect story (CLAUDE.md:308-311)", "paid a full four-seat round to"},
	{"worktree hygiene: task 83 probe-file collision story (CLAUDE.md:377-378)", "one seat wrote a probe test file"},
	{"clock-frame: task 83 round-3 phantom-skew story (CLAUDE.md:382-383)", "invented a +2h gap"},
}

// TestNarrativeSpansLiveInRationaleDoc is AC1's positive half: docs/rationale.md
// exists and carries every incident narrative moved out of CLAUDE.md.
func TestNarrativeSpansLiveInRationaleDoc(t *testing.T) {
	body, err := os.ReadFile(repoRoot + "/docs/rationale.md")
	if err != nil {
		t.Fatalf("docs/rationale.md does not exist yet (AC1 unmet): %v", err)
	}
	text := string(body)
	for _, span := range narrativeSpans {
		if !strings.Contains(text, span.needle) {
			t.Errorf("docs/rationale.md is missing the %q narrative (want a passage containing %q)",
				span.name, span.needle)
		}
	}
}

// TestNarrativeSpansLeaveCLAUDEMd is AC1's negative half: the SAME narrative
// sentences no longer sit inline in CLAUDE.md — a one-line pointer replaces
// each. This test does not check that the RULE each span used to justify
// stays (AC5's concern, not unit-testable this way) — only that the STORY
// left, matching the design's split: narrative-vs-rule, not a thinning of the
// contract.
func TestNarrativeSpansLeaveCLAUDEMd(t *testing.T) {
	body, err := os.ReadFile(repoRoot + "/CLAUDE.md")
	if err != nil {
		t.Fatalf("read CLAUDE.md: %v", err)
	}
	text := string(body)
	for _, span := range narrativeSpans {
		if strings.Contains(text, span.needle) {
			t.Errorf("CLAUDE.md still contains the %q narrative inline (still has %q) — "+
				"it should be a one-line pointer to docs/rationale.md instead", span.name, span.needle)
		}
	}
}

// TestCLAUDEMdPointsAtRationaleDoc is AC1's link: every excision point in
// CLAUDE.md leaves behind a pointer a reader can follow, not just a silent
// gap. Loosely matched (the literal path substring), so the exact anchor
// wording at each site is an implementation detail this test does not pin.
func TestCLAUDEMdPointsAtRationaleDoc(t *testing.T) {
	body, err := os.ReadFile(repoRoot + "/CLAUDE.md")
	if err != nil {
		t.Fatalf("read CLAUDE.md: %v", err)
	}
	if !strings.Contains(string(body), "docs/rationale.md") {
		t.Errorf("CLAUDE.md never mentions docs/rationale.md — the narrative excisions leave no pointer behind")
	}
}
