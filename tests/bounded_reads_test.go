package tests

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests define task 83's bounded reads: task_read gains `detail`
// (manifest|operative|full, default operative) and `sections`, task_list gains
// `lane`, the brief is transmitted once, and every row the gates no longer
// consult at the current stage head is either flagged or omitted.
//
// The suite that existed before this file is entirely SINGLE-ROUND, so a wrong
// staleness predicate passes it. The two fixtures below are what it lacked:
// several rounds at ONE head, and one round per head after the head MOVES.
// Between them every superseded row kind occurs, so both directions can be
// asserted — the operative row IS returned, the superseded row is NOT.

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// callResult calls a tool and returns its IsError flag plus the joined text of
// its content blocks. task_read declares an explicit InputSchema, and the SDK
// validates it BEFORE the handler runs, so a bad enum value arrives as a plain
// error string rather than an {ok,next,issues} envelope — callEnvelope cannot
// decode it.
func callResult(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (bool, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return res.IsError, b.String()
}

// keysOf lists an object's keys, sorted — for failure messages that have to
// show what the reply actually carried.
func keysOf(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// section pulls one history array out of a reply. A section that is SELECTED
// is always present, empty array included — a reader never distinguishes "no
// rows" from "field absent".
func section(t *testing.T, env map[string]any, key string) []any {
	t.Helper()
	raw, present := env[key]
	if !present {
		t.Fatalf("%s missing from the reply (keys: %v)", key, keysOf(env))
	}
	rows, ok := raw.([]any)
	if !ok {
		t.Fatalf("%s = %T, want an array", key, raw)
	}
	return rows
}

// rowsOf is section with each row decoded as an object.
func rowsOf(t *testing.T, env map[string]any, key string) []map[string]any {
	t.Helper()
	raw := section(t, env, key)
	out := make([]map[string]any, 0, len(raw))
	for i, r := range raw {
		row, ok := r.(map[string]any)
		if !ok {
			t.Fatalf("%s[%d] = %T, want an object", key, i, r)
		}
		out = append(out, row)
	}
	return out
}

// flags reads the per-row `operative` flag of a gate-bearing section, in row
// order. A MISSING flag is the failure, not a false: criterion 3 requires the
// non-operative rows to be identifiable.
func flags(t *testing.T, env map[string]any, key string) []bool {
	t.Helper()
	out := []bool{}
	for i, row := range rowsOf(t, env, key) {
		raw, present := row["operative"]
		if !present {
			t.Fatalf("%s[%d] carries no `operative` flag (keys: %v)", key, i, keysOf(row))
		}
		b, ok := raw.(bool)
		if !ok {
			t.Fatalf("%s[%d].operative = %T, want bool", key, i, raw)
		}
		out = append(out, b)
	}
	return out
}

// strsOf reads one string field from every row of a section.
func strsOf(t *testing.T, env map[string]any, key, field string) []string {
	t.Helper()
	out := []string{}
	for i, row := range rowsOf(t, env, key) {
		s, ok := row[field].(string)
		if !ok {
			t.Fatalf("%s[%d].%s = %v, want a string", key, i, field, row[field])
		}
		out = append(out, s)
	}
	return out
}

// num reads a JSON number field (they decode to float64).
func num(t *testing.T, m map[string]any, key string) float64 {
	t.Helper()
	n, ok := m[key].(float64)
	if !ok {
		t.Fatalf("%s = %v (%T), want a number (keys: %v)", key, m[key], m[key], keysOf(m))
	}
	return n
}

// sameBools compares a flag slice against the expected pattern.
func sameBools(got []bool, want ...bool) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// strList decodes a top-level array-of-strings envelope field.
func strList(t *testing.T, env map[string]any, key string) []string {
	t.Helper()
	raw, present := env[key]
	if !present {
		t.Fatalf("%s missing from the reply (keys: %v)", key, keysOf(env))
	}
	arr, ok := raw.([]any)
	if !ok {
		t.Fatalf("%s = %T, want an array", key, raw)
	}
	out := []string{}
	for i, v := range arr {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("%s[%d] = %T, want a string", key, i, v)
		}
		out = append(out, s)
	}
	return out
}

// advertised lists the tools the server advertises, by name. The description and
// the input schema are the ONLY documentation an agent ever sees, so what they
// say is as much a criterion as what the handler does.
func advertised(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		byName[tool.Name] = tool
	}
	return byName
}

// toolSchema decodes an advertised input schema back from JSON, so an assertion
// about what a parameter DECLARES does not depend on how the client decoded it.
func toolSchema(t *testing.T, tool *mcp.Tool) map[string]any {
	t.Helper()
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("marshal %s input schema: %v", tool.Name, err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("decode %s input schema: %v", tool.Name, err)
	}
	return s
}

// propDescription reads one declared parameter's description out of an
// advertised input schema.
func propDescription(t *testing.T, schema map[string]any, prop string) string {
	t.Helper()
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("input schema has no properties: %v", schema)
	}
	p, ok := props[prop].(map[string]any)
	if !ok {
		t.Fatalf("input schema declares no %q (properties: %v)", prop, keysOf(props))
	}
	desc, _ := p["description"].(string)
	return desc
}

// levelClause returns what a description says about ONE detail level: the text
// from that level's marker up to the next level's. A description is prose, so an
// assertion about what it says about MANIFEST has to read the manifest clause —
// searched over the whole string, the word it hunts for is satisfied by the
// `full` clause next door and the test passes for the wrong reason.
func levelClause(t *testing.T, desc, from, to string) string {
	t.Helper()
	i := strings.Index(desc, from)
	if i < 0 {
		t.Fatalf("description does not contain %q: %q", from, desc)
	}
	rest := desc[i:]
	j := strings.Index(rest, to)
	if j < 0 {
		t.Fatalf("description does not contain %q after %q: %q", to, from, desc)
	}
	return rest[:j]
}

// readAt is task_read with an explicit detail level.
func readAt(t *testing.T, cs *mcp.ClientSession, id float64, detail string) map[string]any {
	t.Helper()
	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": id, "detail": detail})
	if env["ok"] != true {
		t.Fatalf("task_read detail=%s not ok: %v", detail, env)
	}
	return env
}

// ---------------------------------------------------------------------------
// fixtures the existing suite does not have
// ---------------------------------------------------------------------------

// twoRoundsOneHead closes TWO review rounds at ONE stage head: a 'revise'
// needs no code change, so round 1 and round 2 both live at the head the
// red→green move created. That is why filtering the review history on the head
// alone MIXES rounds, and why the operative predicate for reports has to be
// round AND head — the pair store/review.go missingCheckers uses.
//
// End state: 3 stage_log rows, 2 closed rounds, round (in progress) = 3 and
// EMPTY, operative_round = 2, a shipped decision at the current head.
func twoRoundsOneHead(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	toGreen(t, cs, id)
	driftPass(t, cs, id)

	for _, c := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": c, "verdict": "pass", "report": "round 1 report from " + c})
		if env["ok"] != true {
			t.Fatalf("round 1 review_report %s not ok: %v", c, env)
		}
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "revise", "report": "round 1 consolidation"})
	if env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "revise", "notes": "round 1 revise"}); env["ok"] != true {
		t.Fatalf("round 1 review_close not ok: %v", env)
	}

	// Round 2 at the SAME head. Not duplicates — the round moved, the head did not.
	for _, c := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": c, "verdict": "pass", "report": "round 2 report from " + c})
		if env["ok"] != true {
			t.Fatalf("round 2 review_report %s not ok: %v", c, env)
		}
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "ship", "report": "round 2 consolidation"})
	verifyPass(t, cs, id)
	if env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "ship", "notes": "round 2 ship"}); env["ok"] != true {
		t.Fatalf("round 2 review_close not ok: %v", env)
	}
}

