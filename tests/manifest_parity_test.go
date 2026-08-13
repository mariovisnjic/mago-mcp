package tests

import (
	"sort"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file closes the two guard gaps task 83 shipped with (its addendum's T3),
// which task 84 is the first task in a position to trip:
//
//  1. BYTES-VS-CHARACTERS is discriminated at only 4 of 12 sites. manifest.go
//     counts sizes as LENGTH(CAST(col AS BLOB)) precisely because SQLite's
//     LENGTH() over TEXT counts CHARACTERS, and the file's own header says so.
//     The code is correct at all twelve sites; only the guard is missing —
//     task 83's coverage seat mutated all eight remaining
//     LENGTH(CAST(col AS BLOB)) → LENGTH(col) SIMULTANEOUSLY and the whole
//     suite stayed green. Five of the *_bytes names (evidence_bytes,
//     residual_bytes, declared_bytes, name_status_bytes, notes_bytes) have no
//     discrimination anywhere.
//  2. MANIFEST COLUMN PARITY is unguarded across 8 struct pairs. Adding a
//     column means four coordinated edits — verbatim struct, verbatim reader,
//     manifest struct, manifest reader — and nothing notices if the manifest
//     omits it. Task 84 adds the ninth pair.
//
// Both close with ONE fixture: a multibyte twin of the existing suite's shapes,
// with an em-dash in EVERY body. It cannot be done by editing
// bounded_reads_test.go's headMovedRounds — :734 and :737 are exact string
// equality on "drift pass at head 2" / "suite green at head 2", so those bodies
// cannot gain a character without editing the matching assertion.
//
// The fixture's own discriminating property is asserted, not assumed
// (assertEveryBodyIsMultibyte). Task 83's central finding was a fixture that was
// degenerate for the property its test was named after — a test that could not
// detect the removal of the very predicate it was named for. An all-ASCII body
// here makes its byte assertion pass whether the cast is there or not.

// emDash is one 3-byte rune. Its presence in a body is the whole discriminating
// power of this fixture: len(s) != len([]rune(s)) only when a body has one.
const emDash = "—"

// bodyKeys is the verbatim body column(s) each history's manifest projection
// replaces with a <body>_bytes count. It is the parity test's subtrahend and the
// byte test's table, stated once.
//
// A projection that omits some OTHER column has to be added here, and that edit
// is the point: it is the moment an author notices the manifest and verbatim
// shapes diverged.
var bodyKeys = map[string][]string{
	"stage_log":             {"evidence"},
	"drift_checks":          {"report"},
	"verify_runs":           {"evidence", "residual"},
	"review_scopes":         {"declared", "name_status", "delta", "delta_name_status"},
	"review_reports":        {"report"},
	"review_decisions":      {"notes"},
	"review_consolidations": {"report"},
	"brief_addenda":         {"text"},
	"findings":              {"narrative"},
	"mutation_runs":         {"evidence"},
}

// multibyteSections is every section this file reads, in a stable order.
var multibyteSections = []string{
	"stage_log", "drift_checks", "verify_runs", "review_scopes",
	"review_reports", "review_decisions", "review_consolidations", "findings",
	"mutation_runs",
}

// multibyteEverything drives one task through the whole protocol with an em-dash
// in EVERY recorded body: each task_advance evidence, the drift report, the
// verify evidence AND residual, the review_scope numstat (declared) AND
// name_status, each checker report, the consolidation, the close notes, the
// brief, one brief addendum, and the finding narrative. That reaches all ten SQL
// byte-count sites in manifest.go plus both Go ones plus task 84's new one.
//
// An em-dash inside a numstat FILENAME is accepted by review_scope — the path is
// tab-delimited and only its extension is classified (store.DeriveScope) — which
// is what makes declared_bytes and name_status_bytes reachable at all. All three
// checkers report so the round closes whatever roster the declaration derives;
// extra reports outside the roster are allowed, and they land BEFORE the
// consolidation so none of them voids it.
func multibyteEverything(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	callEnvelope(t, cs, "task_amend_brief", map[string]any{
		"task_id": id, "text": "addendum " + emDash + " part 2 arrived after task_create"})
	startLane(t, cs, id)
	for _, stage := range []struct{ to, evidence string }{
		{"design", "investigation " + emDash + " root cause at internal/store/manifest.go:56"},
		{"red", "FAIL: TestManifestBytesAreBytes " + emDash + " undefined: FindingManifest"},
		{"green", "ok " + emDash + " github.com/mariovisnjic/mago-mcp/tests 0.4s"},
	} {
		env := callEnvelope(t, cs, "task_advance", map[string]any{
			"task_id": id, "to_stage": stage.to, "evidence": stage.evidence})
		if env["ok"] != true {
			t.Fatalf("task_advance to %s not ok: %v", stage.to, env)
		}
	}

	if env := callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": id, "verdict": "pass",
		"report": "no drift " + emDash + " every criterion is covered by a named test"}); env["ok"] != true {
		t.Fatalf("drift_check not ok: %v", env)
	}

	// The em-dash lives inside the declared PATH, so all four scope bodies are
	// multibyte and every byte count is reachable. This is a round-1 scope, so
	// the delta declarations are stored verbatim for audit but ignored by the
	// classification — the cumulative alone derives the (leaf) roster.
	path := "internal/store/em" + emDash + "dash.go"
	if env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": id, "numstat": "12\t0\t" + path, "name_status": "A\t" + path,
		"delta_numstat": "12\t0\t" + path, "delta_name_status": "A\t" + path}); env["ok"] != true {
		t.Fatalf("review_scope not ok: %v", env)
	}

	for _, c := range []string{"security", "validity", "coverage", "refuter"} {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": c, "verdict": "pass",
			"report": c + " read the diff " + emDash + " no finding survives the false-positive screen"})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", c, env)
		}
	}
	if env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "ship",
		"report": "consolidated " + emDash + " unanimous pass, nothing to triage"}); env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
	if env := callEnvelope(t, cs, "verify", map[string]any{
		"task_id": id, "tier": "static",
		"evidence": "go test ./... " + emDash + " ok, 0 failures",
		"residual": "not observed " + emDash + " the dashboard was never opened in a browser",
		"verdict":  "pass"}); env["ok"] != true {
		t.Fatalf("verify not ok: %v", env)
	}
	if env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "ship",
		"notes": "shipped " + emDash + " one note carried forward as a findings row"}); env["ok"] != true {
		t.Fatalf("review_close not ok: %v", env)
	}

	openFinding(t, cs, id, "carried note with a multibyte narrative", map[string]any{
		"round":     1,
		"seat":      "consolidator",
		"class":     "latent-note",
		"narrative": "the residual names an owner action " + emDash + " then the next phase cannot find it",
	})

	// One mutation run with an em-dash in the evidence body — the tenth byte-count
	// pair, so the parity, multibyte and assertEveryBodyIsMultibyte assertions
	// inherit mutation_runs the same way they inherited findings. Recorded after
	// the ship: RecordMutationRun takes a task in any status.
	if env := callEnvelope(t, cs, "mutation_record", map[string]any{
		"task_id":  id,
		"round":    1,
		"mutant":   "M" + emDash + "1",
		"location": "internal/store/manifest.go:379",
		"edit":     "swapped LENGTH(CAST(col AS BLOB)) " + emDash + " for LENGTH(col)",
		"verdict":  "survived",
		"evidence": "go test ./... " + emDash + " still green, so the byte-count site is unguarded",
	}); env["ok"] != true {
		t.Fatalf("mutation_record not ok: %v", env)
	}
}

