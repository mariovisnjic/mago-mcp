package tools

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// TestTaskReadDescriptionTracksReadSections pins that the section names an agent
// reads are DERIVED from readSections, not retyped beside it. taskReadSchema
// already derives the item enum from that list, so a section added for a later
// task (84's findings records are next) reaches the SCHEMA and, when the prose is
// hand-written, never reaches the DESCRIPTION — and the description is the only
// place a caller learns the name exists. The second case below is that task,
// simulated: black-box the two surfaces are indistinguishable, so this has to be
// an in-package test.
func TestTaskReadDescriptionTracksReadSections(t *testing.T) {
	t.Run("every section in the list", func(t *testing.T) {
		desc := taskReadDescription()
		for _, s := range readSections {
			if !strings.Contains(desc, s) {
				t.Errorf("task_read's description never names the %q section: %q", s, desc)
			}
		}
	})

	t.Run("a section a later task adds", func(t *testing.T) {
		saved := readSections
		readSections = append(append([]string{}, saved...), "findings")
		t.Cleanup(func() { readSections = saved })

		if desc := taskReadDescription(); !strings.Contains(desc, "findings") {
			t.Errorf("a section added to readSections did not reach the description: %q\n"+
				"the nine names are hand-written prose, so the next author edits the list, sees the "+
				"schema pick it up, and ships a section no description mentions", desc)
		}
		schema, err := json.Marshal(taskReadSchema())
		if err != nil {
			t.Fatalf("marshal task_read input schema: %v", err)
		}
		if !strings.Contains(string(schema), `"findings"`) {
			t.Errorf("the schema's item enum did not pick the added section up either: %s", schema)
		}
	})
}

// TestFindingsIsSelectableButNotDefault closes the half the test above leaves
// open, which is task 83's T1 trap in full. readSections drives FOUR surfaces,
// and only three of them are asserted up there: the schema's item enum, the
// description prose, and — the one nothing guards — wantedSections' default
// selection loop, `want[s] = !askedForByName[s]` (:165). So adding "findings" to
// the list makes the section selectable AND documented AND part of every default
// task_read, on the task whose whole purpose was shrinking that payload.
//
// The design decided against the default on a measurement: a findings section is
// +7.0% of a default read, but the SAME default governs detail=manifest, where
// it is +7,075 B on 5,183 B — a 137% increase in the section payload, and the
// manifest read is task 83's entire deliverable. Criterion 2's high-value query
// is cross-task anyway, which task_read cannot answer at any price.
//
// This is the in-package half: black-box, "absent from the default" and "the
// section does not exist yet" look identical, so the guard has to name the map.
func TestFindingsIsSelectableButNotDefault(t *testing.T) {
	if !slices.Contains(readSections, "findings") {
		t.Fatalf("readSections does not carry \"findings\": %v — a selectable section is one entry here, and "+
			"this list single-sources the item enum, the description and the default selection", readSections)
	}
	if !askedForByName["findings"] {
		t.Errorf("askedForByName does not carry \"findings\": %v\n"+
			"adding to readSections ALONE puts the section in every default read (wantedSections' "+
			"`want[s] = !askedForByName[s]` loop). brief_addenda is the precedent — for a different reason "+
			"(duplication, not size), which is why the map's doc comment has to state the general rule with "+
			"both reasons named, or its stated justification stops covering its contents", askedForByName)
	}

	if omitted := wantedSections(nil); omitted["findings"] {
		t.Errorf("wantedSections(nil) selects findings — the DEFAULT read must not carry the history. " +
			"Measured: +7,075 B on the 5,183 B manifest read, a 137%% increase, paid by every caller on every " +
			"task forever")
	}
	// Every other section stays in the default: this decision takes the asked-for-by-name
	// sections out (brief_addenda for duplication, findings and mutation_runs for size),
	// it does not change the rule for the rest.
	for _, s := range readSections {
		want := s != "brief_addenda" && s != "findings" && s != "mutation_runs"
		if got := wantedSections(nil)[s]; got != want {
			t.Errorf("wantedSections(nil)[%q] = %v, want %v", s, got, want)
		}
	}
	// And asked for by name it is selected — a section a caller must name is
	// still a section it can get.
	if named := wantedSections([]string{"findings"}); !named["findings"] {
		t.Errorf("wantedSections([findings]) does not select it: %v", named)
	}
}

// The two tests above (TestTaskReadDescriptionTracksReadSections,
// TestFindingsIsSelectableButNotDefault) are UNMODIFIED by task 163 — that is
// the whole selling point of deriving readSections/askedForByName FROM
// sectionRegistry instead of retiring them: both tests mutate/read
// readSections and askedForByName as plain package-level vars, and the
// derived vars this task introduces are still plain vars of the identical
// type, just computed once from the registry rather than hand-typed. Re-run
// unmodified, they keep asserting the same four-surface single-source
// property (schema enum, description prose, wantedSections' default
// selection, and now the registry itself).
//
// The two tests below are NEW: they pin that readSections/askedForByName are
// actually DERIVED, not merely "still present and correct by coincidence" —
// a hand-written readSections that happened to list the same 12 names in the
// same order as sectionRegistry would pass every test above while silently
// reintroducing the second-list-that-can-drift task 163 exists to remove.
//
// RED: sectionNames does not exist yet — compile failure.

// TestReadSectionsIsDerivedFromRegistry pins readSections = sectionNames(sectionRegistry).
func TestReadSectionsIsDerivedFromRegistry(t *testing.T) {
	if got := sectionNames(sectionRegistry); !slices.Equal(got, readSections) {
		t.Errorf("sectionNames(sectionRegistry) = %v\nreadSections          = %v\n"+
			"want them equal — readSections must be DERIVED from the registry, not a second "+
			"hand-kept list that can drift from it", got, readSections)
	}
}

// TestAskedForByNameIsDerivedFromRegistry pins the other half: every entry's
// askedForByName membership is the negation of its own sectionRegistry.defaultOn,
// not a separately hand-kept map.
func TestAskedForByNameIsDerivedFromRegistry(t *testing.T) {
	if len(askedForByName) != 3 {
		// brief_addenda, findings, mutation_runs — task_read.go:69's current three.
		// A registry-driven askedForByName must not silently grow or shrink this set.
		t.Errorf("askedForByName has %d entries, want 3: %v", len(askedForByName), askedForByName)
	}
	for _, spec := range sectionRegistry {
		want := !spec.defaultOn
		if got := askedForByName[spec.name]; got != want {
			t.Errorf("askedForByName[%q] = %v, want %v (derived from sectionRegistry[%q].defaultOn = %v)",
				spec.name, got, want, spec.name, spec.defaultOn)
		}
	}
}