// headMovedRounds closes one round, MOVES the code, and closes a second round
// at the new head. It also leaves a genuinely superseded row of every
// same-head kind: a drift fail and a verify fail re-run at the CURRENT head
// (superseded without the head moving), and a docs-only scope declaration left
// behind at the OLD head — whose staleness widens the required roster back to
// the full ValidCheckers (store/scope.go requiredRoster's fail-safe).
//
// One body carries an em-dash on purpose. Every other fixture in the suite is
// pure ASCII, and over ASCII SQLite's LENGTH(col) equals LENGTH(CAST(col AS
// BLOB)) — so the manifest's byte counts (store/manifest.go, ten call sites) are
// indistinguishable from character counts, which is the hazard that file's own
// header names. A multibyte body makes the two answers differ.
//
// End state: 5 stage_log rows, 2 closed rounds, operative_round = 2,
// round (in progress) = 3 and EMPTY.
func headMovedRounds(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	toGreen(t, cs, id)
	driftPass(t, cs, id)

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": id, "numstat": "9\t2\tREADME.md"})
	if scope["ok"] != true || scope["class"] != "docs-only" {
		t.Fatalf("docs-only scope at head 1: got %v", scope)
	}
	if env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": id, "checker": "coverage", "verdict": "pass",
		"report": "round 1 coverage at head 1 — the em-dash is what makes this body's byte count " +
			"differ from its character count"}); env["ok"] != true {
		t.Fatalf("round 1 review_report coverage not ok: %v", env)
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "ship", "report": "round 1 consolidation at head 1"})
	verifyPass(t, cs, id)
	if env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "ship", "notes": "round 1 ship"}); env["ok"] != true {
		t.Fatalf("round 1 review_close not ok: %v", env)
	}

	// The code moves. Everything pinned to head 1 is stale from here on.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "red", "evidence": "failing v2"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "green", "evidence": "passing v2"})

	// A fail then a pass at the SAME new head: the fail sits AT the current
	// head and is still superseded — "newest at the head", not "at the head".
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": id, "verdict": "fail", "report": "drift fail at head 2"})
	callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": id, "verdict": "pass", "report": "drift pass at head 2"})
	callEnvelope(t, cs, "verify", map[string]any{
		"task_id": id, "tier": "static", "evidence": "suite red at head 2", "residual": "none", "verdict": "fail"})
	callEnvelope(t, cs, "verify", map[string]any{
		"task_id": id, "tier": "static", "evidence": "suite green at head 2", "residual": "none", "verdict": "pass"})

	// No scope is declared at the new head, so round 2 owes the full roster.
	for _, c := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": c, "verdict": "pass", "report": "round 2 report from " + c + " at head 2"})
		if env["ok"] != true {
			t.Fatalf("round 2 review_report %s not ok: %v", c, env)
		}
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "ship", "report": "round 2 consolidation at head 2"})
	if env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "ship", "notes": "round 2 ship"}); env["ok"] != true {
		t.Fatalf("round 2 review_close not ok: %v", env)
	}
}

// oneRoundTwoHeads leaves ONE round spanning TWO heads: the round reports, the
// code moves under it, and the SAME round re-reports — which is legal and
// routine, because a mid-round fix needs no new round, only a re-run (the
// comment on store/review.go missingCheckers and freshness.go roundAtHead both
// say so). It is the only fixture in which the round number cannot discriminate:
// the two fixtures above give each round its own head or each head its own
// round, so in them the head half of the report predicate is unobservable and a
// round-only filter produces an identical flag vector.
//
// End state: 5 stage_log rows, no closed round, round (in progress) = 1 sitting
// on both heads, operative_round = 1.
func oneRoundTwoHeads(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	toGreen(t, cs, id)
	driftPass(t, cs, id)

	if env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": id, "checker": "coverage", "verdict": "fail",
		"report": "round 1 coverage at head 1"}); env["ok"] != true {
		t.Fatalf("review_report at head 1 not ok: %v", env)
	}

	// The fail is fixed. The ROUND stays open — no review_close — so the round
	// number is identical on both sides of the move.
	callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": id, "to_stage": "red", "evidence": "failing, fixing the coverage gap"})
	callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": id, "to_stage": "green", "evidence": "passing, coverage gap closed"})
	driftPass(t, cs, id)

	if env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": id, "checker": "coverage", "verdict": "pass",
		"report": "round 1 coverage at head 2"}); env["ok"] != true {
		t.Fatalf("review_report at head 2 not ok: %v", env)
	}
}

// consolidationOutrunByLaterReport leaves a consolidation at the CURRENT head
// in the CURRENT round that is nonetheless non-operative: a report landed
// after it and bumped the round's watermark (store/consolidation.go
// consolidationAt). A docs-only roster makes this reachable — the round is
// complete with coverage alone, so a later security report is legal.
func consolidationOutrunByLaterReport(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	toGreen(t, cs, id)
	driftPass(t, cs, id)

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": id, "numstat": "4\t1\tREADME.md"})
	if scope["ok"] != true || scope["class"] != "docs-only" {
		t.Fatalf("docs-only scope: got %v", scope)
	}
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": id, "checker": "coverage", "verdict": "pass", "report": "coverage read the docs"})
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "ship", "report": "consolidated over the coverage report alone"})
	if env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": id, "checker": "security", "verdict": "pass",
		"report": "security looked too, after the consolidation"}); env["ok"] != true {
		t.Fatalf("post-consolidation review_report not ok: %v", env)
	}
}

// ---------------------------------------------------------------------------
// criterion 3 — operative_round is NOT currentRound
// ---------------------------------------------------------------------------

// TestTaskReadOperativeKeepsLastClosedRoundsReports is the trap this task is
// most likely to ship: currentRound = COUNT(review_decisions)+1 is the round
// IN PROGRESS, and at rest it is EMPTY. A literal "current round" filter
// returns an empty review history for every task that closed its last round —
// which, measured on the live store, is 100% of the report rows. The operative
// round is A1's: the HIGHEST round with at least one report at the current
// stage head, falling back to the round in progress when no round has one. This
// fixture is at rest at the head its last round closed at, so that is round 2 —
// which max(closed, 1) also answers, and that agreement is the whole reason the
// formula A1 overturned survived the design. See
// TestTaskReadOperativeRoundIsTheFreshRoundMidReview for the case it fails.
func TestTaskReadOperativeKeepsLastClosedRoundsReports(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	twoRoundsOneHead(t, cs, 1)

	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if env["ok"] != true {
		t.Fatalf("task_read not ok: %v", env)
	}
	if r := num(t, env, "round"); r != 3 {
		t.Errorf("round = %v, want 3 (COUNT(review_decisions)+1 — the round in progress)", r)
	}
	if r := num(t, env, "operative_round"); r != 2 {
		t.Errorf("operative_round = %v, want 2 — the highest round with a report at the current stage "+
			"head. NOT the in-progress round, which is empty here", r)
	}

	got := strsOf(t, env, "review_reports", "report")
	if len(got) == 0 {
		t.Fatalf("the default (operative) read returned NO reports: the filter used the " +
			"in-progress round, which is empty at rest — operative_round is the highest round " +
			"with a report at stage_head")
	}
	if len(got) != len(store.ValidCheckers) {
		t.Fatalf("review_reports = %v, want round 2's full-roster reports", got)
	}
	for _, r := range got {
		if !strings.HasPrefix(r, "round 2 report from ") {
			t.Errorf("operative review_reports carries %q, want only round 2's reports", r)
		}
	}
	// The reader must be told rows were dropped, not left to wonder.
	if next, _ := env["next"].(string); !strings.Contains(strings.ToLower(next), "operative") {
		t.Errorf("next = %q, want it to say the non-operative rows were omitted", next)
	}
}

// TestTaskReadOperativeRoundIsTheFreshRoundMidReview is A1's motivating case and
// the one max(closed, 1) gets backwards: N rounds closed, and round N+1's
// checkers already reporting at the SAME head. That formula answers N, so round
// N+1's fresh reports fail the round test while round N's superseded ones pass
// it, and the consolidator is handed the wrong round's evidence — in exactly the
// state a consolidator is dispatched in. The highest round with a report at the
// head answers N+1.
func TestTaskReadOperativeRoundIsTheFreshRoundMidReview(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	twoRoundsOneHead(t, cs, 1)

	// Round 3 opens and reports. A revise needs no stage move, so the fresh
	// reports land on the very head both closed rounds sit at.
	for _, c := range []string{"security", "validity"} {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "round 3 report from " + c})
		if env["ok"] != true {
			t.Fatalf("round 3 review_report %s not ok: %v", c, env)
		}
	}

	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if env["ok"] != true {
		t.Fatalf("task_read not ok: %v", env)
	}
	if r := num(t, env, "round"); r != 3 {
		t.Errorf("round = %v, want 3 (two closed rounds + 1)", r)
	}
	if r := num(t, env, "operative_round"); r != 3 {
		t.Errorf("operative_round = %v, want 3 — round 3 has reports at the current head, so it IS the "+
			"operative round. max(closed,1) answers 2 and marks the fresh evidence stale", r)
	}

	got := strsOf(t, env, "review_reports", "report")
	if len(got) != 2 {
		t.Fatalf("operative review_reports = %v, want round 3's two fresh reports", got)
	}
	for _, r := range got {
		if !strings.HasPrefix(r, "round 3 report from ") {
			t.Errorf("operative review_reports carries %q — the round IN PROGRESS is the evidence a "+
				"consolidator is dispatched to read, not the round its revise superseded", r)
		}
	}

	// All ten rows share one head, so under full only the round separates them.
	if f := flags(t, readAt(t, cs, 1, "full"), "review_reports"); !sameBools(f,
		false, false, false, false, false, false, false, false, true, true) {
		t.Errorf("full review_reports operative flags = %v, want only round 3's two rows true", f)
	}
}

