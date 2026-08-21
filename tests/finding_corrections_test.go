package tests

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 93 red stage: the correction appendix (design option b, recorded as the
// task's design evidence). finding_resolve's guard made a finding's close
// write-once (internal/store/findings.go:399-401) — which is right, and which
// left task 94's finding 12 with a wrong secondary figure ("~5 failures" vs the
// true 23 failing functions / 39 distinct sites) that is UNAMENDABLE: the
// correction exists in four other records (drift_checks 112, review_reports
// 324, review_consolidations 107, review_decisions 118) and none is reachable
// from the finding row. The gap is discoverability, not preservation.
//
// The design: a new append-only `finding_corrections` table and a
// `finding_correct(finding_id, text, author)` tool. A correction is a better
// account of an EXISTING close — never a re-close, never a route around
// ErrFindingClosed — and it rides on the finding's read surface as a
// `corrections` array [{seq, author, text, created_at}], VERBATIM at every
// projection, the treatment `resolution` already gets
// (internal/store/manifest.go:376). No gate consults a correction, ever: the
// 13 live triggers stay findings-blind.
//
// These tests are written before the implementation, per the workflow. The
// migration (0025_finding_corrections.sql — 0024 is task 114's) is green-stage
// work and deliberately not exercised here.

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// mustCorrectionTool fails with the missing SURFACE rather than a transport
// error while finding_correct does not exist — the mustTool pattern
// (findings_test.go:45), which is the shape of every red below until the tool
// lands.
func mustCorrectionTool(t *testing.T, cs *mcp.ClientSession) {
	t.Helper()
	byName := advertised(t, cs)
	if _, ok := byName["finding_correct"]; ok {
		return
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	t.Fatalf("the server advertises no \"finding_correct\" tool. Task 93's design is the correction "+
		"appendix: finding_correct(finding_id, text, author) appends one attributable correction to a "+
		"CLOSED finding — one close, later better accounts of it, neither destroying the other "+
		"(advertised: %v)", names)
}

// correctFinding calls finding_correct and returns the reply envelope, ok or
// not — the refusal cases assert on it too.
func correctFinding(t *testing.T, cs *mcp.ClientSession, args map[string]any) map[string]any {
	t.Helper()
	mustCorrectionTool(t, cs)
	return callEnvelope(t, cs, "finding_correct", args)
}

// closedFinding records one finding and resolves it with the given evidence,
// returning the finding id — the fixture every correction test starts from,
// because a correction is only recordable on a close.
func closedFinding(t *testing.T, cs *mcp.ClientSession, taskID float64, title, resolution string) float64 {
	t.Helper()
	id := openFinding(t, cs, taskID, title, nil)
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved", "resolution": resolution}); env["ok"] != true {
		t.Fatalf("finding_resolve(%q) not ok: %v", title, env)
	}
	return id
}

// correctionsOf reads a finding row's corrections array. The key must be
// PRESENT even when empty: the manifest-parity tests compare row key sets
// (manifest_parity_test.go:312-343), so a key that appears only on corrected
// rows would make two rows of one projection disagree about their shape.
func correctionsOf(t *testing.T, row map[string]any) []map[string]any {
	t.Helper()
	raw, present := row["corrections"]
	if !present {
		t.Fatalf("the finding row carries no `corrections` key at all (keys: %v) — the design attaches the "+
			"trail to BOTH projections as an always-present array ([] when none), the verbatim treatment "+
			"`resolution` already gets (internal/store/manifest.go:376)", keysOf(row))
	}
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("corrections = %T, want an array", raw)
	}
	out := make([]map[string]any, 0, len(list))
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("corrections[%d] = %T, want an object", i, item)
		}
		out = append(out, m)
	}
	return out
}

// rowByFindingID picks one finding row out of a list by its id.
func rowByFindingID(t *testing.T, rows []map[string]any, id float64) map[string]any {
	t.Helper()
	for _, row := range rows {
		if v, ok := row["id"].(float64); ok && v == id {
			return row
		}
	}
	t.Fatalf("no finding row with id %v among %d rows", id, len(rows))
	return nil
}

// canonJSON renders a decoded JSON value back to its canonical encoding
// (encoding/json sorts map keys), so two projections' corrections can be
// compared as one string each.
func canonJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// ---------------------------------------------------------------------------
// 0 — the advertised author vocabulary is the shared list, wherever it appears
// ---------------------------------------------------------------------------

