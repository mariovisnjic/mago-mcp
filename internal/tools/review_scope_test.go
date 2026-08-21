package tools

import (
	"reflect"
	"strings"
	"testing"
)

// TestReviewScopeDescriptionWarnsUntrackedNarrowsRoster pins the FACT that the
// review_scope numstat surface warns a caller to stage untracked files before
// declaring the diff shape. The close protocol pastes `git diff --numstat` to
// declare the roster's input, but untracked (new) files are invisible to
// `git diff`, so an unstaged new file is omitted and the omission always makes
// the diff look smaller/less-new — the roster-narrowing direction. mago is
// git-blind and cannot detect it (crossCheckNameStatus can't: both the numstat
// and name_status pastes omit untracked files symmetrically, so they agree
// while both omit), so the warning is the only barrier and must live where a
// caller pasting the numstat will read it: the Numstat field's own jsonschema
// tag, which the SDK ships with the parameter.
//
// The assertion pins the FACT, not a phrasing — three independent has-any
// checks (the concept, a staging cue, a consequence cue) so alternate wording
// stays green while a missing fact reddens.
func TestReviewScopeDescriptionWarnsUntrackedNarrowsRoster(t *testing.T) {
	numstat, ok := reflect.TypeOf(reviewScopeInput{}).FieldByName("Numstat")
	if !ok {
		t.Fatalf("reviewScopeInput has no Numstat field — the tag this pins is gone")
	}
	tag := strings.ToLower(numstat.Tag.Get("jsonschema"))

	hasAny := func(fact string, cues ...string) {
		for _, c := range cues {
			if strings.Contains(tag, c) {
				return
			}
		}
		t.Errorf("review_scope's numstat jsonschema tag does not warn about %s (none of %v):\n%q\n"+
			"untracked files are invisible to `git diff`, so an unstaged new file is omitted from the "+
			"declared numstat and the omission narrows the derived roster — mago is git-blind and cannot "+
			"catch it, so the warning is the only barrier and must live where the caller pasting the numstat reads it",
			fact, cues, tag)
	}
	hasAny("the concept of untracked/new files", "untracked", "new file", "unstaged")
	hasAny("staging them first", "git add", "add -a", "stage")
	hasAny("the consequence (narrows the roster)", "narrow", "roster")
}

// TestReviewScopeDeltaNameStatusDescriptionNamesTheTier pins the FACT that the
// delta_name_status surface tells a caller the OPTIONAL TIER requires it
// (task 146 round 2, finding 272). The tier's proof of "no new files" lives
// entirely in this declaration — an A and an M are indistinguishable in
// numstat counts — so a caller that omits it silently forfeits the tier, and
// the one place that can say so before the forfeit is the field's own
// jsonschema tag. Same shape as the untracked-files pin above: three
// independent has-any checks so alternate wording stays green while a missing
// fact reddens.
func TestReviewScopeDeltaNameStatusDescriptionNamesTheTier(t *testing.T) {
	field, ok := reflect.TypeOf(reviewScopeInput{}).FieldByName("DeltaNameStatus")
	if !ok {
		t.Fatalf("reviewScopeInput has no DeltaNameStatus field — the tag this pins is gone")
	}
	tag := strings.ToLower(field.Tag.Get("jsonschema"))

	hasAny := func(fact string, cues ...string) {
		for _, c := range cues {
			if strings.Contains(tag, c) {
				return
			}
		}
		t.Errorf("review_scope's delta_name_status jsonschema tag does not state %s (none of %v):\n%q\n"+
			"the optional tier derives its \"no new files\" proof from this declaration alone, so a caller "+
			"that omits it forfeits the tier without being told — the field's own tag is the one surface "+
			"read before the forfeit", fact, cues, tag)
	}
	hasAny("the optional-tier concept", "optional tier", "tier", "optional seat")
	hasAny("that the tier requires this declaration", "require", "needs", "without it", "precondition")
	hasAny("the consequence of omitting it", "no tier", "everything required", "all seats required", "stays required", "forfeit")
}