// TestTaskReadOperativeRoundFallsBackWhenTheHeadJustMoved pins the OTHER
// direction of the operative_round definition — the one the two multi-round
// fixtures cannot reach, because both end at rest with reports still at the
// current head. Here the code moves after the last round closed, so NO round
// has a report at the new head and operative_round falls back to the round in
// progress, which is empty.
//
// An empty operative review history is the CORRECT answer: after a stage move
// every report is superseded, the drift gate demands a re-run, and every
// checker must re-report. Nothing is lost — detail=full still returns all of it
// flagged, and the never-filtered sections (stage_log, review_decisions) still
// come back whole.
func TestTaskReadOperativeRoundFallsBackWhenTheHeadJustMoved(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	twoRoundsOneHead(t, cs, 1)
	// The code moves after both rounds closed. Every report, drift check,
	// verify run and consolidation is now pinned to the previous head.
	callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "failing v3"})

	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if env["ok"] != true {
		t.Fatalf("task_read not ok: %v", env)
	}
	if r := num(t, env, "round"); r != 3 {
		t.Errorf("round = %v, want 3 (two closed rounds + 1)", r)
	}
	if r := num(t, env, "operative_round"); r != 3 {
		t.Errorf("operative_round = %v, want 3 — no round has a report at the new head, so it falls back "+
			"to the round in progress. max(closed,1) would answer 2 and hand out the superseded round", r)
	}

	for _, empty := range []string{"review_reports", "review_consolidations", "drift_checks", "verify_runs"} {
		if rows := section(t, env, empty); len(rows) != 0 {
			t.Errorf("operative %s = %v, want an empty array — the head moved, so nothing here is operative yet", empty, rows)
		}
	}
	// The sections no gate calls superseded are untouched by the move.
	if rows := section(t, env, "stage_log"); len(rows) != 4 {
		t.Errorf("stage_log = %d rows, want all 4", len(rows))
	}
	if rows := section(t, env, "review_decisions"); len(rows) != 2 {
		t.Errorf("review_decisions = %d rows, want both", len(rows))
	}
	if shipped, ok := env["shipped_at_head"].(bool); !ok || shipped {
		t.Errorf("shipped_at_head = %v, want false after the move", env["shipped_at_head"])
	}

	// detail=full loses nothing: all eight reports come back, every one flagged
	// non-operative.
	full := readAt(t, cs, 1, "full")
	if f := flags(t, full, "review_reports"); !sameBools(f, false, false, false, false, false, false, false, false) {
		t.Errorf("full review_reports operative flags = %v, want all false", f)
	}
	if f := flags(t, full, "review_consolidations"); !sameBools(f, false, false) {
		t.Errorf("full review_consolidations operative flags = %v, want all false", f)
	}
}

// TestTaskReadReportsNeedRoundAndHead pins the report predicate's ROUND half.
// Two closed rounds share one stage head here, so a "current head" filter
// alone returns both rounds' reports — eight rows where every seat of the
// round's roster reports twice.
func TestTaskReadReportsNeedRoundAndHead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	twoRoundsOneHead(t, cs, 1)

	full := readAt(t, cs, 1, "full")
	head := num(t, full, "stage_head")
	rows := rowsOf(t, full, "review_reports")
	if len(rows) != 8 {
		t.Fatalf("full review_reports = %d rows, want 8 (4 per round, both at one head)", len(rows))
	}
	for i, row := range rows {
		if h := num(t, row, "stage_log_id"); h != head {
			t.Fatalf("review_reports[%d].stage_log_id = %v, want the fixture's single head %v", i, h, head)
		}
	}
	if f := flags(t, full, "review_reports"); !sameBools(f, false, false, false, false, true, true, true, true) {
		t.Errorf("review_reports operative flags = %v, want round 1's four false then round 2's four true: "+
			"round 1's rows sit at the CURRENT head and are still superseded — the predicate is round AND head", f)
	}

	op := readAt(t, cs, 1, "operative")
	if got := strsOf(t, op, "review_reports", "report"); len(got) != 4 {
		t.Errorf("operative review_reports = %v, want only round 2's 4 reports", got)
	}
}

// TestTaskReadReportsNeedHeadNotJustRound pins the same predicate's HEAD half
// from the other side. It takes two fixtures, because the first one alone cannot
// see it: headMovedRounds gives each round its own head, so the round number by
// itself already discriminates every row and a round-only filter produces the
// same flag vector. The second half — one round on two heads — is where the head
// is the only key that can.
func TestTaskReadReportsNeedHeadNotJustRound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	full := readAt(t, cs, 1, "full")
	head := num(t, full, "stage_head")
	if r := num(t, full, "operative_round"); r != 2 {
		t.Errorf("operative_round = %v, want 2", r)
	}
	rows := rowsOf(t, full, "review_reports")
	if len(rows) != 5 {
		t.Fatalf("full review_reports = %d rows, want 5 (1 in round 1 at head 1, 4 in round 2 at head 2)", len(rows))
	}
	if h := num(t, rows[0], "stage_log_id"); h == head {
		t.Fatalf("round 1's report should be pinned to the OLD head, got the current head %v", h)
	}
	if f := flags(t, full, "review_reports"); !sameBools(f, false, true, true, true, true) {
		t.Errorf("review_reports operative flags = %v, want [false true true true true]", f)
	}

	op := readAt(t, cs, 1, "operative")
	got := strsOf(t, op, "review_reports", "report")
	if len(got) != 4 {
		t.Fatalf("operative review_reports = %v, want round 2's 4 reports at the current head", got)
	}
	for _, r := range got {
		if !strings.HasSuffix(r, "at head 2") {
			t.Errorf("operative review_reports carries %q, want only rows at the current head", r)
		}
	}

	// The half the fixture above cannot reach: ONE round on two heads, so both
	// rows carry the operative round and only the head separates them.
	span := newTestClient(t)
	callEnvelope(t, span, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	oneRoundTwoHeads(t, span, 1)

	full = readAt(t, span, 1, "full")
	if r := num(t, full, "round"); r != 1 {
		t.Errorf("round = %v, want 1 — the round never closed", r)
	}
	if r := num(t, full, "operative_round"); r != 1 {
		t.Errorf("operative_round = %v, want 1 (its re-report sits at the current head)", r)
	}
	rows = rowsOf(t, full, "review_reports")
	if len(rows) != 2 {
		t.Fatalf("full review_reports = %d rows, want 2 — one round, one report per head", len(rows))
	}
	if a, b := num(t, rows[0], "round"), num(t, rows[1], "round"); a != b {
		t.Fatalf("the two reports are in rounds %v and %v: the fixture must put ONE round on both heads, "+
			"or the round number discriminates them and the head half goes unobserved again", a, b)
	}
	if h := num(t, rows[0], "stage_log_id"); h == num(t, full, "stage_head") {
		t.Fatalf("the pre-move report must be pinned to the OLD head, got the current head %v", h)
	}
	if f := flags(t, full, "review_reports"); !sameBools(f, false, true) {
		t.Errorf("review_reports operative flags = %v, want [false true]: both rows are in the operative "+
			"round, so the HEAD is the only key that can tell the superseded one from the live one", f)
	}
	if got := strsOf(t, readAt(t, span, 1, "operative"), "review_reports", "report"); len(got) != 1 ||
		got[0] != "round 1 coverage at head 2" {
		t.Errorf("operative review_reports = %v, want just the re-report at the current head", got)
	}
}

// ---------------------------------------------------------------------------
// criterion 3 — the five predicates are NOT the same
// ---------------------------------------------------------------------------

// TestTaskReadDriftAndVerifySupersededAtTheSameHead pins that drift and verify
// operate on the NEWEST row at the head, not on every row at the head. The
// fixture re-runs each at the current head, so a naive "stage_log_id ==
// stage_head" predicate calls the superseded fail operative — and a reader
// would see a drift fail on code the gates consider passing.
func TestTaskReadDriftAndVerifySupersededAtTheSameHead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	full := readAt(t, cs, 1, "full")
	head := num(t, full, "stage_head")

	dr := rowsOf(t, full, "drift_checks")
	if len(dr) != 3 {
		t.Fatalf("full drift_checks = %d rows, want 3 (pass at head 1, fail then pass at head 2)", len(dr))
	}
	if h := num(t, dr[1], "stage_log_id"); h != head {
		t.Fatalf("the superseded drift fail must sit AT the current head (%v), got %v", head, h)
	}
	if f := flags(t, full, "drift_checks"); !sameBools(f, false, false, true) {
		t.Errorf("drift_checks operative flags = %v, want [false false true]: the middle row is at the "+
			"current head and superseded by the re-run", f)
	}

	vr := rowsOf(t, full, "verify_runs")
	if len(vr) != 3 {
		t.Fatalf("full verify_runs = %d rows, want 3 (pass at head 1, fail then pass at head 2)", len(vr))
	}
	if h := num(t, vr[1], "stage_log_id"); h != head {
		t.Fatalf("the superseded verify fail must sit AT the current head (%v), got %v", head, h)
	}
	if f := flags(t, full, "verify_runs"); !sameBools(f, false, false, true) {
		t.Errorf("verify_runs operative flags = %v, want [false false true]", f)
	}

	op := readAt(t, cs, 1, "operative")
	if got := strsOf(t, op, "drift_checks", "report"); len(got) != 1 || got[0] != "drift pass at head 2" {
		t.Errorf("operative drift_checks = %v, want exactly the newest run at the head", got)
	}
	if got := strsOf(t, op, "verify_runs", "evidence"); len(got) != 1 || got[0] != "suite green at head 2" {
		t.Errorf("operative verify_runs = %v, want exactly the newest run at the head", got)
	}
}