// pickReads returns the (verbatim, manifest) pair a section's rows come from.
// brief_addenda needs its own pair: asked for ALONGSIDE the brief it degrades to
// its manifest projection at every level (task_read.go:246), so the verbatim
// text only exists in a read that did not also ask for the brief.
func pickReads(sect string, full, man, fullAddenda, manAddenda map[string]any) (map[string]any, map[string]any) {
	if sect == "brief_addenda" {
		return fullAddenda, manAddenda
	}
	return full, man
}

// assertEveryBodyIsMultibyte is the fixture's own discriminating property. Over
// pure ASCII, SQLite's LENGTH(col) equals LENGTH(CAST(col AS BLOB)) and Go's
// len(s) equals len([]rune(s)) — so every byte assertion in this file would pass
// against a character count too, and the guard would be vacuous. This fatals
// rather than errors: a degenerate fixture makes the whole file meaningless, and
// task 83's TestTaskReadReportsNeedHeadNotJustRound is the precedent for
// asserting it instead of trusting it.
func assertEveryBodyIsMultibyte(t *testing.T, full, fullAddenda map[string]any) {
	t.Helper()
	brief, ok := full["brief"].(string)
	if !ok {
		t.Fatalf("full brief = %v, want the composed brief", full["brief"])
	}
	if len(brief) == len([]rune(brief)) {
		t.Fatalf("the fixture's brief is pure ASCII (%d bytes, %d runes) — brief_bytes would then be "+
			"indistinguishable from a character count and the assertion below is vacuous", len(brief), len([]rune(brief)))
	}
	for _, sect := range append(append([]string{}, multibyteSections...), "brief_addenda") {
		fullEnv, _ := pickReads(sect, full, nil, fullAddenda, nil)
		rows := rowsOf(t, fullEnv, sect)
		if len(rows) == 0 {
			t.Fatalf("the fixture recorded no %s rows — every section has to have one, or its byte-count site "+
				"goes unguarded exactly the way T3 describes", sect)
		}
		for i, row := range rows {
			for _, body := range bodyKeys[sect] {
				s, ok := row[body].(string)
				if !ok {
					t.Fatalf("full %s[%d].%s = %v, want a string body", sect, i, body, row[body])
				}
				if len(s) == len([]rune(s)) {
					t.Fatalf("the fixture's %s[%d].%s is pure ASCII (%q: %d bytes, %d runes). Over ASCII "+
						"LENGTH(col) == LENGTH(CAST(col AS BLOB)), so this body cannot tell a byte count from a "+
						"character count and its site stays unguarded — put an em-dash in EVERY body",
						sect, i, body, s, len(s), len([]rune(s)))
				}
			}
		}
	}
}

