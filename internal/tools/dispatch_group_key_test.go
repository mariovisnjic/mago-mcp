package tools

import "testing"

// Round 2, required item 4: the `#` clause of dispatchGroupKey must be
// TAIL-ANCHORED and DIGIT-REQUIRED, mirroring the `-r` clause beside it.
//
// Today the two clauses disagree. `-r` strips only a trailing marker whose
// suffix is all digits, which is what keeps "tdd-red" whole. `#` strips at the
// FIRST occurrence unconditionally, so any label merely containing a '#'
// collapses to whatever precedes it — and the doc comment above the function
// states the opposite as a safety property ("a marker anywhere but the tail is
// left alone", "fails in the direction that cannot mislead").
//
// The consequence is not cosmetic and is why the comment, not the code, was
// ruled the true statement: `review#security` and `review#validity` both fold to
// `review`, which is VERBATIM the seat-collapsing failure the colon-prefix rule
// was withdrawn for in Addendum 1. The rule is judged on its operative contract,
// not on how often live data happens to exercise it.
//
// This is a unit table rather than a server round-trip because the fold rule is
// a pure function and every case below is one input to it. The missing NON-FOLD
// twins are the point: the `-r` half has had one since round 1
// ("revise-r3-tests"), the `#` half has had only fold fixtures, which is exactly
// why no test could tell the shipped rule from the documented one.
func TestDispatchGroupKeyRoundMarkerRulesAreSymmetric(t *testing.T) {
	cases := []struct {
		label string
		want  string
		why   string
	}{
		// --- folds: a trailing marker, in each dialect. Unchanged behaviour.
		{"review:security#3", "review:security",
			"a trailing #<digits> is a round marker in task 139's dialect"},
		{"consolidator#4", "consolidator",
			"the non-colon labels carry the same dialect"},
		{"review:coverage-r2", "review:coverage",
			"task 92's dialect, the clause this one must mirror"},
		{"fix-r3", "fix", "same"},

		// --- non-folds, the -r half. Already pinned; here as the symmetry baseline.
		{"tdd-red", "tdd-red",
			"the -r clause requires DIGITS, which is what keeps a hyphenated name whole"},
		{"revise-r3-tests", "revise-r3-tests",
			"a marker that is not in trailing position is left alone"},

		// --- non-folds, the # half. THE MISSING TWINS.
		{"review#security", "review#security",
			"a '#' that is not a trailing round marker must not fold. Folding here yields `review`, " +
				"collapsing every review seat into one bucket — the exact failure Addendum 1 withdrew the " +
				"colon-prefix rule to avoid"},
		{"review:security#3-followup", "review:security#3-followup",
			"the marker is mid-label, not the tail — the doc comment's stated safety property"},
		{"seat#abc", "seat#abc",
			"no digits after the '#', so it is not a round marker — the same bar the -r clause applies"},
		{"seat#", "seat#",
			"a bare '#' with nothing after it is not a marker; allDigits(\"\") is false"},
		{"a#1#2", "a#1",
			"tail-anchored means the LAST marker is the one stripped, exactly as LastIndex does for -r"},

		// --- untouched labels, and the degenerate fold.
		{"investigate", "investigate", "no marker of either dialect"},
		{"review:security", "review:security", "no marker"},
		{"#2", unlabeledDispatchGroup,
			"a label that is nothing but a marker folds to nothing, and nothing is named"},
	}

	for _, c := range cases {
		if got := dispatchGroupKey(c.label); got != c.want {
			t.Errorf("dispatchGroupKey(%q) = %q, want %q\n    %s", c.label, got, c.want, c.why)
		}
	}
}