// TestTaskReadStaleScopeWidensRequiredRoster pins the direction a single
// "operative" notion gets backwards. A scope declaration is a SELECTION, not a
// pass/fail: when it goes stale the roster falls back to all four checkers, so
// the gate gets STRICTER. Flagging the row non-operative and stopping would
// read as "no roster constraint" — the opposite. The top-level required_roster
// is what makes the actual effect visible, and it must survive the row being
// filtered out.
func TestTaskReadStaleScopeWidensRequiredRoster(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	full := readAt(t, cs, 1, "full")
	scopes := rowsOf(t, full, "review_scopes")
	if len(scopes) != 1 {
		t.Fatalf("full review_scopes = %d rows, want the one docs-only declaration", len(scopes))
	}
	if scopes[0]["class"] != "docs-only" {
		t.Errorf("review_scopes[0].class = %v, want docs-only", scopes[0]["class"])
	}
	if r := strList(t, scopes[0], "roster"); len(r) != 1 || r[0] != "coverage" {
		t.Errorf("the stale declaration's own roster = %v, want [coverage]", r)
	}
	if f := flags(t, full, "review_scopes"); !sameBools(f, false) {
		t.Errorf("review_scopes operative flags = %v, want [false] — it was declared at the old head", f)
	}

	want := store.ValidCheckers
	if got := strList(t, full, "required_roster"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("required_roster = %v, want %v: a STALE scope widens the roster, it does not remove it", got, want)
	}

	// Filtering the row away must not take the roster with it.
	op := readAt(t, cs, 1, "operative")
	if rows := section(t, op, "review_scopes"); len(rows) != 0 {
		t.Errorf("operative review_scopes = %v, want an empty array (the only declaration is stale)", rows)
	}
	if got := strList(t, op, "required_roster"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("operative required_roster = %v, want %v — the stale scope's EFFECT outlives its row", got, want)
	}
}

// TestTaskReadConsolidationOutrunAtCurrentHeadAndRound pins the case a single
// "at the current head" notion gets wrong: a consolidation in the current
// round at the current head is still non-operative once a later report bumped
// the round's watermark. Its freshness is triple-keyed — round, head, and
// reports_head against the live pile.
func TestTaskReadConsolidationOutrunAtCurrentHeadAndRound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	consolidationOutrunByLaterReport(t, cs, 1)

	full := readAt(t, cs, 1, "full")
	cons := rowsOf(t, full, "review_consolidations")
	if len(cons) != 1 {
		t.Fatalf("full review_consolidations = %d rows, want 1", len(cons))
	}
	// Both of the cheap keys MATCH — that is the whole point of this case.
	if got, want := num(t, cons[0], "round"), num(t, full, "operative_round"); got != want {
		t.Fatalf("consolidation round = %v, want the operative round %v (the fixture is mid-round)", got, want)
	}
	if got, want := num(t, cons[0], "stage_log_id"), num(t, full, "stage_head"); got != want {
		t.Fatalf("consolidation stage_log_id = %v, want the current head %v", got, want)
	}
	if f := flags(t, full, "review_consolidations"); !sameBools(f, false) {
		t.Errorf("review_consolidations operative flags = %v, want [false]: a report landed after it and "+
			"bumped reports_head, so the watermark no longer matches the pile", f)
	}

	if rows := section(t, readAt(t, cs, 1, "operative"), "review_consolidations"); len(rows) != 0 {
		t.Errorf("operative review_consolidations = %v, want an empty array", rows)
	}

	// The flag must agree with the gate it is derived from, not approximate it.
	closed := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship", "notes": "n"})
	if closed["ok"] != false || closed["reason"] != "no-consolidation" {
		t.Errorf("review_close = %v, want a no-consolidation refusal — the flag and the gate must agree", closed)
	}
}

// TestTaskReadConsolidationNewestAtTheRoundAndHeadWins pins the consolidation
// predicate's remaining key: among the rows for the round at the head it is the
// NEWEST that counts, not the first. 0009 puts no unique key on
// review_consolidations and states that a re-run at the same head supersedes;
// store.consolidationAt reads it as ORDER BY id DESC LIMIT 1. So the way out of
// the fixture above is a re-run over the grown pile, and the row it supersedes
// has to stay non-operative even though its round and head both match.
func TestTaskReadConsolidationNewestAtTheRoundAndHeadWins(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	consolidationOutrunByLaterReport(t, cs, 1)

	if env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "consolidated again, over both reports"}); env["ok"] != true {
		t.Fatalf("second review_consolidate at the same round and head not ok: %v", env)
	}

	full := readAt(t, cs, 1, "full")
	cons := rowsOf(t, full, "review_consolidations")
	if len(cons) != 2 {
		t.Fatalf("full review_consolidations = %d rows, want 2 — a re-run supersedes the row, it does not replace it", len(cons))
	}
	for i, row := range cons {
		if got, want := num(t, row, "round"), num(t, full, "operative_round"); got != want {
			t.Fatalf("review_consolidations[%d].round = %v, want the operative round %v — both rows must "+
				"share the round, or the cheap keys already discriminate them", i, got, want)
		}
		if got, want := num(t, row, "stage_log_id"), num(t, full, "stage_head"); got != want {
			t.Fatalf("review_consolidations[%d].stage_log_id = %v, want the current head %v", i, got, want)
		}
	}
	if f := flags(t, full, "review_consolidations"); !sameBools(f, false, true) {
		t.Errorf("review_consolidations operative flags = %v, want [false true]: round and head match on "+
			"BOTH rows, so newest-wins is the only thing that separates them — the first row still signs "+
			"the pile as it was before the late report", f)
	}

	if got := strsOf(t, readAt(t, cs, 1, "operative"), "review_consolidations", "report"); len(got) != 1 ||
		got[0] != "consolidated again, over both reports" {
		t.Errorf("operative review_consolidations = %v, want just the re-run", got)
	}

	// And the flag agrees with the gate in this direction too: the re-run signed
	// the current pile, so the close the fixture's test saw refused now goes
	// through.
	verifyPass(t, cs, 1)
	if closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "n"}); closed["ok"] != true {
		t.Errorf("review_close = %v, want the ship to go through once the newest consolidation signs the pile", closed)
	}
}

// TestTaskReadDecisionsCarryShippedAtHeadNotAPerRowFlag pins the decision
// section's shape: the ship gate is over MAX(review_decisions.id), not per
// row, so there is no per-row operative flag to give. The envelope carries
// shipped_at_head instead, and no decision is ever filtered out.
func TestTaskReadDecisionsCarryShippedAtHeadNotAPerRowFlag(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	twoRoundsOneHead(t, cs, 1)

	for _, detail := range []string{"operative", "full", "manifest"} {
		env := readAt(t, cs, 1, detail)
		rows := rowsOf(t, env, "review_decisions")
		if len(rows) != 2 {
			t.Fatalf("detail=%s review_decisions = %d rows, want both decisions — decisions are never filtered", detail, len(rows))
		}
		for i, row := range rows {
			if _, present := row["operative"]; present {
				t.Errorf("detail=%s review_decisions[%d] carries an `operative` flag: the gate is over "+
					"MAX(id), so a per-row flag would invent a second definition", detail, i)
			}
		}
		if shipped, ok := env["shipped_at_head"].(bool); !ok || !shipped {
			t.Errorf("detail=%s shipped_at_head = %v, want true (the last decision is a ship at the current head)", detail, env["shipped_at_head"])
		}
	}

	// Move the head: the ship is voided, and shipped_at_head must say so while
	// both decision rows stay in the payload.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "failing v2"})
	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if shipped, ok := env["shipped_at_head"].(bool); !ok || shipped {
		t.Errorf("shipped_at_head after the head moved = %v, want false", env["shipped_at_head"])
	}
	if rows := section(t, env, "review_decisions"); len(rows) != 2 {
		t.Errorf("review_decisions after the head moved = %d rows, want both — decisions are never superseded row-wise", len(rows))
	}
}