// TestFindingCorrectAuthorSchemaNamesEverySeat is finding 74 (task 93 round 1,
// validity, required): the author FIELD's advertised schema text hand-enumerated
// seven seats while store.ValidFindingSeats has eight — the handler accepts
// `refuter` and the tool description lists it (both compose from the shared
// slice), but a schema-guided client reads the FIELD description, and the field
// said seven. A refuter-seat client either avoids the tool or mislabels its
// correction, and a mislabeled author on the append-only trail is falsified
// provenance nothing can amend — the exact class this tool exists to close.
//
// Pinned at the ADVERTISED schema — what a client actually receives — not at
// the struct tag, which is an implementation detail the fix may remove. The
// wanted seats are the slice ITERATED, never hand-listed: a hand-listed test
// is the same staleness class one file over, green until the ninth seat lands
// and then lying about it.
func TestFindingCorrectAuthorSchemaNamesEverySeat(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	byName := advertised(t, cs)
	tool, ok := byName["finding_correct"]
	if !ok {
		t.Fatalf("the server advertises no finding_correct tool")
	}
	props, _ := toolSchema(t, tool)["properties"].(map[string]any)
	author, _ := props["author"].(map[string]any)
	if author == nil {
		t.Fatalf("finding_correct's advertised schema has no `author` property (properties: %v) — the field this "+
			"test pins is gone", keysOf(props))
	}
	field := string(mustJSON(t, author))
	for _, seat := range store.ValidFindingSeats {
		if !strings.Contains(field, seat) {
			t.Errorf("finding_correct's advertised author-field schema does not name the %q seat:\n%s\n"+
				"store.ValidFindingSeats has %d members and the field-level text is the vocabulary a "+
				"schema-guided client reads — a seat missing HERE is a seat that cannot label its correction, "+
				"whatever the handler accepts. The field text has to be composed from the shared slice the way "+
				"the description and the refusal already are, not hand-enumerated beside them",
				seat, field, len(store.ValidFindingSeats))
		}
	}
}

// ---------------------------------------------------------------------------
// 1 — the append, and what it must not touch
// ---------------------------------------------------------------------------

// TestFindingCorrectAppendsWithoutTouchingTheClose is the design's core
// contract, both halves at once: corrections accumulate as ordered, attributed
// rows, AND the close they annotate survives byte-for-byte — status,
// resolution, resolved_by, resolved_at all untouched. Addendum criterion 1
// ("one close, one later correction, both attributable, neither destroying the
// other") is this test on finding 12's exact shape.
func TestFindingCorrectAppendsWithoutTouchingTheClose(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "raises the finding", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "the closing task", "brief": "the ask."})
	id := openFinding(t, cs, 1, "closed once, then twice better accounted", nil)

	const first = "closed by \"Own the goroutines\" — the ORIGINAL evidence"
	resolved := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved", "resolution": first, "resolved_by_task": 2})
	if resolved["ok"] != true {
		t.Fatalf("the close itself not ok: %v", resolved)
	}
	closedAt, _ := resolved["resolved_at"].(string)

	const c1 = "the secondary figure understates ~5x: 23 failing test functions / 39 distinct sites"
	const c2 = "and the 23/39 measurement was reproduced independently by a second seat"
	if env := correctFinding(t, cs, map[string]any{"finding_id": id, "author": "drift", "text": c1}); env["ok"] != true {
		t.Fatalf("finding_correct #1 not ok: %v", env)
	}
	if env := correctFinding(t, cs, map[string]any{"finding_id": id, "author": "coverage", "text": c2}); env["ok"] != true {
		t.Fatalf("finding_correct #2 not ok: %v", env)
	}

	_, rows := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved", "detail": "full"})
	if len(rows) != 1 {
		t.Fatalf("finding_list(status=resolved) = %d rows, want the one corrected row", len(rows))
	}
	row := rows[0]

	// The close, field by field. A correction that touches ANY of these is the
	// overwrite ErrFindingClosed exists to refuse, wearing a new tool's name.
	if got, _ := row["resolution"].(string); got != first {
		t.Errorf("resolution = %q, want the original %q verbatim — a correction APPENDS a better account; "+
			"the close's own evidence stays on the record untouched", got, first)
	}
	if got, _ := row["status"].(string); got != "resolved" {
		t.Errorf("status = %q, want resolved — a correction is not a state change", got)
	}
	if got := num(t, row, "resolved_by"); got != 2 {
		t.Errorf("resolved_by = %v, want task 2 — the close's attribution survives its corrections", got)
	}
	if got, _ := row["resolved_at"].(string); closedAt != "" && got != closedAt {
		t.Errorf("resolved_at = %q, want %q — the close's timestamp survives its corrections", got, closedAt)
	}

	// The trail: ordered by seq, each row attributed and timestamped.
	cors := correctionsOf(t, row)
	if len(cors) != 2 {
		t.Fatalf("corrections = %d rows, want 2 (got %v)", len(cors), cors)
	}
	for i, want := range []struct {
		seq          float64
		author, text string
	}{
		{1, "drift", c1},
		{2, "coverage", c2},
	} {
		if got := num(t, cors[i], "seq"); got != want.seq {
			t.Errorf("corrections[%d].seq = %v, want %v — the trail is ordered, and seq is the order", i, got, want.seq)
		}
		if got, _ := cors[i]["author"].(string); got != want.author {
			t.Errorf("corrections[%d].author = %q, want %q — a correction is ATTRIBUTABLE, that is half its point", i, got, want.author)
		}
		if got, _ := cors[i]["text"].(string); got != want.text {
			t.Errorf("corrections[%d].text = %q, want %q verbatim", i, got, want.text)
		}
		if got, _ := cors[i]["created_at"].(string); got == "" {
			t.Errorf("corrections[%d].created_at is empty — when it was said is part of the attribution", i)
		}
	}
}

