package tools

import "testing"

// Task 163: readTask's twelve sections (brief, brief_addenda, stage_log,
// drift_checks, verify_runs, review_scopes, review_reports, review_decisions,
// premortems, review_consolidations, findings, mutation_runs) are, today,
// twelve near-identical `if want["X"] { if manifest {...} else {...} }`
// blocks spread across task_read.go:239-656 (11 top-level `if want[...]`
// gates, one of which — review_reports/review_decisions' combined gate at
// :459 — contains 4 more nested `if want[...]` checks). Task 163's design
// evidence proposes collapsing them into one `sectionRegistry []sectionSpec`
// table, iterated once by readTask instead of hand-dispatched block by block.
//
// findSectionSpec is the shared lookup every test in this file (and
// section_registry_coupling_test.go) uses to pull one entry out of the
// registry by name, the same way a real caller would never index it directly
// (order is significant for readSections/the schema's item enum/the
// description, but a TEST asking "does the X entry exist and behave right"
// should not care where in the slice it landed).
func findSectionSpec(t *testing.T, name string) sectionSpec {
	t.Helper()
	for _, spec := range sectionRegistry {
		if spec.name == name {
			return spec
		}
	}
	t.Fatalf("no sectionRegistry entry named %q", name)
	return sectionSpec{}
}

// TestSectionRegistryCoversEveryKnownSection names the 12 sections BY HAND —
// off the design evidence's own inventory of task_read.go's current blocks —
// rather than deriving the expectation from readSections itself, so a
// registry that silently drops or duplicates a section is caught even if
// readSections were (wrongly) built the same way. Order matters: it is what
// readSections/the schema's item enum/the description prose preserve.
//
// RED: sectionRegistry and sectionSpec do not exist yet on this branch —
// compile failure, which IS the correct red for a structural table that has
// not been introduced.
func TestSectionRegistryCoversEveryKnownSection(t *testing.T) {
	want := []string{
		"brief", "brief_addenda", "stage_log", "drift_checks", "verify_runs",
		"review_scopes", "review_reports", "review_decisions",
		"premortems", "review_consolidations", "findings", "mutation_runs",
	}
	if len(sectionRegistry) != len(want) {
		t.Fatalf("sectionRegistry has %d entries, want %d: %v", len(sectionRegistry), len(want), sectionRegistry)
	}
	for i, spec := range sectionRegistry {
		if spec.name != want[i] {
			t.Errorf("sectionRegistry[%d].name = %q, want %q — a section added later must append, not reorder, "+
				"since readSections/the schema enum/the description all preserve this order today", i, spec.name, want[i])
		}
	}
}

// TestSectionRegistryDefaultOnMatchesAskedForByName pins that each entry's
// defaultOn is the INVERSE of today's askedForByName set (brief_addenda for
// duplication, findings and mutation_runs for size — task_read.go:34-68) —
// not just "carries some flag", but the SPECIFIC three opt-in sections staying
// opt-in. A registry that got this backwards would put every section in the
// default read (task 83's whole point undone) or hide brief/stage_log/etc.
// behind an explicit `sections` ask.
func TestSectionRegistryDefaultOnMatchesAskedForByName(t *testing.T) {
	optIn := map[string]bool{"brief_addenda": true, "findings": true, "mutation_runs": true}
	for _, spec := range sectionRegistry {
		want := !optIn[spec.name]
		if spec.defaultOn != want {
			t.Errorf("sectionRegistry[%q].defaultOn = %v, want %v", spec.name, spec.defaultOn, want)
		}
	}
}

// TestSectionRegistryEveryEntryHasABuildFunc guards against an entry landing
// in the table with a nil build closure — a table row that type-checks but
// panics the first time a caller actually asks for that section, which
// go vet/the compiler cannot catch for a func field.
func TestSectionRegistryEveryEntryHasABuildFunc(t *testing.T) {
	for _, spec := range sectionRegistry {
		if spec.build == nil {
			t.Errorf("sectionRegistry[%q].build is nil", spec.name)
		}
	}
}