// TestTaskReadStageLogIsNeverFiltered pins the section that breaks
// unification: nothing in stage_log is ever superseded — it IS the head. It
// carries no operative flag at any detail level and keeps every row under
// detail=operative. Cutting it is "not asked for" (sections), never "stale".
func TestTaskReadStageLogIsNeverFiltered(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	var head float64
	for _, detail := range []string{"operative", "full", "manifest"} {
		env := readAt(t, cs, 1, detail)
		rows := rowsOf(t, env, "stage_log")
		if len(rows) != 5 {
			t.Fatalf("detail=%s stage_log = %d rows, want all 5 — no gate calls a stage_log row stale", detail, len(rows))
		}
		for i, row := range rows {
			if _, present := row["operative"]; present {
				t.Errorf("detail=%s stage_log[%d] carries an `operative` flag: nothing here is superseded", detail, i)
			}
			if id := num(t, row, "id"); id <= 0 {
				t.Errorf("detail=%s stage_log[%d].id = %v, want the row id (StageEvent gains ID so a caller can verify stage_head)", detail, i, id)
			}
		}
		h := num(t, env, "stage_head")
		if last := num(t, rows[len(rows)-1], "id"); last != h {
			t.Errorf("detail=%s stage_head = %v but the last stage_log id is %v — the head must be RETURNED, not inferred", detail, h, last)
		}
		if head == 0 {
			head = h
		} else if h != head {
			t.Errorf("detail=%s stage_head = %v, want %v at every level", detail, h, head)
		}
	}
}

// TestTaskReadFlagPlacementPerDetailLevel pins A4 for every gate-bearing
// section at once: `operative` is ABSENT under detail=operative — there every
// returned row is operative by construction, so the flag would be uniformly true,
// which is noise and bytes — and PRESENT under detail=manifest, which is a level
// the flag has to reach because manifest-first is the flow the tool description
// recommends. The two existing absence assertions cover only the sections whose
// struct has no Freshness field at all (stage_log, review_decisions), so they
// cannot regress and were never guarding this.
func TestTaskReadFlagPlacementPerDetailLevel(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)
	// A declaration at the CURRENT head, so review_scopes has an operative row
	// too — the fixture leaves its only one behind at the old head.
	if env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"}); env["ok"] != true {
		t.Fatalf("review_scope at the current head not ok: %v", env)
	}

	gateBearing := []string{"drift_checks", "verify_runs", "review_scopes", "review_reports", "review_consolidations"}

	op := readAt(t, cs, 1, "operative")
	for _, sect := range gateBearing {
		rows := rowsOf(t, op, sect)
		if len(rows) == 0 {
			t.Fatalf("operative %s is empty — the fixture must leave an operative row in every "+
				"gate-bearing section, or the absence below holds for the wrong reason", sect)
		}
		for i, row := range rows {
			if v, present := row["operative"]; present {
				t.Errorf("detail=operative %s[%d] carries operative = %v: every row returned at this "+
					"level is operative by construction, so the flag is a uniformly-true field on every "+
					"row of every history (A4)", sect, i, v)
			}
		}
	}

	// flags() fatals on a row with no flag, so reading it at manifest IS the
	// presence assertion.
	man := readAt(t, cs, 1, "manifest")
	for _, sect := range gateBearing {
		if f := flags(t, man, sect); len(f) == 0 {
			t.Errorf("manifest %s is empty — the fixture records rows in every gate-bearing section", sect)
		}
	}
}

// ---------------------------------------------------------------------------
// criterion 2 — manifest mode
// ---------------------------------------------------------------------------

// TestTaskReadManifestOmitsBodiesAndCountsBytes pins manifest mode: the
// verbatim bodies are ABSENT and replaced by a byte count, and the rows
// themselves are all still there (manifest omits bodies, not rows — it is the
// shape of the task).
func TestTaskReadManifestOmitsBodiesAndCountsBytes(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	// An em-dash in the brief, so brief_bytes below is a BYTE count and not a
	// character count — len(brief) and len([]rune(brief)) differ here.
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask — in full."})
	headMovedRounds(t, cs, 1)

	full := readAt(t, cs, 1, "full")
	man := readAt(t, cs, 1, "manifest")

	for _, tc := range []struct{ sect, body string }{
		{"stage_log", "evidence"},
		{"drift_checks", "report"},
		{"verify_runs", "evidence"},
		{"verify_runs", "residual"},
		{"review_scopes", "declared"},
		{"review_reports", "report"},
		{"review_decisions", "notes"},
		{"review_consolidations", "report"},
	} {
		fullRows := rowsOf(t, full, tc.sect)
		manRows := rowsOf(t, man, tc.sect)
		if len(fullRows) != len(manRows) {
			t.Fatalf("manifest %s = %d rows, full = %d: manifest omits BODIES, not rows", tc.sect, len(manRows), len(fullRows))
		}
		for i := range fullRows {
			body, ok := fullRows[i][tc.body].(string)
			if !ok {
				t.Fatalf("full %s[%d].%s = %v, want a string body", tc.sect, i, tc.body, fullRows[i][tc.body])
			}
			if v, present := manRows[i][tc.body]; present {
				t.Errorf("manifest %s[%d] still carries %q = %q — the body KEY must be absent. "+
					"ReviewConsolidation.Report has no omitempty, so reusing the struct serialises \"\", "+
					"which a reader cannot tell from a genuinely empty body", tc.sect, i, tc.body, v)
			}
			count := tc.body + "_bytes"
			if got := num(t, manRows[i], count); int(got) != len(body) {
				t.Errorf("manifest %s[%d].%s = %v, want %d (the byte length of the omitted body)", tc.sect, i, count, got, len(body))
			}
		}
	}

	// The brief is a body too.
	brief, ok := full["brief"].(string)
	if !ok || brief == "" {
		t.Fatalf("full brief = %v, want the composed brief", full["brief"])
	}
	if v, present := man["brief"]; present {
		t.Errorf("manifest still carries brief = %q, want the key absent", v)
	}
	if got := num(t, man, "brief_bytes"); int(got) != len(brief) {
		t.Errorf("manifest brief_bytes = %v, want %d", got, len(brief))
	}
}

// TestTaskReadManifestRowIsNotAnEmptyBody pins the hazard the design names by
// file: a body-omitting reader that reuses the struct emits `"name_status": ""`
// for a row whose name_status is genuinely empty AND for every row in manifest
// mode. The two must stay distinguishable — manifest never emits the key, and
// its zero byte count is what says "empty".
func TestTaskReadManifestRowIsNotAnEmptyBody(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	// The fixture's scope was declared with numstat only, so name_status is
	// genuinely "" — the reference case.
	full := readAt(t, cs, 1, "full")
	fullScope := rowsOf(t, full, "review_scopes")[0]
	ns, present := fullScope["name_status"]
	if !present {
		t.Fatalf("full review_scopes[0] has no name_status (keys: %v)", keysOf(fullScope))
	}
	if ns != "" {
		t.Fatalf("full review_scopes[0].name_status = %q, want the genuinely empty declaration", ns)
	}

	manScope := rowsOf(t, readAt(t, cs, 1, "manifest"), "review_scopes")[0]
	if v, present := manScope["name_status"]; present {
		t.Errorf("manifest review_scopes[0].name_status = %q is present: a manifest row would then be "+
			"indistinguishable from the genuinely empty body above", v)
	}
	if got := num(t, manScope, "name_status_bytes"); got != 0 {
		t.Errorf("manifest review_scopes[0].name_status_bytes = %v, want 0", got)
	}
}

// TestTaskReadManifestKeepsTheShapeFields pins what manifest must still carry
// (criterion 2): counts, ids, verdicts, checker names and rounds, so an agent
// can see the shape and then fetch only what it needs.
func TestTaskReadManifestKeepsTheShapeFields(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	man := readAt(t, cs, 1, "manifest")
	for _, tc := range []struct {
		sect   string
		fields []string
	}{
		{"stage_log", []string{"id", "from_stage", "to_stage", "created_at"}},
		{"drift_checks", []string{"verdict", "stage_log_id", "created_at"}},
		{"verify_runs", []string{"tier", "verdict", "stage_log_id", "created_at"}},
		{"review_scopes", []string{"class", "roster", "stage_log_id", "created_at"}},
		{"review_reports", []string{"id", "round", "checker", "verdict", "stage_log_id", "created_at"}},
		{"review_decisions", []string{"round", "decision", "stage_log_id", "created_at"}},
		{"review_consolidations", []string{"round", "proposal", "stage_log_id", "reports_head", "created_at"}},
	} {
		rows := rowsOf(t, man, tc.sect)
		if len(rows) == 0 {
			t.Fatalf("manifest %s is empty — the fixture records rows in every section", tc.sect)
		}
		for _, f := range tc.fields {
			if _, present := rows[0][f]; !present {
				t.Errorf("manifest %s[0] is missing %q (keys: %v)", tc.sect, f, keysOf(rows[0]))
			}
		}
	}
}

// ---------------------------------------------------------------------------
// criterion 1 + 6 — the parameters themselves
// ---------------------------------------------------------------------------