// ---------------------------------------------------------------------------
// 2 — closed findings only
// ---------------------------------------------------------------------------

// TestFindingCorrectRefusesAnOpenFinding pins the terminality half of the
// design's semantics: "a corrected resolution is one close with a better
// account of itself" (addendum criterion 3). An open finding has no close to
// account for, so a correction on it is refused — and refused CLEANLY, leaving
// no row behind.
func TestFindingCorrectRefusesAnOpenFinding(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	id := openFinding(t, cs, 1, "still open — nothing to account for yet", nil)

	env := correctFinding(t, cs, map[string]any{
		"finding_id": id, "author": "author", "text": "a premature better account"})
	if env["ok"] != false {
		t.Fatalf("finding_correct on an OPEN finding was accepted: %v\na correction is a better account of a "+
			"CLOSE; an open finding has no close yet, and accepting one would blur the line between amending "+
			"the record and writing it", env)
	}
	raw, _ := json.Marshal(env)
	if !strings.Contains(string(raw), "open") {
		t.Errorf("the refusal never names the state it collided with (open): %s", raw)
	}
	if !strings.Contains(string(raw), "resolve") {
		t.Errorf("the refusal never routes to the close that has to exist first (finding_resolve): %s", raw)
	}

	// And it left nothing behind: a refusal that half-applies is the same
	// defect one step later (the guard test's own closing assertion).
	_, rows := listFindings(t, cs, map[string]any{"task_id": 1, "detail": "full"})
	if cors := correctionsOf(t, rowByFindingID(t, rows, id)); len(cors) != 0 {
		t.Errorf("the refused call left %d correction row(s) behind: %v", len(cors), cors)
	}
}

// ---------------------------------------------------------------------------
// 3 — the argument screens
// ---------------------------------------------------------------------------

