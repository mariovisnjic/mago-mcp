package tools

import (
	"strings"
	"testing"
)

// TestMutationRecordDescriptionStatesWhatARunIs is criterion 5: for most agents
// the schema is the only documentation they will read, so mutation_record's
// description has to say what a mutation run IS, when to record one, what each
// verdict means, and that mago runs nothing. It is an in-package assertion for
// the same reason findingListDescription's and taskReadDescription's are:
// black-box, a description that never mentions a fact and a description that
// does not exist are indistinguishable, so the guard has to read the function.
func TestMutationRecordDescriptionStatesWhatARunIs(t *testing.T) {
	desc := strings.ToLower(mutationRecordDescription())

	if !strings.Contains(desc, "mutation") {
		t.Errorf("mutation_record's description never says what a mutation run is: %q", desc)
	}

	// Every verdict the vocabulary defines, so a recorder knows which to pick —
	// especially the three that are easy to conflate (a run that timed out or was
	// never run is not a survivor; a proven-equivalent mutant is not one either).
	for _, v := range []string{"caught", "survived", "equivalent", "timed-out", "not-run"} {
		if !strings.Contains(desc, v) {
			t.Errorf("mutation_record's description never names the %q verdict: %q\n"+
				"criterion 5: the schema is the only documentation, so each verdict has to be stated or a "+
				"recorder guesses and the vocabulary stops meaning anything", v, desc)
		}
	}

	// mago runs nothing — the brief's hard constraint. It records an observed
	// verdict the way verify records observed evidence; it never executes a test.
	if !mutationDescHasAny(desc, "runs nothing", "does not run", "never runs", "runs no ", "executes nothing", "mago does not") {
		t.Errorf("mutation_record's description never says mago runs nothing: %q\n"+
			"the brief's constraint: mago records what the agent observed, it does not run mutations", desc)
	}

	// When to record one.
	if !mutationDescHasAny(desc, "record one", "when a", "when you", "after") {
		t.Errorf("mutation_record's description never says WHEN to record a run: %q — criterion 5 asks for "+
			"what a run is AND when to record it", desc)
	}
}

// mutationDescHasAny reports whether s contains any of subs — the description
// can word a fact several ways, so the assertions pin the fact, not a phrasing.
func mutationDescHasAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