// TestTaskReadDetailRefusesUnknownLevel pins that the enum is validated, not
// silently defaulted: a guessed level names the legal values back rather than
// returning a payload the caller did not ask for.
func TestTaskReadDetailRefusesUnknownLevel(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	isErr, text := callResult(t, cs, "task_read", map[string]any{"task_id": 1, "detail": "summary"})
	if !isErr {
		t.Fatalf("detail=summary was accepted: %s", text)
	}
	if !strings.Contains(text, "detail") {
		t.Errorf("refusal = %q, want it to name the offending parameter", text)
	}
	if strings.Contains(text, "additional properties") {
		t.Errorf("refusal = %q: detail must be a DECLARED parameter with an enum, not an unknown one", text)
	}
}

// TestTaskReadSectionsRefusesUnknownName pins the item-level enum: a plausible
// wrong name ("reports" for "review_reports") must be refused, not silently
// return nothing.
func TestTaskReadSectionsRefusesUnknownName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	isErr, text := callResult(t, cs, "task_read", map[string]any{"task_id": 1, "sections": []string{"reports"}})
	if !isErr {
		t.Fatalf("sections=[reports] was accepted: %s", text)
	}
	if !strings.Contains(text, "sections") {
		t.Errorf("refusal = %q, want it to name the offending parameter", text)
	}
	if strings.Contains(text, "additional properties") {
		t.Errorf("refusal = %q: sections must be a DECLARED parameter with an item enum", text)
	}
}

// TestTaskReadSectionsRefusesAnEmptyList pins that selecting NOTHING is not a
// request for everything. `sections: []` is the shape a caller lands on when it
// builds the list programmatically and the list comes out empty; taken as an
// omitted field it returns the maximal payload — measured at 319 KB on task 81,
// the exact read this task exists to bound. MinItems on the array is what makes
// it a refusal the SDK raises before the handler, which is the same philosophy
// the enums are declared for.
func TestTaskReadSectionsRefusesAnEmptyList(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	isErr, text := callResult(t, cs, "task_read", map[string]any{"task_id": 1, "sections": []string{}})
	if !isErr {
		t.Fatalf("sections=[] was accepted and answered with %d bytes: an empty selection asks for nothing, "+
			"so returning every section is the unbounded read wearing a scoping parameter", len(text))
	}
	if !strings.Contains(text, "sections") {
		t.Errorf("refusal = %q, want it to name the offending parameter", text)
	}
	if strings.Contains(text, "additional properties") {
		t.Errorf("refusal = %q: sections must be refused for being EMPTY, not for being unknown", text)
	}

	// And the refusal is declared, not incidental — an agent reading the schema
	// has to see the constraint before it sends the call.
	read, ok := advertised(t, cs)["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}
	if !strings.Contains(string(mustJSON(t, toolSchema(t, read))), `"minItems"`) {
		t.Errorf("task_read's sections schema declares no minItems: %s", mustJSON(t, toolSchema(t, read)))
	}
}

// mustJSON re-marshals a decoded schema for a failure message.
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// TestTaskReadOmittedDetailIsOperative pins the schema default: a caller that
// passes nothing gets exactly the operative read — the whole win of criterion 1
// lands without the caller knowing the parameter exists.
func TestTaskReadOmittedDetailIsOperative(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	omitted := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	explicit := readAt(t, cs, 1, "operative")
	a, _ := json.Marshal(omitted)
	b, _ := json.Marshal(explicit)
	if string(a) != string(b) {
		t.Errorf("an omitted detail is not the operative read:\nomitted:  %s\noperative: %s", a, b)
	}

	full := readAt(t, cs, 1, "full")
	c, _ := json.Marshal(full)
	if string(a) == string(c) {
		t.Errorf("the default read equals detail=full — the default must omit the superseded rows")
	}
}

// TestTaskReadSectionsNarrowsThePayload pins the section selector: only the
// asked-for sections come back, and the identity fields stay so the reply is
// still a readable task.
func TestTaskReadSectionsNarrowsThePayload(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	headMovedRounds(t, cs, 1)

	env := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": 1, "sections": []string{"review_reports"}})
	if env["ok"] != true {
		t.Fatalf("task_read with sections not ok: %v", env)
	}
	if rows := section(t, env, "review_reports"); len(rows) == 0 {
		t.Errorf("review_reports = %v, want the operative rows", rows)
	}
	for _, absent := range []string{
		"brief", "brief_addenda", "stage_log", "drift_checks", "verify_runs",
		"review_scopes", "review_decisions", "review_consolidations",
	} {
		if v, present := env[absent]; present {
			t.Errorf("sections=[review_reports] still returned %q = %v", absent, v)
		}
	}
	for _, kept := range []string{"task_id", "status", "stage", "stage_head", "operative_round"} {
		if _, present := env[kept]; !present {
			t.Errorf("sections=[review_reports] dropped the identity field %q (keys: %v)", kept, keysOf(env))
		}
	}
}

// TestToolsAdvertiseTheNewParameters pins criterion 6: the tool description
// and the advertised input schema are the ONLY documentation an agent sees, so
// the parameters have to be discoverable there — the manifest-first flow only
// happens if the description says so, and an item-level enum is what turns a
// wrong section name into a naming-the-legal-values error instead of a silently
// empty payload.
func TestToolsAdvertiseTheNewParameters(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	byName := advertised(t, cs)

	read, ok := byName["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}
	for _, want := range []string{"manifest", "operative", "full", "sections", "stage head"} {
		if !strings.Contains(read.Description, want) {
			t.Errorf("task_read description does not mention %q: %q", want, read.Description)
		}
	}

	// Marshal back to JSON so the assertion does not depend on how the client
	// decoded the schema.
	raw, err := json.Marshal(read.InputSchema)
	if err != nil {
		t.Fatalf("marshal task_read input schema: %v", err)
	}
	schema := string(raw)
	for _, want := range []string{
		`"detail"`, `"sections"`, `"enum"`, `"default"`,
		`"manifest"`, `"operative"`, `"full"`,
		`"brief"`, `"brief_addenda"`, `"stage_log"`, `"drift_checks"`, `"verify_runs"`,
		`"review_scopes"`, `"review_reports"`, `"review_decisions"`, `"review_consolidations"`,
	} {
		if !strings.Contains(schema, want) {
			t.Errorf("task_read input schema does not declare %s: %s", want, schema)
		}
	}

	list, ok := byName["task_list"]
	if !ok {
		t.Fatalf("task_list is not advertised")
	}
	if !strings.Contains(list.Description, "lane") {
		t.Errorf("task_list description does not mention the lane parameter: %q", list.Description)
	}
}

// TestToolsSayManifestCarriesTheOperativeFlag pins criterion 6 on the one fact
// the description gets wrong. The flag is emitted at manifest as well as full —
// apply (freshness.go) sets it whenever detail is not operative — but both
// descriptions attribute it to full alone. An agent planning from them concludes
// it must pay for detail=full to see which rows are live, which is the 331 KB
// read this task exists to prevent, reached by reading the documentation
// correctly.
func TestToolsSayManifestCarriesTheOperativeFlag(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	read, ok := advertised(t, cs)["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}

	for _, tc := range []struct{ what, desc, from, to string }{
		{"the task_read description", read.Description, "manifest = ", "operative = the DEFAULT"},
		{"the detail parameter", propDescription(t, toolSchema(t, read), "detail"), "manifest (", "), operative ("},
	} {
		clause := levelClause(t, tc.desc, tc.from, tc.to)
		if !strings.Contains(clause, "operative") {
			t.Errorf("%s's manifest clause is %q — it never says a manifest row carries `operative` too, "+
				"so the flag reads as full's alone and an agent buys the full payload to learn which rows "+
				"the gates still consult", tc.what, clause)
		}
	}
}

// TestToolsSizeClaimsSurviveTheMeasuredCorpus pins criterion 6 on the SIZES the
// descriptions promise. The verify run measured all 87 live tasks and falsified
// two of them, so each clause is held to a claim the corpus cannot contradict:
// what the payload scales WITH, or a saving with its condition named. The
// numbers live in the failure messages on purpose — an author rewording this
// prose has no other way to learn which shapes of claim the data already
// refuted.
func TestToolsSizeClaimsSurviveTheMeasuredCorpus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	byName := advertised(t, cs)

	read, ok := byName["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}

	// The manifest clause: measured 847 B – 11,108 B across 87 tasks, so no
	// fixed byte figure holds, and the corpus only grows. What does hold is the
	// scaling law — ~236 B per history row, independent of body size.
	manifest := strings.ToLower(levelClause(t, read.Description, "manifest = ", "operative = the DEFAULT"))
	if strings.Contains(manifest, "a few kb") {
		t.Errorf("the manifest clause still promises a fixed size (%q). Measured across 87 tasks: 847 B – 11,108 B, "+
			"12/87 over 5 KB, and the tail grows with the corpus — task 60 has the SMALLEST full of the big tasks "+
			"(82 KB) and the LARGEST manifest (47 rows). Say what the size scales with instead", manifest)
	}
	if !containsAny(manifest, "per row", "per history row", "row count", "number of rows", "many rows") {
		t.Errorf("the manifest clause never says what its size scales with (%q). It tracks ROW COUNT at ~236 B/row, "+
			"not body size: measured max 11,108 B on the 47-row task, 9,276 B on the 322 KB one. A reader who thinks "+
			"it scales with the bodies cannot predict what a manifest read costs", manifest)
	}

	// The operative clause: min 44.06%, p50 99.5%, max 104.8% of full. An
	// unconditioned ratio is false for the median task, and nothing in the
	// corpus reaches a third, let alone a fifth. The saving is structural —
	// non-operative rows only exist once rounds have closed.
	operative := strings.ToLower(levelClause(t, read.Description, "operative = the DEFAULT", "full = every row"))
	if floor := firstOf(operative, "a fifth", "a quarter", "a third", "a tenth"); floor != "" {
		t.Errorf("the operative clause promises a reduction to %q (%q), which no task reaches. Measured op%%full over "+
			"87 tasks: min 44.06%%, p50 99.5%%, max 104.8%% — the floor is a HALF, hit only by the most-superseded "+
			"tasks", floor, operative)
	}
	if !containsAny(operative, "closed round", "first round", "superseded") {
		t.Errorf("the operative clause states a saving without its condition (%q). p50 is 99.5%% of full — the median "+
			"task saves NOTHING, because non-operative rows only exist once there have been rounds to supersede "+
			"them. By closed rounds: 0 → ~100%%, 1 → 98.4%% (n=52), 2 → 63.8%%, 3 → 54.1%%, 4 → 45.0%%. Condition the "+
			"claim the way the `full` clause conditions its own", operative)
	}

	// task_list's escape hatch — RETIRED by task 157. This block used to pin a
	// WARNING in the description ("lane:true unfiltered blows the ceiling, use
	// a status filter") because task_list had no row cap at all: the
	// description was the only thing standing between a caller and a reply a
	// real client refused. Task 157 closes the hatch itself — task_list now
	// gains `limit` (default 200) plus a byte trim run AFTER lane
	// decoration (task_list.go), so lane:true unfiltered against the same
	// 87-task corpus no longer reproduces the 58,486 B failure: it comes back
	// capped and declares the cap in `issues`, the same shape finding_list's
	// own fix (task 92) already gave that tool. A description warning about a
	// danger that no longer exists would be stale rather than protective, so
	// nothing here still asserts a "No row cap" escape-hatch clause —
	// tests/list_bounds_test.go's TestTaskListDescriptionNoLongerClaimsNoRowCap
	// pins the description's NEW claim (the `limit` param) instead.
	if _, ok := byName["task_list"]; !ok {
		t.Fatalf("task_list is not advertised")
	}
}

// containsAny reports whether s contains at least one of the alternatives — a
// description is prose, so a fact can be worded several ways and an assertion
// on ONE phrasing pins the wording rather than the fact.
func containsAny(s string, alternatives ...string) bool {
	return firstOf(s, alternatives...) != ""
}

// firstOf returns the first alternative s contains, or "" — the match itself,
// so a failure message can quote the offending phrase back.
func firstOf(s string, alternatives ...string) string {
	for _, a := range alternatives {
		if strings.Contains(s, a) {
			return a
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// criterion 5 — the brief is transmitted once
// ---------------------------------------------------------------------------

// TestTaskReadSendsTheBriefOnce pins that the default read carries the COMPOSED
// brief and not the addenda as well — today every addendum ships twice per read.
func TestTaskReadSendsTheBriefOnce(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "Part 1: solve X."})
	callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "Part 2: now solve Y."})

	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	brief, _ := env["brief"].(string)
	if !strings.Contains(brief, "Part 1: solve X.") || !strings.Contains(brief, "Part 2: now solve Y.") {
		t.Fatalf("brief = %q, want the composed brief", brief)
	}
	if v, present := env["brief_addenda"]; present {
		t.Errorf("the default read also returned brief_addenda = %v: the addendum text is already inside "+
			"the composed brief, so this ships it twice", v)
	}

	sel := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": 1, "sections": []string{"brief_addenda"}})
	addenda := rowsOf(t, sel, "brief_addenda")
	if len(addenda) != 1 || addenda[0]["text"] != "Part 2: now solve Y." {
		t.Errorf("sections=[brief_addenda] = %v, want the one addendum", sel["brief_addenda"])
	}
	if v, present := sel["brief"]; present {
		t.Errorf("sections=[brief_addenda] also returned the composed brief = %q — composed OR addenda, not both", v)
	}
}

// TestTaskReadBriefWithAddendaDegradesTheAddendaToTheirManifest pins criterion 5
// on the selection the default cannot reach: `sections: ["brief","brief_addenda"]`
// asks for both halves at once, and the composed brief already carries every
// addendum's text verbatim (store.ComposedBrief), so honouring both literally
// ships the addendum text twice — the duplication the criterion names, restored
// by the parameter meant to bound the payload. The brief keeps the text (its
// meaning must not depend on `sections`) and the addenda degrade to their
// manifest projection, which the reply declares in `issues` so the caller is not
// left guessing why `text` is gone.
func TestTaskReadBriefWithAddendaDegradesTheAddendaToTheirManifest(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "Part 1: solve X."})
	// An em-dash, so text_bytes is a BYTE count and not a character count.
	addendum := "Part 2: now solve Y — the second half of the ask."
	callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": addendum})

	env := callEnvelope(t, cs, "task_read", map[string]any{
		"task_id": 1, "sections": []string{"brief", "brief_addenda"}})
	if env["ok"] != true {
		t.Fatalf("task_read with both brief sections not ok: %v", env)
	}
	brief, _ := env["brief"].(string)
	if !strings.Contains(brief, "Part 1: solve X.") || !strings.Contains(brief, addendum) {
		t.Fatalf("brief = %q, want the composed brief — the brief key means the same thing whatever sections asks for", brief)
	}

	addenda := rowsOf(t, env, "brief_addenda")
	if len(addenda) != 1 {
		t.Fatalf("brief_addenda = %v, want the one addendum's row", env["brief_addenda"])
	}
	if v, present := addenda[0]["text"]; present {
		t.Errorf("brief_addenda[0] still carries text = %q while the composed brief carries it too: "+
			"that is the addendum transmitted twice in one reply", v)
	}
	for _, f := range []string{"seq", "text_bytes", "created_at"} {
		if _, present := addenda[0][f]; !present {
			t.Errorf("brief_addenda[0] is missing %q (keys: %v) — the degraded row still has to say what it dropped", f, keysOf(addenda[0]))
		}
	}
	if got := num(t, addenda[0], "text_bytes"); int(got) != len(addendum) {
		t.Errorf("brief_addenda[0].text_bytes = %v, want %d (bytes, not characters)", got, len(addendum))
	}

	iss, ok := env["issues"].([]any)
	if !ok || len(iss) == 0 {
		t.Fatalf("issues = %v, want the degradation declared", env["issues"])
	}
	if joined := strings.ToLower(strings.Join(strsIn(t, iss), " ")); !strings.Contains(joined, "brief_addenda") {
		t.Errorf("issues = %v, want brief_addenda's degradation named", env["issues"])
	}
}