// TestFindingCorrectRefusalsNameTheArgument walks the write screens the design
// inherits from its siblings: empty text (the ErrNoResolution mirror — a
// correction with no text corrects nothing), the 64KB tooLong cap
// (internal/tools/tools.go:49, the same screen finding_record and
// finding_resolve apply), an unknown finding id (named back, the repo's
// not-found convention), and an author outside store.ValidFindingSeats (the
// single vocabulary source — task 114's refuter seat must widen ONE list).
func TestFindingCorrectRefusalsNameTheArgument(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	id := closedFinding(t, cs, 1, "closed, then miscorrected four ways", "closed by task 93")

	if env := correctFinding(t, cs, map[string]any{"finding_id": id, "author": "drift", "text": ""}); env["ok"] != false {
		t.Errorf("an EMPTY correction was accepted: %v — a correction with no text corrects nothing "+
			"(the ErrNoResolution mirror, internal/store/findings.go:105)", env)
	}

	if env := correctFinding(t, cs, map[string]any{
		"finding_id": id, "author": "drift", "text": strings.Repeat("x", 64*1024+1)}); env["ok"] != false {
		t.Errorf("a >64KB correction was accepted — every free-text field on this surface goes through the "+
			"tooLong screen (internal/tools/tools.go:49); a correction is no exception: %v", env)
	} else if raw, _ := json.Marshal(env); !strings.Contains(string(raw), "64KB") {
		t.Errorf("the oversized refusal never names the 64KB limit: %s", raw)
	}

	if env := correctFinding(t, cs, map[string]any{"finding_id": 999, "author": "drift", "text": "a correction"}); env["ok"] != false {
		t.Errorf("finding_correct(finding_id=999) was accepted with no such finding: %v", env)
	} else if raw, _ := json.Marshal(env); !strings.Contains(string(raw), "999") {
		t.Errorf("the not-found refusal never names WHICH id was wrong: %s — the finding_resolve precedent "+
			"names it (finding_resolve.go:43)", raw)
	}

	env := correctFinding(t, cs, map[string]any{"finding_id": id, "author": "gardener", "text": "a correction"})
	if env["ok"] != false {
		t.Errorf("author=gardener was accepted: %v — author draws from store.ValidFindingSeats, the one "+
			"vocabulary the finding's own `seat` already uses", env)
	} else {
		raw, _ := json.Marshal(env)
		for _, seat := range store.ValidFindingSeats {
			if !strings.Contains(string(raw), seat) {
				t.Errorf("the author refusal does not name legal seat %q: %s — refusals name the legal values "+
					"from the shared list, never a hand-copied one", seat, raw)
			}
		}
	}

	// No refusal inserted anything.
	_, rows := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved", "detail": "full"})
	if cors := correctionsOf(t, rowByFindingID(t, rows, id)); len(cors) != 0 {
		t.Errorf("%d correction row(s) appeared out of exclusively refused calls: %v", len(cors), cors)
	}
}

// ---------------------------------------------------------------------------
// 4 — one trail, verbatim at every projection
// ---------------------------------------------------------------------------

