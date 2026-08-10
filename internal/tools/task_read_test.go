package tools

import (
	"encoding/json"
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