// strsIn decodes a decoded JSON array as strings — for reading `issues`.
func strsIn(t *testing.T, arr []any) []string {
	t.Helper()
	out := []string{}
	for i, v := range arr {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("issues[%d] = %T, want a string", i, v)
		}
		out = append(out, s)
	}
	return out
}

// TestAmendBriefConfirmsWithoutEchoingTheBrief pins criterion 5's other half:
// the amend confirms what it appended instead of returning the whole composed
// brief back to the caller that just wrote it.
func TestAmendBriefConfirmsWithoutEchoingTheBrief(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	// An em-dash again: brief_bytes is what the caller budgets the next read
	// against, so it counts bytes, not characters.
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "Part 1: solve X — first half."})

	amend := callEnvelope(t, cs, "task_amend_brief", map[string]any{"task_id": 1, "text": "Part 2: now solve Y."})
	if amend["ok"] != true {
		t.Fatalf("task_amend_brief not ok: %v", amend)
	}
	if v, present := amend["brief"]; present {
		t.Errorf("task_amend_brief still echoes the composed brief (%d bytes) — it should confirm the append", len(v.(string)))
	}
	if id := num(t, amend, "task_id"); id != 1 {
		t.Errorf("task_id = %v, want 1", id)
	}
	if seq := num(t, amend, "seq"); seq != 1 {
		t.Errorf("seq = %v, want 1", seq)
	}
	composed, _ := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})["brief"].(string)
	if got := num(t, amend, "brief_bytes"); int(got) != len(composed) {
		t.Errorf("brief_bytes = %v, want %d (the composed brief's size, so the caller can budget)", got, len(composed))
	}
}

// ---------------------------------------------------------------------------
// criterion 4 — task_list's lean row
// ---------------------------------------------------------------------------

