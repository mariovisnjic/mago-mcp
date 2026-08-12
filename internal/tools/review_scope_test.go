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
