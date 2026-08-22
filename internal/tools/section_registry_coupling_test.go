package tools

import (
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// Task 163's design evidence flagged two of task_read's twelve sections as
// NOT parallel in shape to the rest, and therefore the two places a registry
// that assumed uniformity could silently break behavior no test currently
// pins directly (today it is only reachable by reading the inline code):
//
//  1. brief_addenda (task_read.go:335-365) degrades to its manifest
//     projection whenever `brief` is ALSO requested, even at a non-manifest
//     detail level (`if manifest || want["brief"]`, :342) — a section whose
//     shape depends on a SIBLING section's wantedness, not just its own.
//  2. review_reports and review_decisions (task_read.go:459-482) do not each
//     issue their own store call — they slice `anchors.VerbatimReports` /
//     `anchors.VerbatimDecisions`, fetched ONCE by h.store.ReadAnchors under
//     a single `bodies` flag computed from `want["review_reports"] ||
//     want["review_decisions"]` BEFORE either section runs (anchors.go:50-54
//     names exactly why: two separate observations of review_decisions is
//     the concurrency defect the struct exists to close). A registry entry
//     whose closure went back to the store itself instead of reading
//     rc.anchors would reintroduce it.
//
// Both tests build a readCtx directly rather than going through the full
// h.readTask/wantedSections path, so they pin the COUPLING MECHANISM itself
// (readCtx.wantBrief; closures reading rc.anchors rather than calling the
// store) and not just an end-to-end outcome a differently-broken
// implementation could still happen to reproduce.

// TestBriefAddendaBuildReceivesWantBrief: the brief_addenda entry's build
// closure must degrade (and declare why in its issue string) exactly when
// readCtx.wantBrief is true — regardless of `manifest` — and must NOT degrade
// when it is false. This is the design's readCtx.wantBrief field earning its
// keep: a registry entry that only consulted its OWN name's wantedness has no
// way to see that `brief` was requested too.
func TestBriefAddendaBuildReceivesWantBrief(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	if _, err := h.store.CreateTask(ctx, "coupling fixture", "original brief", "", "", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	if _, _, err := h.store.AmendBrief(ctx, 1, "addendum one"); err != nil {
		t.Fatalf("amend brief: %v", err)
	}

	spec := findSectionSpec(t, "brief_addenda")

	// brief NOT also requested, detail=full (manifest=false): the verbatim
	// reader, no degrade — shipping the text once is not a duplication.
	rc := readCtx{h: h, ctx: ctx, id: 1, manifest: false, wantBrief: false}
	value, issue, err := spec.build(rc)
	if err != nil {
		t.Fatalf("build (wantBrief=false): %v", err)
	}
	if issue != "" {
		t.Errorf("wantBrief=false: issue = %q, want no degrade declaration", issue)
	}
	rows, ok := value.([]store.BriefAddendum)
	if !ok || len(rows) != 1 || rows[0].Text != "addendum one" {
		t.Errorf("wantBrief=false: value = %#v (%T), want one verbatim store.BriefAddendum with Text %q",
			value, value, "addendum one")
	}

	// brief ALSO requested, STILL detail=full (manifest stays false): must
	// degrade anyway — task_read.go:342's `if manifest || want["brief"]`, the
	// exact clause that makes this section's shape depend on a sibling's
	// wantedness rather than its own.
	rc.wantBrief = true
	value, issue, err = spec.build(rc)
	if err != nil {
		t.Fatalf("build (wantBrief=true): %v", err)
	}
	if issue == "" {
		t.Errorf("wantBrief=true: issue is empty, want the degrade declaration " +
			"(\"the composed brief already carries every addendum's text verbatim\")")
	}
	if _, ok := value.([]store.BriefAddendumManifest); !ok {
		t.Errorf("wantBrief=true: value = %#v (%T), want []store.BriefAddendumManifest — "+
			"the readCtx.wantBrief coupling must reach this closure even though manifest=false", value, value)
	}
}

// TestReviewReportsAndDecisionsReadFromSharedAnchors: neither the
// review_reports nor the review_decisions build closure may issue its own
// store call — both must read straight off rc.anchors.VerbatimReports /
// rc.anchors.VerbatimDecisions, the single pre-fetch h.store.ReadAnchors
// already performs.
//
// Proven WITHOUT ever creating task_id=999 in the store: rc.anchors carries
// hand-written literal fixture rows, not rows that came from a real read. A
// closure that (wrongly) went back to h.store for task 999 would find
// nothing — ErrNotFound, or an empty slice — and diverge from the fixture
// below; a closure that reads rc.anchors as designed returns it byte for
// byte. operativeOnly is false (detail=full) so review_reports' freshness
// mask (roundAtHead) does not filter the fixture row out regardless of
// whether its Round/StageLogID happen to match rc.round/rc.head — apply()
// keeps every row at full/manifest, flagging rather than dropping.
func TestReviewReportsAndDecisionsReadFromSharedAnchors(t *testing.T) {
	h, ctx := newRepoHandlers(t)

	fixtureReports := []store.ReviewReport{
		{Round: 1, Checker: "security", Verdict: "pass", Report: "sentinel-report", StageLogID: 7},
	}
	fixtureDecisions := []store.ReviewDecision{
		{Round: 1, Decision: "ship", Notes: "sentinel-decision", StageLogID: 7},
	}
	rc := readCtx{
		h: h, ctx: ctx, id: 999, manifest: false, operativeOnly: false,
		head: 7, round: 1, opRound: 1,
		anchors: store.TaskAnchors{VerbatimReports: fixtureReports, VerbatimDecisions: fixtureDecisions},
	}

	reportsSpec := findSectionSpec(t, "review_reports")
	value, _, err := reportsSpec.build(rc)
	if err != nil {
		t.Fatalf("review_reports build: %v", err)
	}
	rows, ok := value.([]store.ReviewReport)
	if !ok || len(rows) != 1 || rows[0].Report != "sentinel-report" {
		t.Errorf("review_reports build(rc) = %#v (%T), want the literal fixture from rc.anchors.VerbatimReports — "+
			"a closure that instead re-queried the store for task_id=999 (which does not exist) would not see it",
			value, value)
	}

	decisionsSpec := findSectionSpec(t, "review_decisions")
	value, _, err = decisionsSpec.build(rc)
	if err != nil {
		t.Fatalf("review_decisions build: %v", err)
	}
	drows, ok := value.([]store.ReviewDecision)
	if !ok || len(drows) != 1 || drows[0].Notes != "sentinel-decision" {
		t.Errorf("review_decisions build(rc) = %#v (%T), want the literal fixture from rc.anchors.VerbatimDecisions",
			value, value)
	}
}