// TestManifestBytesAreBytesNotCharacters is T3's half A. Eight of the twelve
// byte-count sites have no discrimination today, so mutating
// LENGTH(CAST(col AS BLOB)) → LENGTH(col) at all eight leaves the suite green.
// The assertion shape is bounded_reads_test.go:1038-1041's, unchanged — the new
// thing is only the fixture, which is multibyte in every body instead of one.
func TestManifestBytesAreBytesNotCharacters(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{
		"subject": "multibyte twin", "brief": "the ask " + emDash + " in full."})
	multibyteEverything(t, cs, 1)

	sections := append(append([]string{}, multibyteSections...), "brief")
	full := readWithSections(t, cs, 1, "full", sections...)
	man := readWithSections(t, cs, 1, "manifest", sections...)
	fullAddenda := readWithSections(t, cs, 1, "full", "brief_addenda")
	manAddenda := readWithSections(t, cs, 1, "manifest", "brief_addenda")

	assertEveryBodyIsMultibyte(t, full, fullAddenda)

	type site struct{ sect, body string }
	sites := []site{}
	for _, sect := range append(append([]string{}, multibyteSections...), "brief_addenda") {
		for _, body := range bodyKeys[sect] {
			sites = append(sites, site{sect, body})
		}
	}
	for _, s := range sites {
		fullEnv, manEnv := pickReads(s.sect, full, man, fullAddenda, manAddenda)
		fullRows := rowsOf(t, fullEnv, s.sect)
		manRows := rowsOf(t, manEnv, s.sect)
		if len(fullRows) != len(manRows) {
			t.Fatalf("manifest %s = %d rows, full = %d: manifest omits BODIES, not rows", s.sect, len(manRows), len(fullRows))
		}
		for i := range fullRows {
			body, ok := fullRows[i][s.body].(string)
			if !ok {
				t.Fatalf("full %s[%d].%s = %v, want a string body", s.sect, i, s.body, fullRows[i][s.body])
			}
			if v, present := manRows[i][s.body]; present {
				t.Errorf("manifest %s[%d] still carries %q = %q — the body KEY must be absent, or a manifest "+
					"row cannot be told from a genuinely empty body", s.sect, i, s.body, v)
			}
			count := s.body + "_bytes"
			if got := num(t, manRows[i], count); int(got) != len(body) {
				t.Errorf("manifest %s[%d].%s = %v, want %d — the BYTE length of %q, which is %d characters. "+
					"SQLite's LENGTH() over TEXT counts characters; the count has to be "+
					"LENGTH(CAST(col AS BLOB)) (manifest.go's own header says so)",
					s.sect, i, count, got, len(body), body, len([]rune(body)))
			}
		}
	}

	// The brief is the Go-side site, len() rather than SQL.
	brief, _ := full["brief"].(string)
	if got := num(t, man, "brief_bytes"); int(got) != len(brief) {
		t.Errorf("manifest brief_bytes = %v, want %d (the byte length, not the %d characters)",
			got, len(brief), len([]rune(brief)))
	}
}