// TestFindingCorrectionsAreVerbatimAtEveryProjection is addendum criterion 2
// (a reader arriving at the finding reaches the corrected figure through the
// trail, at whatever detail level they arrived on) plus main criterion 2 (the
// projections agree — the parity discipline of manifest_parity_test.go).
// `resolution` is verbatim at lean, full AND manifest (manifest.go:376,
// finding_list.go:49-50); a correction is resolution-class text and gets the
// identical treatment: same rows, same bytes, at all four read surfaces. The
// narrative stays the section's ONLY manifested body.
func TestFindingCorrectionsAreVerbatimAtEveryProjection(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	corrected := closedFinding(t, cs, 1, "corrected twice, with multibyte text",
		"closed "+emDash+" the original account")
	untouched := closedFinding(t, cs, 1, "closed and never corrected",
		"closed "+emDash+" and left alone")

	c1 := "the true figure " + emDash + " 23 failing functions / 39 sites"
	c2 := "confirmed independently " + emDash + " same 23/39"
	for _, c := range []struct{ author, text string }{{"drift", c1}, {"coverage", c2}} {
		if env := correctFinding(t, cs, map[string]any{
			"finding_id": corrected, "author": c.author, "text": c.text}); env["ok"] != true {
			t.Fatalf("finding_correct(%s) not ok: %v", c.author, env)
		}
	}

	_, lean := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved"})
	_, full := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved", "detail": "full"})
	trFull := rowsOf(t, readWithSections(t, cs, 1, "full", "findings"), "findings")
	trMan := rowsOf(t, readWithSections(t, cs, 1, "manifest", "findings"), "findings")

	// The fixture's own discriminating property, asserted not assumed
	// (manifest_parity_test.go's rule): every correction text is multibyte, so
	// a re-encoded or truncated copy cannot pass as verbatim by coincidence.
	fullCors := correctionsOf(t, rowByFindingID(t, full, corrected))
	if len(fullCors) != 2 {
		t.Fatalf("the full projection carries %d corrections, want 2", len(fullCors))
	}
	for i, c := range fullCors {
		s, _ := c["text"].(string)
		if len(s) == len([]rune(s)) {
			t.Fatalf("the fixture's corrections[%d].text is pure ASCII (%q) — over ASCII a byte count equals a "+
				"character count and verbatim cannot be told from re-encoded; put an em-dash in every correction",
				i, s)
		}
	}
	wantCanon := canonJSON(t, rowByFindingID(t, full, corrected)["corrections"])

	for _, r := range []struct {
		name string
		rows []map[string]any
	}{
		{"finding_list detail=lean", lean},
		{"finding_list detail=full", full},
		{"task_read detail=full", trFull},
		{"task_read detail=manifest", trMan},
	} {
		row := rowByFindingID(t, r.rows, corrected)
		cors := correctionsOf(t, row)
		if len(cors) != 2 {
			t.Errorf("%s: %d corrections, want 2 — the trail is verbatim at EVERY projection, the treatment "+
				"resolution already gets (internal/store/manifest.go:376)", r.name, len(cors))
			continue
		}
		if got := canonJSON(t, row["corrections"]); got != wantCanon {
			t.Errorf("%s: corrections diverge from the full projection's:\n got %s\nwant %s\n"+
				"two projections disagreeing about the same rows is the divergence task 84 spent five rounds "+
				"removing from this surface", r.name, got, wantCanon)
		}
		for i, c := range cors {
			extra := map[string]bool{}
			for k := range c {
				extra[k] = true
			}
			for _, k := range []string{"seq", "author", "text", "created_at"} {
				if !extra[k] {
					t.Errorf("%s: corrections[%d] is missing %q (has %v)", r.name, i, k, keysOf(c))
				}
				delete(extra, k)
			}
			for k := range extra {
				t.Errorf("%s: corrections[%d] carries EXTRA key %q — the row is {seq, author, text, created_at}, "+
					"stated once in the design", r.name, i, k)
			}
		}
		// The never-corrected finding: key present, array empty — shape is a
		// property of the projection, not of the data (the parity tests compare
		// key sets across rows).
		if cors := correctionsOf(t, rowByFindingID(t, r.rows, untouched)); len(cors) != 0 {
			t.Errorf("%s: the never-corrected finding carries %d corrections", r.name, len(cors))
		}
	}

	// And the manifest is still the manifest: narrative manifested to its byte
	// count, corrections NOT manifested — they are resolution-class, carried
	// verbatim. bodyKeys for findings stays {"narrative"} alone.
	manRow := rowByFindingID(t, trMan, corrected)
	if _, has := manRow["narrative"]; has {
		t.Errorf("the manifest row carries a verbatim narrative — the narrative is the section's one body and "+
			"stays manifested; corrections must not change that (keys: %v)", keysOf(manRow))
	}
	if _, has := manRow["narrative_bytes"]; !has {
		t.Errorf("the manifest row lost narrative_bytes (keys: %v) — adding the trail must not disturb the "+
			"manifest's existing shape", keysOf(manRow))
	}
}

// ---------------------------------------------------------------------------
// 5 — the refusal routes to the appendix, not into the triage vocabulary
// ---------------------------------------------------------------------------

// TestResolveRefusalRoutesToCorrectionNotANewFinding is the criterion-4 edge
// meeting the design. finding_resolve's already-closed refusal currently
// advises "record a new finding stating so and cite this one"
// (finding_resolve.go:58) — the route task 94's round-2 consolidator ruled
// INADMISSIBLE for an erratum (not a narratable concrete failure), and the
// route findings.go:70-72 excludes from the class vocabulary BY DESIGN
// ("process learnings and errata are deliberately NOT in it"). With the
// appendix, the refusal's advice must discriminate: a better account of the
// SAME close routes to finding_correct; only a genuinely NEW failure routes to
// finding_record. And finding_correct's own success `next` must claim an
// APPEND that left the close untouched — never a corrected/replaced close.
func TestResolveRefusalRoutesToCorrectionNotANewFinding(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	id := closedFinding(t, cs, 1, "closed; its account later needs correcting", "the original account")

	env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved", "resolution": "a second, replacing account"})
	if env["ok"] != false {
		t.Fatalf("a second resolve was accepted — the ErrFindingClosed guard vanished "+
			"(internal/store/findings.go:399-401): %v", env)
	}
	raw, _ := json.Marshal(env)
	if !strings.Contains(string(raw), "finding_correct") {
		t.Errorf("the already-closed refusal never routes to finding_correct: %s\n"+
			"the design's route for a better account of the SAME close is the correction appendix; a refusal "+
			"that names no route leaves the record uncorrectable in practice — the finding-12 gap verbatim", raw)
	}
	if strings.Contains(string(raw), "record a new finding") {
		t.Errorf("the refusal still advises recording the correction as a NEW finding: %s\n"+
			"task 94's round-2 consolidator ruled an erratum inadmissible as a finding (it narrates no "+
			"concrete failure), and internal/store/findings.go:70-72 excludes errata from the class vocabulary "+
			"BY DESIGN — the advice routes callers into the vocabulary the schema itself refuses. A new finding "+
			"is the route ONLY for a genuinely new failure, and the refusal must say which route is whose", raw)
	}

	ok := correctFinding(t, cs, map[string]any{
		"finding_id": id, "author": "consolidator", "text": "the better account"})
	if ok["ok"] != true {
		t.Fatalf("finding_correct not ok: %v", ok)
	}
	next, _ := ok["next"].(string)
	if !strings.Contains(next, "append") {
		t.Errorf("finding_correct's next = %q — it must say the correction was APPENDED (a trail grows; "+
			"nothing was replaced)", next)
	}
	if !strings.Contains(next, "untouched") {
		t.Errorf("finding_correct's next = %q — it must state the close's own evidence is untouched: the "+
			"criterion-4 discipline (never claim a state of the record the call did not produce), applied to "+
			"the tool that exists because a close is unamendable", next)
	}
}