// TestTaskListLeanByDefault pins the lean row: the four lane fields — one of
// which, watch_command, is a ~250-byte shell one-liner derived from
// worktree_path — come back only when asked for. And nothing is hidden: the
// fix is a shape change, not a row cap.
func TestTaskListLeanByDefault(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	for _, s := range []string{"one", "two", "three"} {
		callEnvelope(t, cs, "task_create", map[string]any{"subject": s})
	}
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})

	laneFields := []string{"watch_command", "branch", "worktree_path", "dashboard_url"}

	lean := callEnvelope(t, cs, "task_list", map[string]any{})
	if c := num(t, lean, "count"); c != 3 {
		t.Fatalf("lean count = %v, want 3 — no task may be hidden", c)
	}
	leanRows := rowsOf(t, lean, "tasks")
	if len(leanRows) != 3 {
		t.Fatalf("lean tasks = %d rows, want 3", len(leanRows))
	}
	for i, row := range leanRows {
		for _, f := range laneFields {
			if v, present := row[f]; present {
				t.Errorf("lean tasks[%d] carries %q = %v, want the lane fields behind lane:true", i, f, v)
			}
		}
		for _, f := range []string{"task_id", "name", "subject", "status", "stage"} {
			if _, present := row[f]; !present {
				t.Errorf("lean tasks[%d] is missing %q (keys: %v)", i, f, keysOf(row))
			}
		}
	}

	// The fix is a shape change, so nothing was capped and there is nothing to
	// declare. A cap, if one is ever applied, has to say so here.
	if iss, ok := lean["issues"].([]any); !ok || len(iss) != 0 {
		t.Errorf("lean issues = %v, want an empty array — no cap was applied, so none is declared", lean["issues"])
	}

	withLane := callEnvelope(t, cs, "task_list", map[string]any{"lane": true})
	if c := num(t, withLane, "count"); c != 3 {
		t.Fatalf("lane:true count = %v, want 3", c)
	}
	started := rowsOf(t, withLane, "tasks")[0]
	for _, f := range laneFields {
		if _, present := started[f]; !present {
			t.Errorf("lane:true tasks[0] is missing %q (keys: %v)", f, keysOf(started))
		}
	}
	if started["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("lane:true dashboard_url = %v, want %s/#lane-1", started["dashboard_url"], testDashURL)
	}
}

// laneRowByID returns the task_list row whose task_id == id, failing if absent.
// task_list's order is not part of its contract, so lane assertions pick the row
// by id rather than by position.
func laneRowByID(t *testing.T, env map[string]any, id float64) map[string]any {
	t.Helper()
	for _, row := range rowsOf(t, env, "tasks") {
		if num(t, row, "task_id") == id {
			return row
		}
	}
	t.Fatalf("no task_list row with task_id %v", id)
	return nil
}

// TestTaskListLaneFieldsOnlyForOpenLanes pins task 87 (item 10): the open-lane
// predicate. worktree_path is written at task_start and NEVER cleared, so a task
// that once had a lane keeps a non-empty worktree_path after it leaves
// in_progress. The lane fields (branch/worktree_path/watch_command/dashboard_url)
// must ride only on an OPEN lane — worktree_path set AND status still
// in_progress — not on every task that was ever a lane. task_list.go:56 gates
// them on worktree_path alone today, so an abandoned ex-lane still leaks all
// four; RED until store.Task.LaneOpen() lands and task_list applies it.
func TestTaskListLaneFieldsOnlyForOpenLanes(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	// Two laned tasks in the same repo (the branch/worktree stem carries the id,
	// so the two lanes don't collide). Task 1 is then flipped to abandoned — an
	// UNGATED status flip (only completion is gated), which exercises the exact
	// defect: the predicate treats abandoned the same as completed, a
	// non-in_progress task that still has a worktree_path. Task 2 stays
	// in_progress as the regression guard.
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "abandoned ex-lane"})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "still open lane"})
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 2, "repo_path": repo})
	if env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "abandoned"}); env["ok"] != true {
		t.Fatalf("abandon task 1 not ok: %v", env)
	}

	laneFields := []string{"branch", "worktree_path", "watch_command", "dashboard_url"}

	list := callEnvelope(t, cs, "task_list", map[string]any{"lane": true})
	if c := num(t, list, "count"); c != 2 {
		t.Fatalf("count = %v, want 2 — the predicate must not hide a task, only drop its lane fields", c)
	}
	closed := laneRowByID(t, list, 1) // abandoned ex-lane
	open := laneRowByID(t, list, 2)   // still in_progress

	if closed["status"] != "abandoned" {
		t.Fatalf("task 1 status = %v, want abandoned (fixture precondition)", closed["status"])
	}
	// The defect: a closed lane must carry NONE of the lane affordances. Fails
	// today — task_list.go:56's worktree_path-alone gate leaks all four.
	for _, f := range laneFields {
		if v, present := closed[f]; present {
			t.Errorf("abandoned ex-lane carries %q = %v — a closed lane must offer no lane affordances (keys: %v)", f, v, keysOf(closed))
		}
	}
	// The regression guard: an OPEN in_progress lane still carries all four
	// (passes today and after the fix).
	for _, f := range laneFields {
		if _, present := open[f]; !present {
			t.Errorf("open in_progress lane is missing %q (keys: %v) — the fix must not strip open lanes", f, keysOf(open))
		}
	}
}

// ---------------------------------------------------------------------------
// criterion 1 — backward compatibility of the default reply
// ---------------------------------------------------------------------------

// TestTaskReadDefaultKeepsFieldNamesAndTypes pins criterion 1's compatibility
// clause: the default reply may omit superseded ROWS, but every field it still
// returns keeps its name and its type. New fields are additive.
func TestTaskReadDefaultKeepsFieldNamesAndTypes(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "still compatible", "brief": "the ask."})
	headMovedRounds(t, cs, 1)
	// A declaration at the CURRENT head, so every section of the default
	// (operative) reply has a row to type-check.
	if env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"}); env["ok"] != true {
		t.Fatalf("review_scope at the current head not ok: %v", env)
	}

	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if _, ok := env["task_id"].(float64); !ok {
		t.Errorf("task_id = %T, want a number", env["task_id"])
	}
	for _, f := range []string{"subject", "name", "status", "stage", "created_at", "updated_at", "brief", "next"} {
		if _, ok := env[f].(string); !ok {
			t.Errorf("%s = %v (%T), want a string", f, env[f], env[f])
		}
	}
	if env["subject"] != "still compatible" {
		t.Errorf("subject = %v, want the created subject", env["subject"])
	}

	for sect, fields := range map[string][]string{
		"stage_log":             {"from_stage", "to_stage", "evidence", "created_at"},
		"drift_checks":          {"verdict", "report", "created_at"},
		"verify_runs":           {"tier", "evidence", "residual", "verdict", "created_at"},
		"review_scopes":         {"class", "why", "declared", "name_status", "delta", "delta_name_status", "created_at"},
		"review_reports":        {"checker", "verdict", "report", "created_at"},
		"review_decisions":      {"decision", "notes", "created_at"},
		"review_consolidations": {"proposal", "report", "created_at"},
	} {
		rows := rowsOf(t, env, sect)
		if len(rows) == 0 {
			t.Fatalf("%s is empty — the fixture records rows in every section", sect)
		}
		for _, f := range fields {
			if _, ok := rows[0][f].(string); !ok {
				t.Errorf("%s[0].%s = %v (%T), want a string", sect, f, rows[0][f], rows[0][f])
			}
		}
	}
	for _, sect := range []string{"drift_checks", "verify_runs", "review_scopes", "review_reports", "review_decisions", "review_consolidations"} {
		row := rowsOf(t, env, sect)[0]
		if _, ok := row["stage_log_id"].(float64); !ok {
			t.Errorf("%s[0].stage_log_id = %v (%T), want a number", sect, row["stage_log_id"], row["stage_log_id"])
		}
	}
	if _, ok := rowsOf(t, env, "review_reports")[0]["round"].(float64); !ok {
		t.Error("review_reports[0].round is not a number")
	}
	if _, ok := rowsOf(t, env, "review_reports")[0]["id"].(float64); !ok {
		t.Error("review_reports[0].id is not a number")
	}
	if _, ok := rowsOf(t, env, "review_consolidations")[0]["reports_head"].(float64); !ok {
		t.Error("review_consolidations[0].reports_head is not a number")
	}
	if r := strList(t, rowsOf(t, env, "review_scopes")[0], "roster"); len(r) == 0 {
		t.Error("review_scopes[0].roster is not a non-empty array of strings")
	}
	if _, ok := rowsOf(t, env, "review_scopes")[0]["round"].(float64); !ok {
		t.Error("review_scopes[0].round is not a number")
	}
	if _, ok := env["issues"].([]any); !ok {
		t.Errorf("issues = %v (%T), want an array", env["issues"], env["issues"])
	}
}