// TestManifestRowKeysMatchVerbatimMinusBodies is T3's half B: column parity
// across every verbatim/manifest struct pair, asserted BLACK-BOX over the JSON
// rather than by reflection over the structs — what a caller can see is the
// contract, and a reflective test would pass while the readers disagreed with
// the structs. Adding a column takes four coordinated edits (verbatim struct,
// verbatim reader, manifest struct, manifest reader); today nothing notices when
// the manifest omits it, and task 84 makes it nine pairs.
//
// The rule: keys(manifestRow) == keys(verbatimRow) − bodyKeys + <body>_bytes,
// with `operative` ignored on both sides — it is a read-path annotation whose
// placement per detail level is A4's business (pinned by
// TestTaskReadFlagPlacementPerDetailLevel), not a column.
func TestManifestRowKeysMatchVerbatimMinusBodies(t *testing.T) {
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{
		"subject": "multibyte twin", "brief": "the ask " + emDash + " in full."})
	multibyteEverything(t, cs, 1)

	sections := append(append([]string{}, multibyteSections...), "brief")
	full := readWithSections(t, cs, 1, "full", sections...)
	man := readWithSections(t, cs, 1, "manifest", sections...)
	fullAddenda := readWithSections(t, cs, 1, "full", "brief_addenda")
	manAddenda := readWithSections(t, cs, 1, "manifest", "brief_addenda")

	assertEveryBodyIsMultibyte(t, full, fullAddenda)

	for _, sect := range append(append([]string{}, multibyteSections...), "brief_addenda") {
		fullEnv, manEnv := pickReads(sect, full, man, fullAddenda, manAddenda)
		fullRows := rowsOf(t, fullEnv, sect)
		manRows := rowsOf(t, manEnv, sect)
		if len(fullRows) != len(manRows) {
			t.Fatalf("manifest %s = %d rows, full = %d", sect, len(manRows), len(fullRows))
		}
		for i := range fullRows {
			want := map[string]bool{}
			for k := range fullRows[i] {
				want[k] = true
			}
			for _, body := range bodyKeys[sect] {
				if !want[body] {
					t.Fatalf("full %s[%d] carries no %q key (keys: %v) — bodyKeys names a column this section "+
						"does not have", sect, i, body, keysOf(fullRows[i]))
				}
				delete(want, body)
				want[body+"_bytes"] = true
			}
			delete(want, "operative")

			got := map[string]bool{}
			for k := range manRows[i] {
				got[k] = true
			}
			delete(got, "operative")

			if missing := diffKeys(want, got); len(missing) > 0 {
				t.Errorf("manifest %s[%d] is MISSING %v (has %v). A column added to the verbatim shape needs "+
					"four coordinated edits — verbatim struct, verbatim reader, manifest struct, manifest "+
					"reader — and a manifest that silently drops one hands a manifest-first reader a shape the "+
					"task does not have", sect, i, missing, sortedKeys(got))
			}
			if extra := diffKeys(got, want); len(extra) > 0 {
				t.Errorf("manifest %s[%d] carries EXTRA %v (verbatim has %v). The manifest is the verbatim shape "+
					"minus its bodies plus their byte counts — an extra key means the two readers disagree, and "+
					"the manifest is the one no other test reads", sect, i, extra, sortedKeys(want))
			}
		}
	}
}

// diffKeys lists the keys in a that are not in b, sorted.
func diffKeys(a, b map[string]bool) []string {
	out := []string{}
	for k := range a {
		if !b[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// sortedKeys lists a key set, sorted — for the failure messages above.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