// ---------------------------------------------------------------------------
// 6 — terminality holds, and no gate ever consults the trail
// ---------------------------------------------------------------------------

// TestTerminalityAndCompletionSurviveCorrections holds the two hard NOs of the
// design at once. Terminality (addendum criterion 3): a finding leaves open
// once; a correction is not a reopen, not a re-close, not a route around
// ErrFindingClosed. And the brief's capitalized constraint — NO GATE MAY
// CONSULT A FINDING — extends to the trail: a task completes with corrected
// findings present, corrections keep working after the completion (a carried
// note outlives its task, findings_test.go:402's ruling), and the 13 triggers
// stay findings-blind.
func TestTerminalityAndCompletionSurviveCorrections(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "ships with a corrected note", "brief": "the ask."})
	toGreen(t, cs, 1)
	id := closedFinding(t, cs, 1, "closed before the ship, corrected before and after", "the close's account")

	if env := correctFinding(t, cs, map[string]any{
		"finding_id": id, "author": "drift", "text": "corrected before the ship"}); env["ok"] != true {
		t.Fatalf("finding_correct before the ship not ok: %v", env)
	}

	reviewAndShip(t, cs, 1)
	if done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"}); done["ok"] != true {
		t.Fatalf("task_update status=completed not ok with a corrected finding present: %v\n"+
			"NO GATE MAY CONSULT A FINDING — and none may consult a correction either: nothing about the trail "+
			"may reach the completion path, the 13 triggers stay findings-blind (0020_findings.sql:29-33)", done)
	}

	// A finding outlives its task, and so does its trail: the after-completion
	// correction is the carry-forward case the whole record exists for.
	if env := correctFinding(t, cs, map[string]any{
		"finding_id": id, "author": "consolidator", "text": "corrected after the task completed"}); env["ok"] != true {
		t.Fatalf("finding_correct on a COMPLETED task's finding was refused: %v\n"+
			"a carried note is normally closed — and its account improved — long after its task shipped; "+
			"CloseDispatch is the no-status-guard precedent (findings_test.go:402's ruling)", env)
	}

	// Terminality: the trail did not reopen anything, and the close still
	// refuses a second write — with corrections present, ErrFindingClosed is
	// the same wall it was without them.
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "withdrawn", "resolution": "flip it after the fact"}); env["ok"] != false {
		t.Errorf("a re-resolve AFTER corrections was accepted: %v — a correction is a better account of the "+
			"close, never a crack in its terminality", env)
	}

	_, resolved := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved", "detail": "full"})
	if len(resolved) != 1 {
		t.Fatalf("finding_list(status=resolved) = %d rows, want the one corrected row", len(resolved))
	}
	if cors := correctionsOf(t, resolved[0]); len(cors) != 2 {
		t.Errorf("the resolved row carries %d corrections, want the 2 recorded around the ship", len(cors))
	}
	if _, open := listFindings(t, cs, map[string]any{"task_id": 1}); len(open) != 0 {
		t.Errorf("corrections put the finding back into the OPEN set: %v — `status` stays the section's one "+
			"lifecycle key and a correction moves it nowhere", listTitles(t, open))
	}
}
