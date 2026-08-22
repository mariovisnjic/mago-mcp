package tests

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests define task 84's findings records: one task-scoped `findings`
// table with three tools (finding_record, finding_resolve, finding_list), a
// `findings` section on task_read, and tasks.repo_path so "what is still
// outstanding on this repo?" — the query no existing tool can answer — becomes
// one WHERE clause.
//
// The suite that exists before this file is entirely about GATE-BEARING
// histories, and every one of them is head-pinned: recorded at a stage head,
// superseded when the head moves, dropped at detail=operative. A finding is the
// first history that is NEITHER head-pinned NOR round-pinned, and pattern-
// matching the five existing ones is the single easiest way to get this task
// wrong — a finding pinned the way a review report is pinned vanishes from the
// default read at exactly the moment the next round needs it. That ruling is
// what the first three tests below hold, from three independent directions.
//
// The other load-bearing negative is the gate: an open finding must block
// NOTHING. TestAnOpenFindingBlocksNothing is the one test here whose whole
// point is proving something does not happen.

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// mustTool fails with the missing SURFACE rather than a transport error when the
// server advertises no such tool — which is the shape of every assertion below
// until task 84's three tools exist, and a far more useful red than "call
// finding_record: tool not found".
func mustTool(t *testing.T, cs *mcp.ClientSession, name string) {
	t.Helper()
	byName := advertised(t, cs)
	if _, ok := byName[name]; ok {
		return
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	t.Fatalf("the server advertises no %q tool. Task 84's surface is finding_record, finding_resolve and "+
		"finding_list (advertised: %v)", name, names)
}

// recordFinding calls finding_record and returns the reply envelope, ok or not —
// the refusal cases assert on it too.
func recordFinding(t *testing.T, cs *mcp.ClientSession, args map[string]any) map[string]any {
	t.Helper()
	mustTool(t, cs, "finding_record")
	return callEnvelope(t, cs, "finding_record", args)
}

// findingIDOf reads the new row's id out of a finding_record reply. Either name
// is accepted — dispatch_open's `dispatch_id` is the repo's convention and `id`
// the obvious alternative — because what the criteria need is that an id comes
// back at all: finding_resolve is keyed on it.
func findingIDOf(t *testing.T, env map[string]any) float64 {
	t.Helper()
	for _, k := range []string{"finding_id", "id"} {
		if v, ok := env[k].(float64); ok {
			return v
		}
	}
	t.Fatalf("finding_record returned no finding id (keys: %v) — finding_resolve is keyed on it, so the id "+
		"has to come back the way dispatch_open returns dispatch_id", keysOf(env))
	return 0
}

// openFinding records one finding with the full criterion-1 payload — task,
// round, seat, title, narrated failure, file:line citation and triage class —
// and returns its id. `extra` overrides any field.
func openFinding(t *testing.T, cs *mcp.ClientSession, id float64, title string, extra map[string]any) float64 {
	t.Helper()
	args := map[string]any{
		"task_id":   id,
		"seat":      "security",
		"title":     title,
		"narrative": title + ": the reply is built without a row cap, then a client with a token ceiling refuses it",
		"citation":  "internal/tools/task_read.go:165",
		"class":     "defect",
	}
	for k, v := range extra {
		args[k] = v
	}
	env := recordFinding(t, cs, args)
	if env["ok"] != true {
		t.Fatalf("finding_record(%q) not ok: %v", title, env)
	}
	return findingIDOf(t, env)
}

// resolveFinding calls finding_resolve and returns the reply envelope, ok or not.
func resolveFinding(t *testing.T, cs *mcp.ClientSession, args map[string]any) map[string]any {
	t.Helper()
	mustTool(t, cs, "finding_resolve")
	return callEnvelope(t, cs, "finding_resolve", args)
}

// listFindings calls finding_list and returns the envelope plus its rows. The
// count is read here on every call, because criterion 2's bound is "the count is
// always returned" — a list that hides rows silently is the defect task 83 fixed
// on task_list.
func listFindings(t *testing.T, cs *mcp.ClientSession, args map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	mustTool(t, cs, "finding_list")
	env := callEnvelope(t, cs, "finding_list", args)
	if env["ok"] != true {
		t.Fatalf("finding_list(%v) not ok: %v", args, env)
	}
	rows := rowsOf(t, env, "findings")
	if c := num(t, env, "count"); int(c) != len(rows) {
		t.Errorf("finding_list(%v) count = %v but returned %d rows: the count is what tells a caller nothing "+
			"was hidden, so it must equal the rows returned — and a cap, if one is ever applied, is declared "+
			"in `issues` (the task_list pattern, criterion 4 of task 83)", args, c, len(rows))
	}
	if iss, ok := env["issues"].([]any); !ok || len(iss) != 0 {
		t.Errorf("finding_list(%v) issues = %v, want an empty array — no cap was applied here, so none is "+
			"declared; a SILENT row cap is the one thing this list may not do", args, env["issues"])
	}
	return env, rows
}

// readWithSections is task_read narrowed to named sections. A section name that
// is not in the schema's item enum is refused by the SDK BEFORE the handler
// runs, so callEnvelope cannot decode the reply — hence callResult plus a
// failure that names where the list lives.
func readWithSections(t *testing.T, cs *mcp.ClientSession, id float64, detail string, sections ...string) map[string]any {
	t.Helper()
	args := map[string]any{"task_id": id, "sections": sections}
	if detail != "" {
		args["detail"] = detail
	}
	isErr, text := callResult(t, cs, "task_read", args)
	if isErr {
		t.Fatalf("task_read sections=%v was refused: %s\n"+
			"a selectable section is one entry in readSections (internal/tools/task_read.go:27-30), which "+
			"single-sources the schema's item enum, the description prose and the default selection", sections, text)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatalf("task_read sections=%v: decode reply: %v\nraw: %s", sections, err, text)
	}
	if env["ok"] != true {
		t.Fatalf("task_read sections=%v not ok: %v", sections, env)
	}
	return env
}

// titlesOf lists a findings section's titles, sorted, for order-independent
// set assertions.
func titlesOf(t *testing.T, env map[string]any) []string {
	t.Helper()
	got := append([]string{}, strsOf(t, env, "findings", "title")...)
	sort.Strings(got)
	return got
}

// listTitles is titlesOf over a finding_list reply's rows.
func listTitles(t *testing.T, rows []map[string]any) []string {
	t.Helper()
	out := make([]string, 0, len(rows))
	for i, row := range rows {
		s, ok := row["title"].(string)
		if !ok {
			t.Fatalf("findings[%d].title = %v, want a string (keys: %v)", i, row["title"], keysOf(row))
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// repoDir makes an existing absolute directory to pass as repo_path — taskStart
// os.Stats it.
func repoDir(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	return dir
}

// startLaneIn opens a task's lane in a NAMED repo, so the repo a finding belongs
// to is a value the test controls — startLane's t.TempDir() cannot be scoped by.
func startLaneIn(t *testing.T, cs *mcp.ClientSession, id float64, repo string) {
	t.Helper()
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": id, "repo_path": repo})
	if env["ok"] != true {
		t.Fatalf("task_start in %s not ok: %v", repo, env)
	}
}

// closedRoundsAtOneHead closes n review rounds at ONE stage head — a `revise`
// needs no code change, so every round lives at the head the red→green move
// created. n-1 revises then a ship, which is how a task with several rounds
// actually ends. With n closed rounds the round in progress is n+1 and EMPTY,
// while operative_round is n: round n's reports are still at the current head.
// That is the state the round-pinning assertion needs, and it is task 83's own
// end state (21 findings across rounds 1-3, operative_round 3).
func closedRoundsAtOneHead(t *testing.T, cs *mcp.ClientSession, id float64, n int) {
	t.Helper()
	toGreen(t, cs, id)
	driftPass(t, cs, id)
	for r := 1; r <= n; r++ {
		for _, c := range store.ValidCheckers {
			env := callEnvelope(t, cs, "review_report", map[string]any{
				"task_id": id, "checker": c, "verdict": "pass",
				"report": fmt.Sprintf("round %d report from %s", r, c)})
			if env["ok"] != true {
				t.Fatalf("round %d review_report %s not ok: %v", r, c, env)
			}
		}
		decision := "revise"
		if r == n {
			decision = "ship"
		}
		if env := callEnvelope(t, cs, "review_consolidate", map[string]any{
			"task_id": id, "proposal": decision,
			"report": fmt.Sprintf("round %d consolidation", r)}); env["ok"] != true {
			t.Fatalf("round %d review_consolidate not ok: %v", r, env)
		}
		if decision == "ship" {
			verifyPass(t, cs, id)
		}
		if env := callEnvelope(t, cs, "review_close", map[string]any{
			"task_id": id, "decision": decision,
			"notes": fmt.Sprintf("round %d %s", r, decision)}); env["ok"] != true {
			t.Fatalf("round %d review_close not ok: %v", r, env)
		}
	}
}

// ---------------------------------------------------------------------------
// the central ruling — a finding is NOT head-pinned and NOT round-pinned
// ---------------------------------------------------------------------------

// TestFindingSurvivesAHeadMove is the first half of the ruling every other
// history contradicts: each of the five gate-bearing ones is pinned to a stage
// head, so a head move makes it non-operative and apply() DROPS it at
// detail=operative. A finding must not be pinned that way. No gate consults it —
// the brief forbids gating on it — so there is no head at which it stops being
// consulted, and a finding that disappeared when the code moved would vanish
// exactly when the next round needs to check it off.
func TestFindingSurvivesAHeadMove(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	toGreen(t, cs, 1)

	h1 := num(t, readAt(t, cs, 1, "full"), "stage_head")
	openFinding(t, cs, 1, "unbounded file count", map[string]any{"round": 1, "seat": "validity"})

	at := readWithSections(t, cs, 1, "", "findings")
	rows := rowsOf(t, at, "findings")
	if len(rows) != 1 {
		t.Fatalf("findings = %d rows at the head it was recorded on, want 1", len(rows))
	}
	if v, present := rows[0]["stage_log_id"]; present {
		t.Errorf("a findings row carries stage_log_id = %v. A finding has no head column: `round` and `seat` "+
			"are PROVENANCE and `status` is the only key the read path filters on (design §2). A stage_log_id "+
			"is how the other five histories go stale, and the design rules that out for this one", v)
	}

	// The head moves. Every gate-bearing row recorded above is superseded from
	// here on; the finding must not be.
	callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "red", "evidence": "failing tests for the next cycle"})

	for _, detail := range []string{"operative", "full", "manifest"} {
		env := readWithSections(t, cs, 1, detail, "findings")
		if h2 := num(t, env, "stage_head"); h2 == h1 {
			t.Fatalf("the fixture did not move the head (still %v) — nothing below is asserted without the move", h2)
		}
		if got := len(rowsOf(t, env, "findings")); got != 1 {
			t.Errorf("detail=%s returned %d findings after the head moved, want the 1 recorded before it. "+
				"A finding is NOT head-pinned: pattern-matching the five gate-bearing histories makes it "+
				"non-operative at the new head and apply() then drops it at detail=operative — the default "+
				"read — hiding the outstanding note at the moment it matters most (design §2, criterion 5)",
				detail, got)
		}
	}
}

// TestFindingsFromEveryRoundSurviveTheOperativeRead is the second half: not
// round-pinned either. roundAtHead keeps only rows whose round == operative_round,
// and the design MEASURED what that would do to real data — task 83's 21
// findings span rounds 1-3 with operative_round 3, so a round filter drops 15 of
// 21 out of a default read of the very task that produced them. `round` is
// recorded (criterion 1 asks for it) and nothing filters on it.
func TestFindingsFromEveryRoundSurviveTheOperativeRead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	closedRoundsAtOneHead(t, cs, 1, 3)

	for r := 1; r <= 3; r++ {
		openFinding(t, cs, 1, fmt.Sprintf("raised in round %d", r),
			map[string]any{"round": r, "seat": "consolidator", "class": "latent-note"})
	}

	env := readWithSections(t, cs, 1, "", "findings")
	if r := num(t, env, "operative_round"); r != 3 {
		t.Fatalf("operative_round = %v, want 3 — the fixture must leave the three rounds' reports at one head, "+
			"or a round filter has nothing to discriminate and the assertion below holds vacuously", r)
	}
	want := []string{"raised in round 1", "raised in round 2", "raised in round 3"}
	if got := titlesOf(t, env); !sameStrings(got, want) {
		t.Errorf("the default (operative) read returned findings %v, want all three %v. A finding is NOT "+
			"round-pinned: keying it the way review_reports is keyed (roundAtHead — round AND head) keeps only "+
			"the operative round's, and the design measured that on real data — 15 of task 83's own 21 "+
			"findings filtered out of its default read (design §2)", got, want)
	}

	// The round IS recorded — provenance, criterion 1 — it is just never a filter.
	byTitle := map[string]float64{}
	for _, row := range rowsOf(t, env, "findings") {
		title, _ := row["title"].(string)
		byTitle[title] = num(t, row, "round")
	}
	for r := 1; r <= 3; r++ {
		title := fmt.Sprintf("raised in round %d", r)
		if byTitle[title] != float64(r) {
			t.Errorf("findings row %q carries round = %v, want %d — the round the finding was raised in is "+
				"recorded provenance (criterion 1), even though nothing filters on it", title, byTitle[title], r)
		}
	}
}

// TestFindingsCarryNoOperativeFlagAtAnyLevel is the third direction, and the
// cheapest one to get wrong: embedding store.Freshness in the findings struct
// the way the other five embed it. `operative` is documented (manifest.go:27-31)
// as "whether the gates still consult it at the CURRENT head" — no gate consults
// a finding, so the flag would be uniformly false, and on the five gate-bearing
// histories a false flag means "superseded, ignore it": the exact inverse of
// criterion 5. Absent at ALL THREE levels, where every gate-bearing history
// carries it at two of the three.
func TestFindingsCarryNoOperativeFlagAtAnyLevel(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	closedRoundsAtOneHead(t, cs, 1, 1)
	openFinding(t, cs, 1, "a note that outlived the round", map[string]any{"round": 1, "class": "latent-note"})

	for _, detail := range []string{"manifest", "operative", "full"} {
		env := readWithSections(t, cs, 1, detail, "findings", "review_reports")

		rows := rowsOf(t, env, "findings")
		if len(rows) == 0 {
			t.Fatalf("detail=%s returned no findings — the fixture records one, so the absence below would "+
				"hold for the wrong reason", detail)
		}
		for i, row := range rows {
			if v, present := row["operative"]; present {
				t.Errorf("detail=%s findings[%d] carries operative = %v. A finding never carries the flag: it "+
					"would mean something different from what manifest.go:27-31 documents, and on the five "+
					"gate-bearing histories `false` reads as \"superseded, ignore it\" — said of an OUTSTANDING "+
					"finding that is the inverse of criterion 5 (design §2)", detail, i, v)
			}
		}

		// Discrimination: the flag machinery still works. A gate-bearing sibling in
		// the SAME reply carries it at manifest and full — without this the absence
		// above would also pass if `operative` stopped being emitted anywhere.
		reports := rowsOf(t, env, "review_reports")
		if len(reports) == 0 {
			t.Fatalf("detail=%s returned no review_reports — the discrimination check needs one", detail)
		}
		_, flagged := reports[0]["operative"]
		if detail != "operative" && !flagged {
			t.Errorf("detail=%s review_reports[0] carries no `operative` flag (keys: %v) — the findings absence "+
				"above is then not evidence of anything, because nothing is flagged at this level",
				detail, keysOf(reports[0]))
		}
	}
}

// ---------------------------------------------------------------------------
// criterion 5 — a finding outlives its task
// ---------------------------------------------------------------------------

// TestFindingSurvivesItsTaskCompletingAndCanBeRecordedAfter is criterion 5 done
// as the exact round trip the design names, plus the half that is easy to miss:
// recording on a task that is already closed. reviewOpenTask
// (internal/store/review.go:40-56) refuses a task that is closed OR not green,
// and six writers call it; CloseDispatch is the ONLY existing precedent for a
// writer that accepts a closed task ("works regardless of the task's status",
// dispatch_close's description in tools.go). A finding is neither review evidence nor gated work, so it
// follows CloseDispatch, not reviewOpenTask.
func TestFindingSurvivesItsTaskCompletingAndCanBeRecordedAfter(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "ships with a note", "brief": "the ask."})

	// Not started, stage plan, status pending: reviewOpenTask's OTHER refusal.
	// A carried note is not review evidence, so neither half of that guard applies.
	if env := recordFinding(t, cs, map[string]any{
		"task_id":   1,
		"seat":      "author",
		"title":     "raised before the task started",
		"narrative": "the duplicate empty path collides, then the corrupted piece is advertised to peers",
		"citation":  "internal/torrent/storage.go:88",
		"class":     "defect",
	}); env["ok"] != true {
		t.Fatalf("finding_record on a task at stage plan was refused: %v\n"+
			"a finding is not review evidence and no gate consults it, so the writer must not reuse "+
			"reviewOpenTask (internal/store/review.go:40-56), which refuses a task that is closed OR not "+
			"green. CloseDispatch is the precedent", env)
	}

	toGreen(t, cs, 1)
	openFinding(t, cs, 1, "carried forward past the ship", map[string]any{"round": 1, "class": "latent-note"})
	reviewAndShip(t, cs, 1)
	if done := callEnvelope(t, cs, "task_update", map[string]any{
		"task_id": 1, "status": "completed"}); done["ok"] != true {
		t.Fatalf("task_update status=completed not ok: %v", done)
	}

	// Half 1: the note recorded before the ship is still there after it.
	env := readWithSections(t, cs, 1, "", "findings")
	if env["status"] != "completed" {
		t.Fatalf("the fixture did not complete the task (status = %v)", env["status"])
	}
	if got := len(rowsOf(t, env, "findings")); got != 2 {
		t.Errorf("a COMPLETED task returned %d findings, want the 2 recorded before it closed. "+
			"\"A design where completing the task hides its notes fails the brief\" — criterion 5, verbatim", got)
	}

	// Half 2: and a new one can still be RECORDED against it. This is the
	// carry-forward case the feature exists for — the task ships, the note stays
	// open, and the next phase's reader finds it.
	after := recordFinding(t, cs, map[string]any{
		"task_id":   1,
		"seat":      "consolidator",
		"title":     "recorded after the task completed",
		"narrative": "the next phase starts, then the follow-up is unrecoverable because it only lived in prose",
		"citation":  "internal/store/review.go:40",
		"class":     "latent-note",
	})
	if after["ok"] != true {
		t.Fatalf("finding_record on a COMPLETED task was refused: %v\n"+
			"criterion 2: \"Recording must also work for a finding that outlives its task (the task ships with "+
			"the note attached).\" Do NOT call reviewOpenTask — CloseDispatch (internal/store/dispatch.go, "+
			"dispatch_close in tools.go) is the only existing writer that accepts a closed task, and it is the precedent "+
			"the design cites", after)
	}
	want := []string{"carried forward past the ship", "raised before the task started", "recorded after the task completed"}
	if got := titlesOf(t, readWithSections(t, cs, 1, "", "findings")); !sameStrings(got, want) {
		t.Errorf("task_read(sections=[\"findings\"]) on the completed task = %v, want %v — recording on a "+
			"closed task has to be READABLE too, or criterion 5 is only half met", got, want)
	}
}

// ---------------------------------------------------------------------------
// T1 — the trap: readSections is also the DEFAULT selection
// ---------------------------------------------------------------------------

// TestFindingsAreNotInTheDefaultTaskRead closes the gap task 83 left open on
// purpose. internal/tools/task_read_test.go:27-44 already proves that a section
// named "findings" added to readSections reaches the schema's item enum and the
// description prose — and asserts NOTHING about the default selection, which the
// same list drives through wantedSections' `want[s] = !askedForByName[s]` loop.
// So adding the entry alone puts the findings history in
// every default read, on the task whose whole purpose was shrinking that payload.
//
// The design decided NOT in the default, on a measurement: a findings section is
// +7.0% of a default read but +7,075 B on a 5,183 B MANIFEST read — a 137%
// increase in the section payload, and the manifest read is task 83's entire
// deliverable. So `findings` goes in readSections AND in askedForByName.
func TestFindingsAreNotInTheDefaultTaskRead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	closedRoundsAtOneHead(t, cs, 1, 1)
	openFinding(t, cs, 1, "outstanding and unasked for", map[string]any{"round": 1})

	for _, detail := range []string{"manifest", "operative", "full"} {
		env := readAt(t, cs, 1, detail)
		if v, present := env["findings"]; present {
			t.Errorf("detail=%s: a DEFAULT task_read returned findings = %v. The section must be asked for by "+
				"name (askedForByName, internal/tools/task_read.go) — measured at +7,075 B on the 5,183 B manifest read, a "+
				"137%% increase in the section payload, paid on every task forever by every caller that did not "+
				"want it. Criterion 2's high-value query is cross-task, which task_read cannot answer at any "+
				"price", detail, v)
		}
		// The eight sections that ARE in the default must still be there, so the
		// absence above is a decision and not a broken selector.
		for _, sect := range []string{
			"stage_log", "drift_checks", "verify_runs", "review_scopes",
			"review_reports", "review_decisions", "review_consolidations",
		} {
			if _, present := env[sect]; !present {
				t.Errorf("detail=%s: the default read lost %q (keys: %v) — adding findings to askedForByName "+
					"must not take anything else out of the default", detail, sect, keysOf(env))
			}
		}
	}

	// Asked for by name it comes back, at every level.
	for _, detail := range []string{"manifest", "operative", "full"} {
		env := readWithSections(t, cs, 1, detail, "findings")
		if rows := section(t, env, "findings"); len(rows) != 1 {
			t.Errorf("detail=%s sections=[\"findings\"] = %v, want the one recorded finding — a section a "+
				"caller must name is still a section it can GET", detail, rows)
		}
	}

	// And the name is DECLARED, not merely handled. Task 83's in-package test
	// proves the derivation carries a section named "findings" to the enum and the
	// prose when one is added; this proves the entry is actually there — black-box,
	// which is the only surface an agent ever sees.
	read, ok := advertised(t, cs)["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}
	if s := string(mustJSON(t, toolSchema(t, read))); !strings.Contains(s, `"findings"`) {
		t.Errorf("task_read's sections schema declares no \"findings\" item: %s", s)
	}
	if !strings.Contains(read.Description, "findings") {
		t.Errorf("task_read's description never names the findings section: %q\n"+
			"the description is the only place a caller learns a section it must ask for by name exists at all",
			read.Description)
	}
}

// TestTaskReadCarriesTheFindingsOpenAnchor pins the sixth envelope anchor. A1
// added five (stage_head, round, operative_round, required_roster,
// shipped_at_head) so a reader can check the server's verdict rather than trust
// it; findings_open is the same move for a section that is NOT in the default —
// ~20 bytes that say whether asking for it is worth the payload. Present
// whatever `sections` asked for, like the other five.
func TestTaskReadCarriesTheFindingsOpenAnchor(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	closedRoundsAtOneHead(t, cs, 1, 1)

	for _, detail := range []string{"manifest", "operative", "full"} {
		if c := num(t, readAt(t, cs, 1, detail), "findings_open"); c != 0 {
			t.Errorf("detail=%s findings_open = %v on a task with none, want 0", detail, c)
		}
	}

	openFinding(t, cs, 1, "one", map[string]any{"round": 1})
	id := openFinding(t, cs, 1, "two", map[string]any{"round": 1})

	for _, detail := range []string{"manifest", "operative", "full"} {
		// Not asked for by name, so the ROWS are absent — the count still is not.
		env := readAt(t, cs, 1, detail)
		if c := num(t, env, "findings_open"); c != 2 {
			t.Errorf("detail=%s findings_open = %v, want 2. The anchor is what tells a reader the section is "+
				"worth asking for when the rows are not in the default payload (design §2)", detail, c)
		}
		// Narrowed to one other section, the anchors still come back — that is what
		// makes them anchors (bounded_reads_test.go:1257 pins the same for the five).
		narrowed := readWithSections(t, cs, 1, detail, "stage_log")
		if c := num(t, narrowed, "findings_open"); c != 2 {
			t.Errorf("detail=%s sections=[\"stage_log\"] findings_open = %v, want 2 — the anchors are returned "+
				"whatever the sections ask for", detail, c)
		}
	}

	// It counts OPEN findings, not every row: status is this section's only key.
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved",
		"resolution": "closed by task 84's own green run"}); env["ok"] != true {
		t.Fatalf("finding_resolve not ok: %v", env)
	}
	if c := num(t, readAt(t, cs, 1, "operative"), "findings_open"); c != 1 {
		t.Errorf("findings_open = %v after resolving one of two, want 1 — the anchor counts what is "+
			"OUTSTANDING, which is what `status` keys this section on", c)
	}
}

// ---------------------------------------------------------------------------
// criterion 2 — the cross-task query, and finding_list bounded at birth
// ---------------------------------------------------------------------------

// TestFindingListIsBoundedAtBirth is the class-sweep item with the highest
// chance of being missed, because the new tool looks nothing like the old
// defect: finding_list is the first tool since task_list that returns rows
// across ALL tasks, and task_list is precisely what task 83 had to bound after
// a real client refusal. At ~460.9 B a lean row — reply bytes on the wire, marginal
// per row, at the fixture openFinding writes (see the frame at
// internal/tools/finding_list.go:31-51) — a repo-scoped list of mago-mcp's 38 tasks
// at 5 findings each is ~88 KB and ~202 KB at the full projection's ~1,064.9 B,
// reproducing the defect task 83 just fixed. So the bounds ship on day one:
// status defaults to open, a lean projection exists, the count is always
// returned, and no row cap is applied silently.
func TestFindingListIsBoundedAtBirth(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)

	openFinding(t, cs, 1, "still open A", nil)
	openFinding(t, cs, 1, "still open B", nil)
	closed := openFinding(t, cs, 1, "already handled", nil)
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": closed, "status": "resolved",
		"resolution": "fixed in \"bound the read path\" (task 83)"}); env["ok"] != true {
		t.Fatalf("finding_resolve not ok: %v", env)
	}

	// The default is OPEN. A resolved finding is history, not an answer to "what
	// is outstanding here?" — the query criterion 2 names.
	_, rows := listFindings(t, cs, map[string]any{"task_id": 1})
	if got, want := listTitles(t, rows), []string{"still open A", "still open B"}; !sameStrings(got, want) {
		t.Errorf("finding_list(task_id=1) = %v, want %v — `status` defaults to open. A list that returns every "+
			"row ever recorded grows without bound over the life of a repo, which is the shape of the payload "+
			"task 83 had to bound", got, want)
	}
	for i, row := range rows {
		if row["status"] != "open" {
			t.Errorf("finding_list default row %d has status = %v, want open", i, row["status"])
		}
	}

	// Asked for, the resolved one comes back — nothing is deleted, it is just not
	// the default answer.
	_, resolved := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved"})
	if got, want := listTitles(t, resolved), []string{"already handled"}; !sameStrings(got, want) {
		t.Errorf("finding_list(task_id=1, status=resolved) = %v, want %v", got, want)
	}

	// The lean projection: the narrative is the heavy column (~1,064.9 B/row verbatim
	// against ~460.9 B/row projected, in the frame and at the fixture stated at
	// internal/tools/finding_list.go:31-51), and a caller triaging "what is outstanding" needs
	// the titles first and the narratives only for the ones it will act on — the
	// same manifest-first flow task_read documents.
	_, lean := listFindings(t, cs, map[string]any{"task_id": 1, "detail": "lean"})
	if len(lean) == 0 {
		t.Fatalf("finding_list(detail=lean) returned no rows")
	}
	for i, row := range lean {
		if v, present := row["narrative"]; present {
			t.Errorf("lean findings[%d] still carries narrative = %q — the lean projection omits the body that "+
				"makes a repo-scoped list ~100 KB (design §8)", i, v)
		}
		for _, f := range []string{"task_id", "title", "status", "class", "seat"} {
			if _, present := row[f]; !present {
				t.Errorf("lean findings[%d] is missing %q (keys: %v) — a lean row must still identify the "+
					"finding, or the caller cannot decide what to fetch", i, f, keysOf(row))
			}
		}
	}
	_, full := listFindings(t, cs, map[string]any{"task_id": 1, "detail": "full"})
	if len(full) == 0 {
		t.Fatalf("finding_list(detail=full) returned no rows")
	}
	for i, row := range full {
		if _, ok := row["narrative"].(string); !ok {
			t.Errorf("full findings[%d].narrative = %v, want the narrated failure — criterion 1 records \"X "+
				"happens, then Y breaks\", and detail=full is where it is read", i, row["narrative"])
		}
	}
}

// TestFindingListScopesByRepoPath is criterion 2's headline query: "what is
// outstanding on THIS repo?", across tasks. It needs tasks.repo_path, which
// task_start validates and composes the worktree from (taskStart's repo_path
// checks, then its worktreePath call) and then DISCARDED — StartLane wrote only branch and worktree_path
// (store.go:352-372). Deriving the repo back out of worktree_path on read would
// be a second, inverted copy of lane.go:28-30, so the design stores the key.
func TestFindingListScopesByRepoPath(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	mago := repoDir(t, "mago-mcp")
	torrent := repoDir(t, "go-torrent")

	callEnvelope(t, cs, "task_create", map[string]any{"subject": "bounded reads", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "findings records", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "piece storage", "brief": "the ask."})
	startLaneIn(t, cs, 1, mago)
	startLaneIn(t, cs, 2, mago)
	startLaneIn(t, cs, 3, torrent)

	openFinding(t, cs, 1, "task_list is unbounded", nil)
	openFinding(t, cs, 2, "issues is assigned, not appended", nil)
	openFinding(t, cs, 3, "duplicate empty path collides", nil)

	_, magoRows := listFindings(t, cs, map[string]any{"repo_path": mago})
	want := []string{"issues is assigned, not appended", "task_list is unbounded"}
	if got := listTitles(t, magoRows); !sameStrings(got, want) {
		t.Errorf("finding_list(repo_path=%q) = %v, want %v — the repo-scoped list is the query no existing tool "+
			"can answer, and it is why task_start's repo_path has to be STORED rather than discarded "+
			"(store.go:352-372)", mago, got, want)
	}
	// It spans tasks: that is the whole point of scoping by repo rather than task.
	seen := map[float64]bool{}
	for _, row := range magoRows {
		seen[num(t, row, "task_id")] = true
	}
	if len(seen) != 2 {
		t.Errorf("finding_list(repo_path=%q) covered %d task(s), want 2 — criterion 2 lists ACROSS tasks for a "+
			"repo", mago, len(seen))
	}

	_, torrentRows := listFindings(t, cs, map[string]any{"repo_path": torrent})
	if got, want := listTitles(t, torrentRows), []string{"duplicate empty path collides"}; !sameStrings(got, want) {
		t.Errorf("finding_list(repo_path=%q) = %v, want %v — a repo scope that leaks another repo's findings is "+
			"worse than no scope", torrent, got, want)
	}
}

// ---------------------------------------------------------------------------
// criterion 3 — required items the next round can check off
// ---------------------------------------------------------------------------

// TestRequiredItemsAreCheckableOffByTheNextRound is criterion 3 on the design's
// chosen shape: ONE table with a `required` flag, not a second table. The
// evidence for the flag is mago's own closer, which already made this
// distinction in prose on ONE list — task 83's round-1 notes carry both "## The
// ten required items" and "## Carried forward as notes, not items", two
// dispositions of one kind of thing, and five of those ten items are findings
// (M5, M21, M7, S8, S9) that were raised and then PROMOTED. The next round's
// query is WHERE task_id=? AND required=1 AND status='open'.
func TestRequiredItemsAreCheckableOffByTheNextRound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "revises once", "brief": "the ask."})
	closedRoundsAtOneHead(t, cs, 1, 1)

	// A revise item and a carried note, recorded at the same close. Same table,
	// same shape, one flag apart.
	item := openFinding(t, cs, 1, "required: append instead of assigning issues",
		map[string]any{"round": 1, "required": true, "seat": "security", "class": "defect"})
	openFinding(t, cs, 1, "carried: the residual has no home yet",
		map[string]any{"round": 1, "seat": "consolidator", "class": "latent-note"})

	_, required := listFindings(t, cs, map[string]any{"task_id": 1, "required": true})
	if got, want := listTitles(t, required), []string{"required: append instead of assigning issues"}; !sameStrings(got, want) {
		t.Errorf("finding_list(required=true) = %v, want %v — a required item and a carried note are one row "+
			"shape apart by a flag, and the next round has to be able to tell them apart or it takes the lead's "+
			"word for what the previous round demanded (the brief's second consequence, seen four times on "+
			"task 81)", got, want)
	}
	if len(required) == 1 && required[0]["required"] != true {
		t.Errorf("the required row does not report required = true (got %v) — the flag is what the next round "+
			"queries on", required[0]["required"])
	}

	// Resolving it takes it out of the required-and-open set. Nothing else changes:
	// the carried note is still open.
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": item, "status": "resolved",
		"resolution": "appended in \"issues is a list, not a slot\"; round 2 re-ran the security seat"}); env["ok"] != true {
		t.Fatalf("finding_resolve not ok: %v", env)
	}
	if _, rows := listFindings(t, cs, map[string]any{"task_id": 1, "required": true}); len(rows) != 0 {
		t.Errorf("finding_list(required=true) still returns %v after the item was resolved, want none — "+
			"\"the next round can see which are addressed\" is criterion 3's second half, and the query is "+
			"required=1 AND status='open'", listTitles(t, rows))
	}
	if _, rows := listFindings(t, cs, map[string]any{"task_id": 1}); len(rows) != 1 {
		t.Errorf("finding_list(task_id=1) = %v after resolving the item, want just the carried note — "+
			"resolving one row must not touch another", listTitles(t, rows))
	}

	// CHECK (required = 0 OR round > 0): a required item belongs to a round's
	// close. A finding raised outside a round is legal (round 0); a REQUIRED one
	// with no round is not, and it has to come back as a refusal rather than a raw
	// constraint error the caller cannot act on.
	outside := recordFinding(t, cs, map[string]any{
		"task_id":   1,
		"seat":      "author",
		"title":     "raised outside any round",
		"narrative": "the phase ends, then the follow-up has nowhere to live",
		"citation":  "CLAUDE.md:150",
		"class":     "latent-note",
	})
	if outside["ok"] != true {
		t.Fatalf("finding_record with no round was refused: %v — round 0 is legal and means \"raised outside a "+
			"round\" (the column's own DEFAULT 0)", outside)
	}
	_, all := listFindings(t, cs, map[string]any{"task_id": 1})
	for _, row := range all {
		if row["title"] == "raised outside any round" {
			if r := num(t, row, "round"); r != 0 {
				t.Errorf("a finding recorded with no round carries round = %v, want 0 — the schema's "+
					"`round INTEGER NOT NULL DEFAULT 0` documents 0 as \"raised outside a round\"", r)
			}
		}
	}

	bad := recordFinding(t, cs, map[string]any{
		"task_id":   1,
		"seat":      "author",
		"title":     "required with no round",
		"narrative": "the round closes, then nothing says which round required this",
		"citation":  "CLAUDE.md:136",
		"class":     "defect",
		"required":  true,
	})
	if bad["ok"] != false {
		t.Errorf("finding_record(required=true) with no round was accepted: %v\n"+
			"CHECK (required = 0 OR round > 0) — a required item is what a review_close(revise) demanded, so it "+
			"belongs to that round. Accepting round 0 makes it uncheckable by the next round's query", bad)
	}
	if raw, _ := json.Marshal(bad); !strings.Contains(strings.ToLower(string(raw)), "round") {
		t.Errorf("the refusal never names `round`: %s — a caller cannot fix what the refusal does not name", raw)
	}
}

// ---------------------------------------------------------------------------
// criterion 4 — resolution carries evidence, not a bare status flip
// ---------------------------------------------------------------------------

// TestFindingResolveRefusesABareStatusFlip is criterion 4 and its DB guard,
// CHECK (status = 'open' OR resolution is non-empty). "Resolution carries
// evidence, not
// just a status flip: what closed it (a task id, a commit subject, or a stated
// reason for withdrawal)" — so `withdrawn` needs one too, which is the half a
// reading of "resolved" alone would miss. mago stays git-blind: the commit
// subject is text the caller passes, never something the server looks up.
func TestFindingResolveRefusesABareStatusFlip(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "the follow-up task", "brief": "the ask."})
	a := openFinding(t, cs, 1, "resolved with evidence", nil)
	b := openFinding(t, cs, 1, "withdrawn with a reason", nil)
	c := openFinding(t, cs, 1, "never closed", nil)

	for _, status := range []string{"resolved", "withdrawn"} {
		env := resolveFinding(t, cs, map[string]any{"finding_id": c, "status": status, "resolution": "   "})
		if env["ok"] != false {
			t.Errorf("finding_resolve(status=%s) with an empty resolution was accepted: %v\n"+
				"criterion 4: resolution carries evidence, not just a status flip — a task id, a commit "+
				"subject, or a STATED REASON for withdrawal. CHECK (status = 'open' OR resolution <> '') is "+
				"the guard behind it, and `withdrawn` is inside it", status, env)
		}
	}
	if _, rows := listFindings(t, cs, map[string]any{"task_id": 1}); len(rows) != 3 {
		t.Errorf("finding_list = %v after two refused resolves, want all three still open — a refused resolve "+
			"must not half-apply", listTitles(t, rows))
	}

	// With evidence it lands, and the evidence is READ BACK — a resolution the
	// store accepted but does not return is not a record of anything. resolved_by
	// is the "a task id" half of criterion 4.
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": a, "status": "resolved",
		"resolution":       "closed by \"Own the goroutines, so the files never close under them\"",
		"resolved_by_task": 2,
	}); env["ok"] != true {
		t.Fatalf("finding_resolve with a resolution not ok: %v", env)
	}
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": b, "status": "withdrawn",
		"resolution": "withdrawn: the failure needs input that contradicts the trusted-input model, so it is not reachable",
	}); env["ok"] != true {
		t.Fatalf("finding_resolve(withdrawn) with a reason not ok: %v", env)
	}

	_, done := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved", "detail": "full"})
	if len(done) != 1 {
		t.Fatalf("finding_list(status=resolved) = %v, want the one resolved row", listTitles(t, done))
	}
	if s, _ := done[0]["resolution"].(string); !strings.Contains(s, "Own the goroutines") {
		t.Errorf("the resolved row's resolution = %q, want the caller's verbatim evidence — mago is git-blind, "+
			"so a commit subject is text the caller passed and the record is the only place it exists",
			done[0]["resolution"])
	}
	if v, present := done[0]["resolved_by"]; !present || num(t, done[0], "resolved_by") != 2 {
		t.Errorf("the resolved row's resolved_by = %v, want task 2 — \"a task id\" is criterion 4's first "+
			"named form of evidence", v)
	}

	_, withdrawn := listFindings(t, cs, map[string]any{"task_id": 1, "status": "withdrawn", "detail": "full"})
	if len(withdrawn) != 1 {
		t.Fatalf("finding_list(status=withdrawn) = %v, want the one withdrawn row", listTitles(t, withdrawn))
	}
	if s, _ := withdrawn[0]["resolution"].(string); !strings.Contains(s, "contradicts") {
		t.Errorf("the withdrawn row's resolution = %q, want the stated reason", withdrawn[0]["resolution"])
	}
}

// ---------------------------------------------------------------------------
// the gating constraint — the negative
// ---------------------------------------------------------------------------

// TestAnOpenFindingBlocksNothing is the one test here whose point is proving
// something does NOT happen. The brief's constraint is absolute: "Do NOT gate
// anything new on findings. mago's existing gates are load-bearing and correct;
// an open finding must not block a ship. This adds a record, not an obligation —
// a ship-blocking finding is exactly what review_close(revise) already is."
//
// What the design enumerates as ruled out: no trigger ON findings that aborts,
// and no findings clause in any of the 13 existing triggers — specifically not
// the four ON tasks (or an open finding blocks completion, the exact
// prohibition) and not the five ON review_decisions (or a required item becomes
// a precondition of a close).
func TestAnOpenFindingBlocksNothing(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "ships anyway", "brief": "the ask."})
	toGreen(t, cs, 1)

	// The strongest form: an open REQUIRED item, the kind a revise round demands.
	// It is still not a gate.
	openFinding(t, cs, 1, "open, required, and not a gate",
		map[string]any{"round": 1, "required": true, "class": "defect"})
	openFinding(t, cs, 1, "open latent note", map[string]any{"round": 1, "class": "latent-note"})

	driftPass(t, cs, 1)
	for _, c := range store.ValidCheckers {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings from " + c})
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "the open items are carried, not blocking"})
	verifyPass(t, cs, 1)

	ship := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "shipping with two open findings attached"})
	if ship["ok"] != true {
		t.Fatalf("review_close(ship) was refused with an open required finding: %v\n"+
			"the brief forbids gating on findings. No trigger ON findings may abort, and none of the five "+
			"triggers ON review_decisions may gain a findings clause — a required item is a record, not a "+
			"precondition of a close", ship)
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("task_update status=completed was refused with an open required finding: %v\n"+
			"this is the brief's exact prohibition: none of the four triggers ON tasks may consult findings",
			done)
	}
	for _, env := range []map[string]any{ship, done} {
		if raw, _ := json.Marshal(env["issues"]); strings.Contains(strings.ToLower(string(raw)), "finding") {
			t.Errorf("the reply's issues mention findings: %s — an open finding is not a caveat on the ship "+
				"either; nothing may make finding_record a step", raw)
		}
	}

	// And the ship did not quietly close them. A carried note is carried BECAUSE
	// it stays open past the ship.
	_, rows := listFindings(t, cs, map[string]any{"task_id": 1})
	if len(rows) != 2 {
		t.Errorf("finding_list after the ship = %v, want both still open — shipping is not resolving; "+
			"criterion 4 says what closes a finding, and it is never a side effect", listTitles(t, rows))
	}
}

// ---------------------------------------------------------------------------
// criterion 6 — the descriptions are the only documentation there is
// ---------------------------------------------------------------------------

// TestFindingToolsDocumentTheTriageRule is criterion 6: "Tool descriptions carry
// the triage rule, so a checker agent reading only the schema knows the
// valid-input-vs-latent line." That line is CLAUDE.md's — a finding reachable by
// VALID input (input that honours the task's contract) is a real defect; one
// that fails ONLY on input contradicting the contract or trusted-input model is
// a documented latent NOTE. The assertions use alternatives where the fact can
// be worded several ways, so they pin the FACT and not one phrasing.
func TestFindingToolsDocumentTheTriageRule(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	byName := advertised(t, cs)

	mustTool(t, cs, "finding_record")
	record := byName["finding_record"]
	desc := strings.ToLower(record.Description)
	for _, want := range []string{"defect", "latent", "valid", "contract"} {
		if !strings.Contains(desc, want) {
			t.Errorf("finding_record's description never says %q: %q\n"+
				"criterion 6: a checker agent reading only the schema has to know the line. CLAUDE.md's triage "+
				"rule is: valid-input failure → defect → revise; contract-contradicting input only → documented "+
				"latent note → ship", want, record.Description)
		}
	}
	if !containsAny(desc, "only on input", "contradicting", "violates the contract", "does not honour", "trusted-input") {
		t.Errorf("finding_record's description states the two classes without the DISTINGUISHING test: %q\n"+
			"the test is where the failure occurs — on the delivered/valid input, or only on input that "+
			"violates the contract. Without it a checker guesses, and the class vocabulary criterion 1 pins "+
			"stops meaning anything", record.Description)
	}

	schema := string(mustJSON(t, toolSchema(t, record)))
	for _, want := range []string{`"class"`, `"defect"`, `"latent-note"`, `"seat"`, `"citation"`, `"narrative"`, `"title"`} {
		if !strings.Contains(schema, want) {
			t.Errorf("finding_record's input schema does not declare %s: %s", want, schema)
		}
	}
	// The seat enum is deliberately WIDER than review_reports.checker: 6 of task
	// 83's 21 notes came from the consolidator's own analysis and 2 from the drift
	// seat, so forcing them into security/validity/coverage would falsify the
	// provenance criterion 1 asks to record.
	for _, seat := range []string{`"consolidator"`, `"drift"`} {
		if !strings.Contains(schema, seat) {
			t.Errorf("finding_record's seat enum omits %s: %s\n"+
				"the seat vocabulary is wider than ValidCheckers on purpose — 6 of task 83's 21 notes came "+
				"from the consolidator and 2 from the drift seat", seat, schema)
		}
	}

	mustTool(t, cs, "finding_resolve")
	resolve := strings.ToLower(byName["finding_resolve"].Description)
	if !containsAny(resolve, "reason", "evidence", "what closed it") {
		t.Errorf("finding_resolve's description does not say the resolution carries evidence: %q — criterion 4 "+
			"is a refusal a caller meets at the call, so the schema has to warn first",
			byName["finding_resolve"].Description)
	}
	for _, want := range []string{"resolved", "withdrawn"} {
		if !strings.Contains(resolve, want) {
			t.Errorf("finding_resolve's description never names the %q status: %q", want, byName["finding_resolve"].Description)
		}
	}

	// finding_list is the first tool since task_list to return rows across all
	// tasks, and task_list's description is the only warning that its escape hatch
	// reproduces the refusal it was built to fix. This one is bounded at birth, so
	// the description says what the bound IS.
	mustTool(t, cs, "finding_list")
	list := strings.ToLower(byName["finding_list"].Description)
	if !strings.Contains(list, "open") {
		t.Errorf("finding_list's description never says `status` defaults to open: %q — a caller that does not "+
			"know the default cannot tell an empty answer from a filtered one", byName["finding_list"].Description)
	}
	if !containsAny(list, "count", "no row cap", "nothing is hidden") {
		t.Errorf("finding_list's description never says the count is always returned: %q — that is what tells a "+
			"caller no row was dropped, and any cap ever applied is declared in `issues` (task_list's clause is "+
			"the precedent)", byName["finding_list"].Description)
	}
	if !containsAny(list, "repo", "across tasks", "cross-task") {
		t.Errorf("finding_list's description never mentions the repo scope: %q — the cross-task \"what is "+
			"outstanding here?\" query is criterion 2's highest-value one and the reason the tool exists",
			byName["finding_list"].Description)
	}
	if !containsAny(list, "lean", "projection") {
		t.Errorf("finding_list's description never mentions the lean projection: %q — an undocumented bound is "+
			"one no caller uses, which is how an unprojected list of one repo's findings reaches ~200 KB (design "+
			"§8; the per-row rates and the frame they are measured in are at internal/tools/finding_list.go:22-51)",
			byName["finding_list"].Description)
	}
	// The ceilings as ADVERTISED, which is the half only a black-box read can see.
	// internal/tools/finding_list_test.go pins the composed description and the Limit
	// tag to the constants; whether the string a client is actually served is that
	// composed one is a different claim, and a literal typed at the registration site
	// satisfies the in-package assertion while advertising anything it likes. This
	// description said "max 200" for a whole round after the ceilings changed.
	for _, ceiling := range []string{"120", "50"} {
		if !strings.Contains(list, ceiling) {
			t.Errorf("finding_list's advertised description never names the %s ceiling: %q — the value a caller "+
				"passes for `limit` comes from THIS string, so a stale one is a caller told to pass what the tool "+
				"refuses", ceiling, byName["finding_list"].Description)
		}
	}

	// And task_read's own prose has to stop being false for a status-keyed
	// section: `detail=operative` on findings means OUTSTANDING, not
	// gate-consulted, because no gate consults a finding at all.
	read, ok := byName["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}
	if !containsAny(strings.ToLower(read.Description), "outstanding", "still open", "keyed on status", "status-keyed") {
		t.Errorf("task_read's description still defines the operative level as gate-consulted rows alone: %q\n"+
			"that wording is FALSE for the findings section — nothing consults a finding, so \"operative\" there "+
			"means outstanding. The design calls this a real edit to taskReadDescription() and "+
			"readNext[detailOperative], not a footnote (design §2)", read.Description)
	}
}

// ---------------------------------------------------------------------------
// B1's guard — the cap, the two numbers, and the order
// ---------------------------------------------------------------------------

// issuesOf reads a reply's declared issues. reply.OK seeds an empty array, so a
// MISSING key is the failure rather than "nothing to declare".
func issuesOf(t *testing.T, env map[string]any) []string {
	t.Helper()
	raw, present := env["issues"]
	if !present {
		t.Fatalf("the reply carries no `issues` key (keys: %v)", keysOf(env))
	}
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("issues = %v (%T), want an array", raw, raw)
	}
	out := make([]string, 0, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("issues[%d] = %v (%T), want a string", i, v, v)
		}
		out = append(out, s)
	}
	return out
}

// twoTasksInterleaved is the fixture the order assertion needs: TWO tasks in ONE
// repo whose findings are recorded ALTERNATELY (t1, t2, t1, t2, t1), so
// (f.task_id, f.id) order and insertion order return DIFFERENT rows under a
// limit of 2 — task 1's two oldest against one from each task.
//
// Five findings on ONE task cannot discriminate that. f.task_id is then constant,
// so the first key of findingsOrder is undiscriminable BY CONSTRUCTION and
// deleting it from the query returns the same rows: task 83's degenerate-fixture
// hazard, which is why the fixture asserts its own interleaving below.
func twoTasksInterleaved(t *testing.T, cs *mcp.ClientSession, repo string) {
	t.Helper()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "bounded reads", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "findings records", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	startLaneIn(t, cs, 2, repo)
	for i, task := range []float64{1, 2, 1, 2, 1} {
		openFinding(t, cs, task, fmt.Sprintf("f%d on task %d", i+1, int(task)), nil)
	}
}

// TestFindingListDeclaresItsCapAndItsOrder is B1's guard. B1's four clauses are
// implemented; nothing asserted them, and listFindings cannot: its issues-empty
// assertion (:128-131) is what makes every OTHER call in this file prove no cap
// fired, so the one call that DOES cap has to bypass it.
//
// Four independent assertions, so each fails alone: `count` is the rows returned,
// `total` is the rows MATCHING (asserted against 5, a number a `total` wired to
// the returned count cannot produce), the cap is DECLARED naming `limit`, and
// `limit` is echoed. Run as a table over detail — ListFindings and
// ListFindingsManifest are separate functions with separate queries and separate
// countFindings calls, so the lean half is not covered by the full one.
func TestFindingListDeclaresItsCapAndItsOrder(t *testing.T) {
	t.Parallel()
	for _, detail := range []string{"lean", "full"} {
		t.Run("detail="+detail, func(t *testing.T) {
			cs := newTestClient(t)
			repo := repoDir(t, "mago-mcp")
			twoTasksInterleaved(t, cs, repo)

			// Non-vacuity: the fixture must actually interleave. In id order the tasks
			// have to alternate 1,2,1,2,1 — that is the whole reason the stated order
			// and insertion order disagree under a limit.
			all := callEnvelope(t, cs, "finding_list",
				map[string]any{"repo_path": repo, "detail": detail, "limit": 5})
			byID := rowsOf(t, all, "findings")
			sort.Slice(byID, func(i, j int) bool { return num(t, byID[i], "id") < num(t, byID[j], "id") })
			order := []int{}
			for _, row := range byID {
				order = append(order, int(num(t, row, "task_id")))
			}
			if !sameInts(order, 1, 2, 1, 2, 1) {
				t.Fatalf("the fixture's findings belong to tasks %v in id order, want 1,2,1,2,1 — five findings on "+
					"ONE task makes f.task_id constant, and the f.task_id half of findingsOrder is then "+
					"undiscriminable by construction: deleting it from the query returns the same rows and the "+
					"order assertion below passes vacuously", order)
			}

			env := callEnvelope(t, cs, "finding_list",
				map[string]any{"repo_path": repo, "detail": detail, "limit": 2})
			if env["ok"] != true {
				t.Fatalf("finding_list(repo_path=…, limit=2) not ok: %v", env)
			}
			rows := rowsOf(t, env, "findings")

			// 1. count is the rows RETURNED.
			if c := int(num(t, env, "count")); c != 2 || c != len(rows) {
				t.Errorf("count = %d beside %d rows, want 2 of each — `count` is the number a caller compares "+
					"against `total` to learn the cap fired at all", c, len(rows))
			}
			// 2. total is the rows MATCHING, and here it must differ from count.
			if got := int(num(t, env, "total")); got != 5 {
				t.Errorf("total = %d, want the 5 the filter matches. A `total` set to the returned count is the "+
					"SILENT cap task 83's criterion 4 forbids: two numbers that always agree tell the caller "+
					"nothing, and it can no longer find out what it did not get", got)
			}
			// 3. the cap declares itself, naming the parameter that raises it — and the
			// ceiling that APPLIES here, now that lean's and full's differ.
			iss := issuesOf(t, env)
			joined := strings.Join(iss, " | ")
			if len(iss) == 0 || !strings.Contains(joined, "limit") {
				t.Errorf("issues = %v, want the cap declared with `limit` named. A row cap is permitted only "+
					"because it ANNOUNCES itself — \"if any cap is applied, the reply says so in issues\" — and a "+
					"declaration that does not name the parameter that raises it is not actionable", iss)
			}
			applicable := map[string]int{"lean": 120, "full": 50}[detail]
			if !strings.Contains(joined, fmt.Sprint(applicable)) {
				t.Errorf("the cap declaration at detail=%s does not name %d, the ceiling that APPLIES: %v — the "+
					"refusal and the declaration are the same bound seen from two sides, and pointing a caller at "+
					"the other projection's max invites exactly the raise that gets the reply refused",
					detail, applicable, iss)
			}
			// 3b. And the remedy has to be one that works FROM WHERE THE CALLER IS, which
			// is a fact about `limit` and not about `detail`. This call passes 2, below both
			// ceilings, so raising `limit` reaches the tail at either projection — that is
			// the remedy owed here, and a projection swap is owed to nobody.
			//
			// Deriving it from the projection alone (`wantLean := detail == "full"`) is the
			// round-4 defect: it is true only by the coincidence that full's ceiling equals
			// the default, and it is unconditional on `limit`, so at detail=full limit=2 it
			// MANDATED "reachable only at detail=lean" for three rows that detail=full
			// limit=5 returns with issues=[]. The at-the-ceiling bands, where raising is
			// genuinely refused, are TestFindingListStatesWhatIsNotReachableAtItsCeiling.
			const passed = 2 // the `limit` this call passed, against the ceiling that applies
			if raisable := passed < applicable; strings.Contains(joined, "Raise `limit`") != raisable {
				t.Errorf("the cap declaration at detail=%s limit=%d offers to raise `limit` = %v, want %v: %v — %d is "+
					"below this projection's ceiling of %d, so raising it is the remedy that DOES reach the tail",
					detail, passed, !raisable, raisable, iss, passed, applicable)
			}
			if strings.Contains(joined, "detail=") {
				t.Errorf("the cap declaration at detail=%s limit=%d names a projection: %v — below the ceiling the "+
					"projection is irrelevant to the remedy, and naming the other one tells a caller its rows are "+
					"reachable only there when raising `limit` returns them where it already is", detail, passed, iss)
			}
			// 4. the limit is echoed, so the gap is attributable to a known bound.
			if got := int(num(t, env, "limit")); got != 2 {
				t.Errorf("limit = %d, want the 2 that was passed — the echo is what makes total > count a cap "+
					"rather than a mystery", got)
			}
			// 5. the ORDER: (f.task_id, f.id) returns task 1's two OLDEST. Insertion
			// order returns one finding from each task.
			got := []int{}
			for _, row := range rows {
				got = append(got, int(num(t, row, "task_id")))
			}
			if !sameInts(got, 1, 1) {
				t.Errorf("the two capped rows belong to tasks %v, want both to task 1. findingsOrder is "+
					"\"ORDER BY f.task_id, f.id\" and it is interpolated at TWO sites — store/findings.go for the "+
					"verbatim read and store/manifest.go for the lean one. Without f.task_id the rows are in "+
					"insertion order, one from each task, and `limit` means something different on every call", got)
			}
			if titles, want := listTitles(t, rows), []string{"f1 on task 1", "f3 on task 1"}; !sameStrings(titles, want) {
				t.Errorf("the capped rows are %v, want %v — oldest first WITHIN the task, so the rows left out are "+
					"the tail of a stated order rather than an arbitrary sample", titles, want)
			}
		})
	}
}

// TestFindingListOffersACursorPastItsCeiling is a RE-PURPOSE of a defect-codifying
// test, not a weakening of it. Its predecessor —
// TestFindingListStatesWhatIsNotReachableAtItsCeiling — asserted that AT the ceiling
// the declaration says the tail is "NOT REACHABLE ... There is no offset and no
// cursor", which was the TRUE and only thing to say while finding_list had no
// mechanism to page past its cap. Task 91 supplies that mechanism, so the exact
// property the old test codified is the one this task removes: at total > count the
// reply now hands the caller a keyset cursor (next_cursor = {after_task_id,
// after_id}) and a pasteable next-page call in `next`, instead of the dead end. The
// two ceiling cells therefore assert the OPPOSITE of what they used to.
//
// The cross-product coverage is kept — the three bands (below a projection's
// ceiling, at full's ceiling, at lean's ceiling) across task and repo scope — and
// the cheaper same-projection advice still stands where it is true: "Raise `limit`"
// below a ceiling, the detail=lean redirect at full's ceiling. What changes is that
// the ceiling is no longer a dead end: the cursor is the universal fallback, present
// whenever a tail exists.
func TestFindingListOffersACursorPastItsCeiling(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "past every ceiling", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	// One past lean's ceiling — the highest this tool has — so at limit=120 exactly
	// one row is over the cap and every band has a tail the cursor must point at.
	const recorded = leanCeiling + 1
	for i := 1; i <= recorded; i++ {
		recordOne(t, cs, 1, fmt.Sprintf("note %03d", i), nil)
	}

	for _, c := range []struct {
		name string
		args map[string]any
		// raise: "Raise `limit`" is offered — true only below this projection's ceiling.
		// lean: the declaration redirects to detail=lean — true only at full's ceiling,
		// lean's being the higher one.
		raise, lean bool
	}{
		{"below the ceiling at lean", map[string]any{"task_id": 1, "detail": "lean", "limit": 2}, true, false},
		{"below the ceiling at full", map[string]any{"task_id": 1, "detail": "full", "limit": 2}, true, false},
		{"at full's ceiling", map[string]any{"task_id": 1, "detail": "full", "limit": fullCeiling}, false, true},
		{"at full's ceiling by DEFAULT, no `limit` passed", map[string]any{"task_id": 1, "detail": "full"}, false, true},
		{"at lean's ceiling, task-scoped", map[string]any{"task_id": 1, "detail": "lean", "limit": leanCeiling}, false, false},
		{"at lean's ceiling, repo-scoped", map[string]any{"repo_path": repo, "detail": "lean", "limit": leanCeiling}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := callEnvelope(t, cs, "finding_list", c.args)
			if env["ok"] != true {
				t.Fatalf("finding_list(%v) not ok: %v — every one of these is a LEGAL call at its band", c.args, env)
			}
			rows := rowsOf(t, env, "findings")
			iss := issuesOf(t, env)
			joined := strings.Join(iss, " | ")
			// Non-vacuity: the cap must have fired, or the cursor assertions below prove
			// nothing.
			if int(num(t, env, "total")) <= int(num(t, env, "count")) || len(rows) == 0 {
				t.Fatalf("finding_list(%v) returned count=%v of total=%v — this fixture records %d findings so every "+
					"band caps and a cursor is owed", c.args, env["count"], env["total"], recorded)
			}

			// THE FLIP. The dead-end text the predecessor asserted at the ceiling is
			// exactly what 91 deletes: at total > count there is now a way to reach the
			// tail, so no reply may state there is none.
			for _, dead := range []string{"NOT REACHABLE", "no offset", "no cursor"} {
				if strings.Contains(joined, dead) {
					t.Errorf("%s: the declaration still says %q: %v — task 91 supplies the offset-free keyset the old "+
						"text said did not exist, so the dead end is now a false statement", c.name, dead, iss)
				}
			}

			// The structured cursor is present and anchored on the LAST row returned —
			// the (task_id, id) a caller passes back to get the next page.
			at, ai, present := nextCursor(t, env)
			if !present {
				t.Fatalf("%s: total > count and no next_cursor — the ceiling is no longer a dead end, so a cursor is "+
					"owed here; its absence is the whole defect this task removes", c.name)
			}
			last := rows[len(rows)-1]
			if at != num(t, last, "task_id") || ai != num(t, last, "id") {
				t.Errorf("%s: next_cursor = {after_task_id:%v, after_id:%v}, want the last row's (%v, %v) — the keyset "+
					"anchor is the last row of THIS page", c.name, at, ai, last["task_id"], last["id"])
			}

			// The pasteable next-page call the reply names picks up exactly where this
			// page stopped — proven by re-issuing it and reading CONTIGUOUS ids, not by a
			// substring match.
			call, page2 := pageVia(t, cs, env)
			if page2["ok"] != true {
				t.Errorf("%s: the reply named %s and this same tool refused it: %v", c.name, call, page2)
			}
			next2 := rowsOf(t, page2, "findings")
			if len(next2) == 0 {
				t.Errorf("%s: the next-page call %s returned no rows — the cursor pointed past a tail that exists", c.name, call)
			}
			for i, row := range next2 {
				if got := num(t, row, "id"); got <= ai {
					t.Errorf("%s: the next page's row %d has id %v, not past the cursor's after_id=%v — a keyset page "+
						"must not re-return rows at or before its anchor", c.name, i, got, ai)
				}
			}
			if len(next2) > 0 {
				if got := num(t, next2[0], "id"); got != ai+1 {
					t.Errorf("%s: the next page starts at id %v, want %v — contiguous with the last row of this page, "+
						"no gap", c.name, got, ai+1)
				}
			}

			// The cheaper advice still stands where it is true, and only there.
			if got := strings.Contains(joined, "Raise `limit`"); got != c.raise {
				t.Errorf("%s: offers to raise `limit` = %v, want %v: %v — raising is a real remedy only below this "+
					"projection's ceiling", c.name, got, c.raise, iss)
			}
			if got := strings.Contains(joined, "detail=lean"); got != c.lean {
				t.Errorf("%s: redirects to detail=lean = %v, want %v: %v — lean's ceiling is the higher one, so that "+
					"redirect is a real path only from full's ceiling", c.name, got, c.lean, iss)
			}
		})
	}
}

// TestFindingListPagesTheWholeTailWithoutAWrite is criterion 1's headline and the
// property task 84 measured the ABSENCE of: with 130 findings on one task, ids
// 121-130 were unreachable by every documented READ, and the only call that
// surfaced them was a WRITE (resolving the first ten). The keyset cursor makes the
// whole tail reachable through reads alone — page, follow next_cursor, repeat — and
// this walks it end to end, proving the union of the pages is every id with no
// gaps, no repeats, and no mutating call in between.
func TestFindingListPagesTheWholeTailWithoutAWrite(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one task, a long tail", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	const recorded = 130 // the brief's own measured scenario: 130 findings on ONE task
	for i := 1; i <= recorded; i++ {
		recordOne(t, cs, 1, fmt.Sprintf("note %03d", i), nil)
	}

	seen := map[int]bool{}
	pages := 0
	args := map[string]any{"task_id": float64(1), "detail": "lean", "limit": float64(leanCeiling)}
	for {
		env := callEnvelope(t, cs, "finding_list", args)
		if env["ok"] != true {
			t.Fatalf("finding_list(%v) not ok: %v — every page of a keyset walk is a legal read", args, env)
		}
		pages++
		if pages > recorded {
			t.Fatalf("the walk made %d calls without terminating — a cursor that never clears is an endless loop, "+
				"not a paged read", pages)
		}
		for _, row := range rowsOf(t, env, "findings") {
			id := int(num(t, row, "id"))
			if seen[id] {
				t.Fatalf("id %d was returned on two different pages — a keyset walk on (task_id, id) must never "+
					"repeat a row it already passed", id)
			}
			seen[id] = true
		}
		at, ai, present := nextCursor(t, env)
		if !present {
			break
		}
		args["after_task_id"] = at
		args["after_id"] = ai
	}

	if len(seen) != recorded {
		t.Fatalf("the walk reached %d of %d findings — the tail past the first page has to be reachable through "+
			"READS alone, which is the property the brief measured the absence of (ids 121-130 unreachable by every "+
			"documented read, the only path a WRITE)", len(seen), recorded)
	}
	for i := 1; i <= recorded; i++ {
		if !seen[i] {
			t.Errorf("id %d never appeared in any page — the union of the pages must be every matching row, no gaps", i)
		}
	}
	// And prove the walk was READ-ONLY: nothing was resolved to make the next page
	// appear — the exact anti-property criterion 1 forbids. Every finding is still
	// open.
	still := callEnvelope(t, cs, "finding_list", map[string]any{
		"task_id": float64(1), "status": "resolved", "limit": float64(1)})
	if got := int(num(t, still, "total")); got != 0 {
		t.Errorf("%d findings are resolved after a read-only walk — paging must not require a write, and this test "+
			"issued none", got)
	}
}

// TestPagingIsStableUnderConcurrentResolve is criterion 2's justification made
// executable: the findings set is mutated concurrently by review seats, and the
// keyset was chosen OVER an offset precisely because an offset over a set that
// shrinks in the middle silently SKIPS a row. Page 1, resolve a row BEHIND the
// cursor (out of the open set), page 2 by the cursor — and the tail comes back
// whole. An OFFSET of page 1's row count into the now-shrunk open set would
// skip the tail's first row; the keyset, anchored on the last id rather than a
// count, does not.
//
// Page 1's extent is read from the reply's own cursor, never assumed equal to
// `limit`: the task-92 byte budget trims a 120-row page of even tiny rows, so
// count==limit is exactly the pre-budget arithmetic this test may not encode —
// the property under test is indifferent to where page 1 happened to end.
func TestPagingIsStableUnderConcurrentResolve(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "mutated mid-walk", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	const recorded = 130
	ids := make([]float64, 0, recorded)
	for i := 1; i <= recorded; i++ {
		ids = append(ids, recordOne(t, cs, 1, fmt.Sprintf("note %03d", i), nil))
	}

	env := callEnvelope(t, cs, "finding_list", map[string]any{
		"task_id": float64(1), "detail": "lean", "limit": float64(leanCeiling)})
	if env["ok"] != true {
		t.Fatalf("page 1 not ok: %v", env)
	}
	at, ai, present := nextCursor(t, env)
	if !present {
		t.Fatalf("page 1 (a capped read of %d findings) offered no next_cursor: %v — without it there is no "+
			"second page and the middle-resolve anomaly cannot even be posed", recorded, env)
	}
	anchor := int(ai)

	// A row BEHIND the cursor leaves the open set. It is the 30th recorded — deep in
	// page 1, far below the id the cursor is anchored on even after the byte trim.
	// The premise is asserted, not assumed: behind-the-cursor is what makes the
	// resolve invisible to a keyset page 2 and skipping-visible to an offset.
	middle := ids[29]
	if int(middle) >= anchor {
		t.Fatalf("fixture premise broken: the row to resolve (id %d) is not behind the cursor anchor (%d) — "+
			"the byte-trimmed page 1 is smaller than this fixture assumed", int(middle), anchor)
	}
	if r := resolveFinding(t, cs, map[string]any{
		"finding_id": middle, "status": "resolved", "resolution": "closed mid-walk by a concurrent seat"}); r["ok"] != true {
		t.Fatalf("resolving the middle row not ok: %v", r)
	}

	// The tail past the anchor, walked BY THE CURSOR — never assumed to fit one
	// page: the byte trim decides where EVERY page ends, not just page 1 (the
	// task-93 `corrections` key grew each row, which is exactly the kind of
	// shape change a hard-coded one-page tail re-encodes count==limit against).
	// The property under test is indifferent to page boundaries: the UNION of
	// the pages past the anchor must be every id past the anchor — the resolved
	// row's exit invisible, nothing skipped, nothing repeated — which is
	// precisely what an offset over the shrunken set would break.
	got := map[int]bool{}
	pages := 0
	walk := map[string]any{"task_id": float64(1), "detail": "lean", "limit": float64(leanCeiling),
		"after_task_id": at, "after_id": ai}
	for {
		page := callEnvelope(t, cs, "finding_list", walk)
		if page["ok"] != true {
			t.Fatalf("tail page not ok: %v", page)
		}
		pages++
		if pages > recorded {
			t.Fatalf("the tail walk made %d calls without terminating — a cursor that never clears is an endless "+
				"loop, not a paged read", pages)
		}
		for _, row := range rowsOf(t, page, "findings") {
			id := int(num(t, row, "id"))
			if got[id] {
				t.Fatalf("id %d was returned on two tail pages — a keyset walk must never repeat a row it already "+
					"passed", id)
			}
			got[id] = true
		}
		nat, nai, present := nextCursor(t, page)
		if !present {
			break
		}
		walk["after_task_id"], walk["after_id"] = nat, nai
	}
	for i := anchor + 1; i <= recorded; i++ {
		if !got[i] {
			t.Errorf("id %d is missing from the tail after a row behind the cursor was resolved — an OFFSET would skip "+
				"it (the open set shrank), which is the anomaly the keyset was chosen to avoid; the cursor is anchored "+
				"on the last id, not a row count", i)
		}
	}
	if len(got) != recorded-anchor {
		t.Errorf("the tail walk returned %d rows, want the %d past the anchor — no row skipped and none repeated",
			len(got), recorded-anchor)
	}
}

// TestFindingListNextPageIsPasteable is criterion 3 made executable, the lesson
// task 84 round 4 shipped wrong: it emitted finding_list(task_id=1, status=open|
// resolved|withdrawn, limit=…) in a caller-facing string, and pasted, that answered
// ok=false. So the next-page call the reply names is proven by MAKING it — and not
// by a substring match, but by re-issuing it and asserting it returns the next
// CONTIGUOUS ids, which a template with a hole in it cannot.
func TestFindingListNextPageIsPasteable(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "pasteable next page", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	const recorded = 130
	for i := 1; i <= recorded; i++ {
		recordOne(t, cs, 1, fmt.Sprintf("note %03d", i), nil)
	}

	env := callEnvelope(t, cs, "finding_list", map[string]any{
		"task_id": float64(1), "detail": "lean", "limit": float64(leanCeiling)})
	if env["ok"] != true {
		t.Fatalf("page 1 not ok: %v", env)
	}
	next, _ := env["next"].(string)
	call := namedCall.FindString(next)
	if call == "" {
		t.Fatalf("page 1's `next` names no finding_list(...) next-page call: %q — when total > count the reply has "+
			"to hand the caller the call that pages on, or the cursor is a value it cannot spend", next)
	}
	// (ii) every argument value the call emits is one the tool validates on.
	for _, m := range namedStatus.FindAllStringSubmatch(call, -1) {
		if !store.IsValidFindingStatus(m[1]) {
			t.Errorf("the next-page call emits status=%q, not one of %v: %s", m[1], store.ValidFindingStatuses, call)
		}
	}
	for _, m := range namedDetail.FindAllStringSubmatch(call, -1) {
		if m[1] != "lean" && m[1] != "full" {
			t.Errorf("the next-page call emits detail=%q, which is neither lean nor full: %s", m[1], call)
		}
	}

	args, ok := pasteArgs(t, "next-page", call)
	if !ok {
		t.Fatalf("the next-page call is not pasteable: %s", call)
	}
	// Where page 1 actually stopped is read from its own cursor — never assumed
	// to be `limit`, which the task-92 byte budget makes false for a 120-row
	// page of even tiny rows. The pasted call and the structured cursor carry
	// the same anchor, so the cursor names the id the pasted page must continue
	// from.
	_, ai, present := nextCursor(t, env)
	if !present {
		t.Fatalf("page 1 named a next-page call but carried no next_cursor: %v — the paste and the structured "+
			"cursor are one anchor and must travel together", env)
	}
	anchor := int(ai)
	// The pasted call is proven by MAKING it — every page's, in turn: the byte
	// trim decides where each pasted page ends too (the task-93 `corrections`
	// key grew each row), so "the tail fits one pasted page" would re-encode
	// count==limit one page over. CONTIGUOUS, not a substring: each pasted page
	// picks up exactly where the previous stopped — anchor+1, anchor+2… — with
	// no gap and no overlap, until the tail is exhausted.
	wantNext := anchor + 1
	pages := 0
	for {
		page2 := callEnvelope(t, cs, "finding_list", args)
		if page2["ok"] != true {
			t.Fatalf("pasting the next-page call the reply named is REFUSED by the same tool: %s -> %v", call, page2)
		}
		pages++
		if pages > recorded {
			t.Fatalf("the pasted walk made %d calls without terminating", pages)
		}
		got := rowsOf(t, page2, "findings")
		if len(got) == 0 {
			t.Fatalf("a pasted next page returned no rows: %v", page2)
		}
		for i, row := range got {
			if id := int(num(t, row, "id")); id != wantNext {
				t.Errorf("the pasted page's row %d has id %d, want %d — the cursor has to continue the (task_id, "+
					"id) order, not restart it or skip into it", i, id, wantNext)
			}
			wantNext++
		}
		if _, _, present := nextCursor(t, page2); !present {
			break
		}
		next2, _ := page2["next"].(string)
		call = namedCall.FindString(next2)
		if call == "" {
			t.Fatalf("a capped page carried a next_cursor but named no next-page call in `next`: %q", next2)
		}
		if args, ok = pasteArgs(t, "next-page", call); !ok {
			t.Fatalf("the next-page call is not pasteable: %s", call)
		}
	}
	if wantNext != recorded+1 {
		t.Errorf("the pasted walk ended at id %d, want the full tail through %d — the union of the pasted pages "+
			"must be every row past the anchor", wantNext-1, recorded)
	}
}

// TestNextCursorPresentIffMoreRemains is criterion 4: termination is unambiguous
// from the cursor's PRESENCE, with no second call that returns zero rows. The
// cursor is emitted exactly when total > count and withheld on the last page
// (total == count), across task, repo and unscoped reads — asserted on EVERY
// page of a full cursor walk, because the task-92 byte budget makes a page's
// row count a function of its row bytes: how many pages a fixture takes is the
// reply's business, and a test that hard-codes two would re-encode count==limit.
func TestNextCursorPresentIffMoreRemains(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "a long tail", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "a short one, same repo", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	startLaneIn(t, cs, 2, repo)
	const longTail = 130
	for i := 1; i <= longTail; i++ {
		recordOne(t, cs, 1, fmt.Sprintf("note %03d", i), nil)
	}
	const shortTail = 5
	for i := 1; i <= shortTail; i++ {
		recordOne(t, cs, 2, fmt.Sprintf("short %03d", i), nil)
	}

	for _, sc := range []struct {
		name string
		args map[string]any
	}{
		{"task", map[string]any{"task_id": float64(1)}},
		{"repo", map[string]any{"repo_path": repo}},
		{"unscoped", map[string]any{}},
	} {
		t.Run(sc.name, func(t *testing.T) {
			args := map[string]any{"detail": "lean", "limit": float64(leanCeiling)}
			for k, v := range sc.args {
				args[k] = v
			}
			pages := 0
			for {
				env := callEnvelope(t, cs, "finding_list", args)
				if env["ok"] != true {
					t.Fatalf("%s: page %d not ok: %v", sc.name, pages+1, env)
				}
				pages++
				if pages > longTail+shortTail {
					t.Fatalf("%s: %d pages without termination — a cursor that never clears is an endless loop, "+
						"not a paged read", sc.name, pages)
				}
				count, total := int(num(t, env, "count")), int(num(t, env, "total"))
				// Non-vacuity: the fixture is sized so the first page caps, or the
				// "present" half of the iff is never exercised.
				if pages == 1 && total <= count {
					t.Fatalf("%s: the first page did not cap (count=%d total=%d) — this fixture is sized so it does",
						sc.name, count, total)
				}
				if count == 0 {
					t.Errorf("%s: page %d is EMPTY — the cursor must not point past the end; a zero-row page is "+
						"exactly the probe termination is supposed to avoid", sc.name, pages)
				}
				// THE IFF, on every page: present exactly when more remains. The last
				// page is the total == count one, where the cursor is WITHHELD — the
				// caller learns it is done WITHOUT a further zero-row call.
				at, ai, present := nextCursor(t, env)
				if more := total > count; present != more {
					t.Errorf("%s: page %d has next_cursor present=%v with count=%d total=%d — presence must equal "+
						"\"more remains\", or the caller cannot tell \"done\" from \"more\", which is the ambiguity "+
						"criterion 4 removes", sc.name, pages, present, count, total)
					break
				}
				if !present {
					break
				}
				args["after_task_id"] = at
				args["after_id"] = ai
			}
			if pages < 2 {
				t.Fatalf("%s: the walk ended in %d page(s) — a fixture sized to cap must take at least two, or the "+
					"\"withheld on the last page\" half never ran after a capped one", sc.name, pages)
			}
		})
	}
}

// TestCursorTriggersOnPositionNotTheDefaultCeilingCoincidence is criterion 5's live
// guard against the coincidence that bit task 84 twice: defaultFindingLimit ==
// maxFindingLimitFull == 50. At detail=full the default IS the ceiling, so a trigger
// keyed on "limit < ceiling" or "limit != default" would never fire there. The
// cursor's trigger is total > count — POSITION in the order, not the limit's
// relation to a constant — so at detail=full, limit=50, with more than 50 matching,
// the cursor still offers the next page. (The compile-time invariant guards at
// internal/tools/finding_list.go:72/:82 stay; this is the behaviour they cannot
// see.)
func TestCursorTriggersOnPositionNotTheDefaultCeilingCoincidence(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "full at its ceiling", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	const recorded = 60 // more than full's ceiling of 50, so the page caps AT the default
	for i := 1; i <= recorded; i++ {
		recordOne(t, cs, 1, fmt.Sprintf("note %03d", i), nil)
	}

	env := callEnvelope(t, cs, "finding_list", map[string]any{
		"task_id": float64(1), "detail": "full", "limit": float64(fullCeiling)})
	if env["ok"] != true {
		t.Fatalf("finding_list(detail=full, limit=%d) not ok: %v", fullCeiling, env)
	}
	if got := int(num(t, env, "count")); got != fullCeiling {
		t.Fatalf("count = %d, want the %d the ceiling caps at", got, fullCeiling)
	}
	if int(num(t, env, "total")) <= fullCeiling {
		t.Fatalf("total = %v, want more than full's ceiling so the cursor has a tail to point at", env["total"])
	}
	at, ai, present := nextCursor(t, env)
	if !present {
		t.Fatalf("at detail=full, limit=%d (== the default == full's ceiling), total > count and NO next_cursor: %v\n"+
			"the trigger is position (total > count), not limit < ceiling — a cursor withheld here is the "+
			"default==maxFull coincidence deciding reachability again", fullCeiling, env)
	}
	page2 := callEnvelope(t, cs, "finding_list", map[string]any{
		"task_id": float64(1), "detail": "full", "limit": float64(fullCeiling), "after_task_id": at, "after_id": ai})
	if page2["ok"] != true {
		t.Fatalf("page 2 not ok: %v", page2)
	}
	got := rowsOf(t, page2, "findings")
	if len(got) != recorded-fullCeiling {
		t.Fatalf("page 2 returned %d rows, want the %d past full's ceiling", len(got), recorded-fullCeiling)
	}
	for i, row := range got {
		if id, want := int(num(t, row, "id")), fullCeiling+1+i; id != want {
			t.Errorf("page 2 row %d has id %d, want %d — contiguous past the ceiling", i, id, want)
		}
	}
}

// promisesRowsBeyondReach matches the CONSTRUCTION family "some other call gets
// you rows you do not have" — a claim about a row COUNT. Two shapes, because
// either half can carry it: a verb of delivery whose object is rows ("returns
// further rows", "brings back the records"), or the quantity phrase on its own
// ("more findings", "the rest"). A family and not the one sentence in the tree
// today, deliberately: round 6's own lesson is that a clause whose only guard is
// the string its author had in mind can confirm nothing but that string, and this
// guard has to survive the next rewording of the clause it judges.
//
// What it must NOT match is a CAPABILITY claim — "detail=lean accepts a limit up
// to 120" names a ceiling this code has read and promises no rows, so it is true
// at every total — nor the partition clause's "the same rows", which says how
// values divide an answer rather than how many rows come back.
var promisesRowsBeyondReach = regexp.MustCompile(`(?i)\b(?:` +
	`(?:return|reach|bring|yield|give|come|fetch|get)\w*\s+(?:back\s+)?` +
	`(?:the\s+|its\s+|those\s+|further\s+|more\s+|additional\s+|remaining\s+|other\s+|extra\s+)*` +
	`(?:row|finding|record|result)s?` +
	`|(?:further|more|additional|remaining|extra|other)\s+(?:row|finding|record|result)s?` +
	`|the\s+(?:rest|remainder|tail)\b)`)

// TestFindingListPromisesNoRowsItHasNotCounted is the cell the cross-product
// guard structurally cannot hold, and the one round 6 shipped a false sentence
// into. Its fixture (pastEveryCeilingInEveryStatus) records 121 findings PER
// STATUS precisely so every cell CAPS; the cell where a promise about the tail is
// false is the one where there is no tail, and that cell cannot exist in a matrix
// built to cap.
//
// The sentence: route() (internal/tools/finding_list.go:158-164) returns ONE
// string and is reached from TWO positions whose truth conditions differ.
//
//	capRemedy   (:237-239)  called only under `if total > count` (:432), so a tail
//	                        provably exists and "returns further rows" is TRUE.
//	limitRefusal(:273-275)  emitted at :388-391, BEFORE either read
//	                        (ListFindings :396, ListFindingsManifest :402). No row
//	                        count is in scope. The same claim is asserted anyway.
//
// So the refusal's truth is a property of the STORE rather than of the arguments,
// which is exactly what the round-6 rule forbids: at detail=full with limit in
// 51..120 over a task with 3 open findings, a caller asking for headroom is told
// detail=lean "returns further rows for the same filter" and detail=lean returns
// the same three rows minus their narratives.
//
// Asserted as a PROPERTY and measured, not compared against a wording: if the
// refusal makes a row-count promise at all, the rows it promises have to exist —
// proved by making the calls and counting. A capability claim satisfies it
// vacuously at every total; a row-count claim satisfies it only where a tail is
// there, which is why the same assertion runs over two fixtures and only the
// small one is red. And the route may still be NAMED — that half is mandated by
// the `route-that-works` rule of TestFindingListSaysOnlyWhatTheCallersArgumentsMakeTrue
// (deleting it fails 24 of 192 cells), so it is asserted here too: the two rules
// cannot be satisfied by opposite edits.
func TestFindingListPromisesNoRowsItHasNotCounted(t *testing.T) {
	t.Parallel()
	for _, fx := range []struct {
		name       string
		perTask    int
		tailExists bool
	}{
		{"a small task, where there is no tail", 3, false},
		{"past every ceiling, where the tail is real", perStatus, true},
	} {
		t.Run(fx.name, func(t *testing.T) {
			cs := newTestClient(t)
			repo := repoDir(t, "mago-mcp")
			callEnvelope(t, cs, "task_create", map[string]any{"subject": "the refused caller's task", "brief": "the ask."})
			callEnvelope(t, cs, "task_create", map[string]any{"subject": "a second task in the same repo", "brief": "the ask."})
			startLaneIn(t, cs, 1, repo)
			startLaneIn(t, cs, 2, repo)
			for i := 1; i <= fx.perTask; i++ {
				recordOne(t, cs, 1, fmt.Sprintf("note %03d", i), nil)
			}
			recordOne(t, cs, 2, "task 2's note", nil)

			// Reported per RULE and not per cell, the convention the cross-product
			// guard sets: nine cells failing the same way are nine copies of one
			// defect, and a red that scrolls is a red nobody reads.
			cells := 0
			promised, unrouted := []string{}, []string{}

			for _, proj := range []struct {
				name, other   string
				max, otherMax int
			}{
				{"lean", "full", leanCeiling, fullCeiling},
				{"full", "lean", fullCeiling, leanCeiling},
			} {
				// The band: above THIS projection's ceiling, so the call is refused, and
				// still within the OTHER one's, so the refusal has a route to name.
				// DERIVED from the two ceilings rather than named, because which
				// projection has such a band at all is the fact the defect turns on —
				// full's is 51..120 and lean's is empty.
				if proj.max >= proj.otherMax {
					continue
				}
				for _, limit := range []int{proj.max + 1, (proj.max + 1 + proj.otherMax) / 2, proj.otherMax} {
					for _, scope := range []struct {
						name string
						args map[string]any
					}{
						{"unscoped", map[string]any{}},
						{"task", map[string]any{"task_id": float64(1)}},
						{"repo", map[string]any{"repo_path": repo}},
					} {
						cells++
						cell := fmt.Sprintf("%s/detail=%s/limit=%d", scope.name, proj.name, limit)
						args := map[string]any{"detail": proj.name, "limit": float64(limit)}
						for k, v := range scope.args {
							args[k] = v
						}
						env := callEnvelope(t, cs, "finding_list", args)
						if env["ok"] != false {
							t.Fatalf("%s: finding_list(%v) was ACCEPTED: %v — %d is above detail=%s's ceiling of %d, "+
								"so the sentence under test is the REFUSAL's and this cell has to be one",
								cell, args, env, limit, proj.name, proj.max)
						}
						next, _ := env["next"].(string)
						text := strings.Join(append([]string{next}, issuesOf(t, env)...), " | ")

						// What this caller can actually have, measured at both projections'
						// ceilings — the most either one returns for the very filter this
						// call composed. `there > here` is what "further rows" asserts, and
						// it is asked of the store because the refusal cannot ask it: the
						// refusal is composed before either read runs.
						count := func(detail string, lim int) (int, int) {
							t.Helper()
							q := map[string]any{"detail": detail, "limit": float64(lim)}
							for k, v := range scope.args {
								q[k] = v
							}
							e := callEnvelope(t, cs, "finding_list", q)
							if e["ok"] != true {
								t.Fatalf("%s: finding_list(%v) not ok: %v — %d is this projection's ceiling, "+
									"the last LEGAL value", cell, q, e, lim)
							}
							return int(num(t, e, "count")), int(num(t, e, "total"))
						}
						here, total := count(proj.name, proj.max)
						there, _ := count(proj.other, proj.otherMax)

						// Non-vacuity, in both directions: the small fixture must have no
						// tail (or a promise about one could be true and the cell proves
						// nothing) and the big one must have a real one (or the positive
						// control is not positive, and the assertion below could be passing
						// because nothing ever promises anything).
						if got := total > here; got != fx.tailExists {
							t.Fatalf("%s: detail=%s limit=%d returns %d of %d matching, so a tail exists = %v, want %v "+
								"— this fixture records %d findings on task 1 precisely to put the cell on that side "+
								"of the ceiling", cell, proj.name, proj.max, here, total, got, fx.tailExists, fx.perTask)
						}

						// Coexistence with `route-that-works`, which mandates the other
						// projection be named here: naming it stays required. Promising rows
						// through it does not become permitted by being required to name it.
						if !strings.Contains(text, "detail="+proj.other) {
							unrouted = append(unrouted, fmt.Sprintf("\t%s\n\t\t%q", cell, text))
						}
						if m := promisesRowsBeyondReach.FindString(text); m != "" && there <= here {
							promised = append(promised, fmt.Sprintf(
								"\t%s\n\t\t%q in %q\n\t\tmeasured: detail=%s limit=%d returns %d of %d matching, "+
									"detail=%s limit=%d returns %d of the same %d",
								cell, m, text, proj.name, proj.max, here, total, proj.other, proj.otherMax, there, total))
						}
					}
				}
			}

			if len(unrouted) > 0 {
				t.Errorf("route-not-named — %d of %d cells:\n%s\n\tthe refused `limit` is legal at the OTHER "+
					"projection, and that it is legal there is the one thing about this refusal the caller cannot "+
					"work out from its own arguments. Mandated by the `route-that-works` rule of "+
					"TestFindingListSaysOnlyWhatTheCallersArgumentsMakeTrue too (24 of its 192 cells refuse the "+
					"clause's deletion), so it is not this test's to remove",
					len(unrouted), cells, strings.Join(firstFew(unrouted), "\n"))
			}
			if len(promised) > 0 {
				t.Errorf("rows-promised-but-never-counted — %d of %d cells:\n%s\n\tthe refusal claims the other "+
					"projection returns FURTHER rows and there are none. It cannot know: the refusal is composed at "+
					"internal/tools/finding_list.go:388-391, BEFORE either read (:396/:402), so no row count is in "+
					"scope where route() (:158-164) is called from limitRefusal (:273-275). route()'s other caller, "+
					"capRemedy (:237-239), runs only under `total > count` (:432) — ONE sentence, two positions, and "+
					"only one of them has counted anything, which is why the same assertion is green on this test's "+
					"other fixture. What this refusal HAS read is the other projection's name and its ceiling; a "+
					"claim about rows is not its to make",
					len(promised), cells, strings.Join(firstFew(promised), "\n"))
			}
		})
	}
}

// firstFew trims a violation list to the three that read, the same cut the
// cross-product guard makes: the fourth copy of one defect teaches nothing and
// buries the first.
func firstFew(hits []string) []string {
	if len(hits) > 3 {
		return append(hits[:3:3], fmt.Sprintf("\t… and %d more", len(hits)-3))
	}
	return hits
}

// TestFindingListLimitDefaultsAndBounds covers the branches of `limit` that
// nothing reached: the default, and the refusal at both ends. An omitted limit
// and an explicit 0 are one branch on the wire (an integer field cannot carry
// "absent"), and both must mean the default rather than "no cap"; a negative one
// is a different branch and is refused.
//
// The ceiling is PER PROJECTION — 120 lean, 50 full — and each is a subtest, so
// raising one alone fails on its own line instead of hiding behind the other's
// Fatal. One scalar cannot serve both: the full row carries the narrative, which is
// the heavy column (the rates, their frame and its fixture are at
// internal/tools/finding_list.go:22-51 — the RATIO is frame-dependent too, 1.00x at
// a 60 KB title, so it is not restated here as a number).
func TestFindingListLimitDefaultsAndBounds(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one", "brief": "the ask."})
	openFinding(t, cs, 1, "the one finding", nil)

	// The default is 50 at BOTH projections, and 50 is full's ceiling — so the value
	// a caller lands on without asking is the maximum, and can never be refused.
	for _, args := range []map[string]any{
		{"task_id": 1},
		{"task_id": 1, "limit": 0},
		{"task_id": 1, "detail": "full"},
	} {
		env, _ := listFindings(t, cs, args)
		if got := int(num(t, env, "limit")); got != 50 {
			t.Errorf("finding_list(%v) echoed limit = %d, want the documented default 50 — an unbounded read is "+
				"what a caller lands on when 0 is taken literally", args, got)
		}
	}

	for _, c := range []struct {
		detail string
		max    int
	}{{"lean", 120}, {"full", 50}} {
		t.Run("detail="+c.detail, func(t *testing.T) {
			at := callEnvelope(t, cs, "finding_list",
				map[string]any{"task_id": 1, "detail": c.detail, "limit": c.max})
			if at["ok"] != true {
				t.Fatalf("finding_list(detail=%s, limit=%d) was refused: %v — %d is this projection's ceiling, so "+
					"it is the last LEGAL value, not the first illegal one", c.detail, c.max, at, c.max)
			}
			for _, bad := range []int{c.max + 1, -1} {
				env := callEnvelope(t, cs, "finding_list",
					map[string]any{"task_id": 1, "detail": c.detail, "limit": bad})
				if env["ok"] != false {
					t.Fatalf("finding_list(detail=%s, limit=%d) was accepted: %v — %d is this projection's maximum, "+
						"and a negative limit is not a cap at all. A single ceiling cannot serve both: at ~460.9 B a "+
						"lean row against ~1,064.9 B a full one — reply bytes, marginal per row, at the fixture "+
						"stated in internal/tools/finding_list.go:31-51 — 120 MODELS full at ~128 KB and 52 guts the "+
						"cross-repo query",
						c.detail, bad, env, c.max)
				}
				// Both halves of the refusal, and each has to be read where it is SAID:
				// bare Contains(c.max) passes on the other projection's ceiling (50 is
				// already in "omit it for 50"), and the default half was asserted at
				// neither projection.
				raw, _ := json.Marshal(env)
				if s := string(raw); !strings.Contains(s, fmt.Sprintf("1 and %d", c.max)) || !strings.Contains(s, "omit it for 50") {
					t.Errorf("the refusal of detail=%s limit=%d does not offer the range 1..%d and the default 50: %s "+
						"— a caller cannot fix what the refusal does not name, naming the other projection's bound is "+
						"worse than naming none, and a default named as anything but 50 sends the caller back through "+
						"this same refusal", c.detail, bad, c.max, raw)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// repo_path — one key, canonical on both sides, and on the read surface
// ---------------------------------------------------------------------------

// TestRepoPathIsCanonicalOnBothSides is the write side and the read side of one
// key. task_start stores what the caller passed and finding_list filters on
// `t.repo_path = ?`, so "/repo" and "/repo/." are two repos to that WHERE clause
// and one directory to everything else — and the cross-task query answers
// "nothing outstanding" for a repo full of open findings.
//
// Both sides Clean, and ONLY when non-empty: filepath.Clean("") returns ".", so
// an unconditional Clean turns "no repo scope" into a filter on "." — a relative
// path the column never holds, matching zero tasks.
func TestRepoPathIsCanonicalOnBothSides(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one", "brief": "the ask."})

	// The WRITE side: an uncanonical spelling of the directory task_start stats,
	// composes the worktree from (worktreePath already Cleans, lane.go:29) and
	// stores raw.
	startLaneIn(t, cs, 1, repo+"/./")
	openFinding(t, cs, 1, "recorded under an uncanonical repo", nil)

	_, rows := listFindings(t, cs, map[string]any{"repo_path": repo})
	if got, want := listTitles(t, rows), []string{"recorded under an uncanonical repo"}; !sameStrings(got, want) {
		t.Errorf("finding_list(repo_path=%q) = %v, want %v — task_start stored the raw spelling, so the repo the "+
			"caller names and the repo the column holds are different strings for the same directory. The stored "+
			"key has to be canonical, at the one writer that has it (taskStart)", repo, got, want)
	}

	// The READ side: the canonical spelling is stored, an uncanonical one asked for.
	// Concatenated rather than built with filepath.Join, which Cleans its own result
	// — a Join'd fixture arrives canonical and leaves the reader's Clean untested.
	asked := repo + "/nested/.."
	_, rows = listFindings(t, cs, map[string]any{"repo_path": asked})
	if got, want := listTitles(t, rows), []string{"recorded under an uncanonical repo"}; !sameStrings(got, want) {
		t.Errorf("finding_list(repo_path=%q) = %v, want %v — the filter is canonicalised at the reader too, or a "+
			"caller that composed the path from parts gets a clean answer off a scope that matched nothing",
			asked, got, want)
	}

	// And an OMITTED repo_path is still no scope at all — the Clean("") == "." trap.
	_, every := listFindings(t, cs, map[string]any{})
	if len(every) != 1 {
		t.Errorf("finding_list with no repo_path returned %v, want the one finding of every task. "+
			"filepath.Clean(\"\") is \".\", so Cleaning unconditionally turns \"no repo scope\" into a filter on a "+
			"relative path the column never holds — every unscoped read then answers nothing", listTitles(t, every))
	}
}

// TestFindingListRefusesANonAbsoluteRepoPath mirrors task_start's own up-front
// check (taskStart's `!filepath.IsAbs(repo)` refusal). The column only ever holds absolute paths, so a
// relative one can match zero tasks and nothing else — and answered as "no open
// findings in this scope" it tells the caller the repo is clean when what
// happened is that the scope was unusable.
func TestFindingListRefusesANonAbsoluteRepoPath(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one", "brief": "the ask."})
	startLaneIn(t, cs, 1, repoDir(t, "mago-mcp"))
	openFinding(t, cs, 1, "outstanding", nil)

	for _, rel := range []string{"mago-mcp", "./mago-mcp", "../mago-mcp", "~/Code/mago-mcp"} {
		env := callEnvelope(t, cs, "finding_list", map[string]any{"repo_path": rel})
		if env["ok"] != false {
			t.Errorf("finding_list(repo_path=%q) was accepted: %v — the same argument task_start refuses up front "+
				"is accepted here and silently matches nothing", rel, env)
		}
		if raw, _ := json.Marshal(env); !strings.Contains(strings.ToLower(string(raw)), "absolute") {
			t.Errorf("the refusal of repo_path=%q never says absolute: %s", rel, raw)
		}
	}
}

// TestFindingListDistinguishesAnUnknownRepoFromACleanOne: zero rows has two
// causes and they need different answers. The repo is clean — a real answer — or
// no task ever opened a lane there, which is a symlinked realpath, a typo'd
// absolute path, or a repo whose tasks all sit at the empty string.
// Canonicalisation narrows the second cause; it does not remove it.
func TestFindingListDistinguishesAnUnknownRepoFromACleanOne(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	known := repoDir(t, "mago-mcp")
	unknown := repoDir(t, "never-opened-a-lane")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one", "brief": "the ask."})
	startLaneIn(t, cs, 1, known)

	clean := callEnvelope(t, cs, "finding_list", map[string]any{"repo_path": known})
	if clean["ok"] != true {
		t.Fatalf("finding_list on a known repo not ok: %v", clean)
	}
	if got := issuesOf(t, clean); len(got) != 0 {
		t.Errorf("finding_list on a repo whose tasks have no findings declared %v, want nothing. Zero findings on "+
			"a KNOWN repo is the answer to the question, not a caveat on it", got)
	}

	miss := callEnvelope(t, cs, "finding_list", map[string]any{"repo_path": unknown})
	if miss["ok"] != true {
		t.Fatalf("finding_list on an unknown repo not ok: %v — an absolute path that matches no task is not a "+
			"bad argument, it is an empty scope worth declaring", miss)
	}
	got := issuesOf(t, miss)
	if len(got) == 0 {
		t.Errorf("finding_list(repo_path=%q) matched no task at all and declared nothing — reported identically "+
			"to a clean repo, so the caller reads \"nothing outstanding\" off a scope that never covered anything",
			unknown)
	}
	if !strings.Contains(strings.Join(got, " | "), "repo_path") {
		t.Errorf("the declaration does not name repo_path: %v — the argument that produced the empty scope is "+
			"the one thing the caller has to fix", got)
	}
}

// TestRepoPathIsOnTheReadSurface puts the stored key where a reader can find it.
// finding_list's repo scope is only usable if something tells a caller what the
// repo IS, and the value is now a lane fact like branch and worktree_path.
func TestRepoPathIsOnTheReadSurface(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "never started", "brief": "the ask."})

	started := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if started["repo_path"] != repo {
		t.Errorf("task_start returned repo_path = %v, want %q — the reply that WRITES the key is the first place "+
			"a caller can read back what was stored, and after canonicalisation what it was stored AS",
			started["repo_path"], repo)
	}
	// The idempotent already-open reply is a SECOND envelope, built separately.
	again := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if again["repo_path"] != repo {
		t.Errorf("the already-open task_start envelope returned repo_path = %v, want %q — task_start has two "+
			"envelopes and they are assembled independently", again["repo_path"], repo)
	}

	for _, detail := range []string{"manifest", "operative", "full"} {
		if env := readAt(t, cs, 1, detail); env["repo_path"] != repo {
			t.Errorf("detail=%s task_read returned repo_path = %v, want %q", detail, env["repo_path"], repo)
		}
	}
	// A task with no lane has no repo to report and says nothing about it — the
	// key belongs INSIDE the existing lane block, not in a branch of its own.
	if v, present := readAt(t, cs, 2, "operative")["repo_path"]; present {
		t.Errorf("a task that never opened a lane carries repo_path = %v — branch, worktree_path and "+
			"watch_command are already gated on one condition (readTask's single `if task.WorktreePath != \"\"` "+
			"block), and a second branch "+
			"testing the same thing is how the two answers start disagreeing", v)
	}

	// task_list stays payload-neutral: it projects explicit per-row envelopes and
	// never marshals store.Task, so the new field costs it nothing — and must not
	// start to. It is the tool a real client refused at 56,771 B.
	list := callEnvelope(t, cs, "task_list", map[string]any{"lane": true})
	for i, row := range rowsOf(t, list, "tasks") {
		if v, present := row["repo_path"]; present {
			t.Errorf("task_list tasks[%d] grew repo_path = %v — every key on that row is paid once per task, "+
				"which is what pushed the full list past a real client's ceiling", i, v)
		}
	}
}

// ---------------------------------------------------------------------------
// finding_resolve — one transaction, and the task pre-check inside it
// ---------------------------------------------------------------------------

// TestFindingResolveRefusesAnUnknownResolvingTask is criterion 4's "a task id"
// half meeting the foreign key behind it. resolved_by REFERENCES tasks(id), so an
// id that does not exist comes back as `FOREIGN KEY constraint failed (787)`
// under next: "check server logs, then retry" — a refusal naming an SQLite error
// code for a mistyped argument, with advice that cannot work, since retrying
// sends the same id. RecordFinding already asks first (findings.go:204-214).
func TestFindingResolveRefusesAnUnknownResolvingTask(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	id := openFinding(t, cs, 1, "closed by a task that does not exist", nil)

	env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved",
		"resolution": "closed by task 999", "resolved_by_task": 999})
	if env["ok"] != false {
		t.Fatalf("finding_resolve(resolved_by_task=999) was accepted: %v — resolved_by REFERENCES tasks(id)", env)
	}
	if env["reason"] != "not-found" {
		t.Errorf("reason = %v, want not-found — a mistyped task id is the caller's to fix, and every other "+
			"unknown-id path in this server answers not-found", env["reason"])
	}
	raw, _ := json.Marshal(env)
	if !strings.Contains(string(raw), "999") {
		t.Errorf("the refusal never names the task id: %s — the argument to fix is the one thing it has to say", raw)
	}
	for _, leak := range []string{"FOREIGN KEY", "787", "check server logs"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("the refusal leaks %q: %s — under \"check server logs, then retry\" that is untrue twice: "+
				"nothing is wrong with the server, and a retry sends the same id", leak, raw)
		}
	}

	// Nothing half-applied. The UPDATE and the read-back belong in ONE
	// transaction, so a refused resolve leaves the finding exactly as it was.
	_, rows := listFindings(t, cs, map[string]any{"task_id": 1})
	if got, want := listTitles(t, rows), []string{"closed by a task that does not exist"}; !sameStrings(got, want) {
		t.Errorf("finding_list after the refused resolve = %v, want %v still open", got, want)
	}
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved", "resolution": "closed with no task id at all"}); env["ok"] != true {
		t.Errorf("the finding could not be resolved after the refusal: %v — a refused resolve must leave it "+
			"closable", env)
	}
}

// ---------------------------------------------------------------------------
// task_read's findings section — bounded, declared, and the SECOND producer
// ---------------------------------------------------------------------------

// TestTaskReadBoundsItsFindingsSectionAndDeclaresIt bounds the one read in this
// diff that was not: the section shipped with Limit: 0 and a discarded total, so it
// returned every row a task had. It now passes Limit: maxReadFindings and consumes
// `total` to declare the gap (readTask's findings section, internal/tools/task_read.go)
// — which is what this test pins. At the verbatim projection a row models ~1,064.9 B on the
// wire against ~460.9 B at manifest (the frame and its fixture are at
// internal/tools/finding_list.go:31-51), so task 83's own 21 notes model ~22 KB.
// A model of the slope and not a bound: no free-text column has a length contract.
//
// And it is the guard for B3's restructuring. readTask had exactly ONE issues
// producer, which is why B3 conceded no test could catch a regression to
// `env["issues"] =`. A findings-cap declaration is the SECOND producer on the same
// returned slice, so a read asking for brief + brief_addenda + findings over the
// cap pins both messages — and an assignment loses whichever came first.
func TestTaskReadBoundsItsFindingsSectionAndDeclaresIt(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "many notes", "brief": "the ask."})
	toGreen(t, cs, 1)
	const recorded = 21 // task 83's own count, across three rounds
	for i := 1; i <= recorded; i++ {
		openFinding(t, cs, 1, fmt.Sprintf("note %02d", i), map[string]any{"round": 1})
	}

	for _, detail := range []string{"manifest", "operative", "full"} {
		env := readWithSections(t, cs, 1, detail, "brief", "brief_addenda", "findings")
		rows := rowsOf(t, env, "findings")
		if len(rows) == 0 || len(rows) >= recorded {
			t.Errorf("detail=%s returned %d of %d findings, want a fixed internal cap between the two. Uncapped "+
				"(the Limit: 0 this section shipped with) it returns every row a task ever recorded, at a modelled "+
				"~1,064.9 B a verbatim row, which is the unbounded payload task 83 exists to have removed",
				detail, len(rows), recorded)
		}
		// The anchor is NOT capped: it is how a reader learns what the section left
		// out, and it is ~20 bytes.
		if c := int(num(t, env, "findings_open")); c != recorded {
			t.Errorf("detail=%s findings_open = %d, want all %d — the count is the cheap truth about the section, "+
				"so capping it too would hide the very rows the cap dropped", detail, c, recorded)
		}
		iss := issuesOf(t, env)
		joined := strings.Join(iss, " | ")
		if !strings.Contains(joined, "finding_list") || !strings.Contains(joined, fmt.Sprint(recorded)) {
			t.Errorf("detail=%s issues = %v, want the cap declared with the total (%d) and finding_list named. A "+
				"truncated section that says nothing is the silent cap criterion 4 forbids, and finding_list is "+
				"where the rest is readable", detail, iss, recorded)
		}
		// Criterion 6: task_read's findings section stays a deliberate PREVIEW and its
		// pointer names finding_list as the COMPLETE, PAGED surface. Task 91 gives
		// finding_list a keyset cursor, so "read the rest there" is now "page through
		// the rest there"; the pre-91 pointer stopped at "states plainly when a tail is
		// past its ceiling", which described the dead end this task removes.
		if !regexp.MustCompile(`(?i)\bpage`).MatchString(joined) {
			t.Errorf("detail=%s issues = %v, want the finding_list pointer to name it as the COMPLETE, PAGED surface "+
				"— a caller can now page the whole tail there, so the pointer must say so rather than describe the "+
				"pre-91 ceiling as a place a tail is left unreachable", detail, iss)
		}
		// And the pointer has to reach the rows THIS level dropped. The filter carries
		// status=open only at operative; at full and manifest the section counts every
		// status while finding_list defaults to open, so a pointer with no `status` is a
		// strictly narrower query than the one that was capped — a resolved row in the
		// tail is unreachable from it. Named at operative it would be wrong the other
		// way, describing a scope the cap did not apply to.
		named, wantNamed := strings.Contains(joined, "status="), detail != "operative"
		if named != wantNamed {
			t.Errorf("detail=%s: the finding_list pointer names `status=` = %v, want %v: %v — task_read sets the "+
				"status filter only at operative, and finding_list defaults to open, so at the other two levels the "+
				"pointer must widen `status` or it cannot return the tail it just declared", detail, named, wantNamed, iss)
		}
		// And `Contains(joined, "status=")` cannot tell a FOLLOWABLE pointer from an
		// unfollowable one — which is how the section shipped `status=open|resolved|
		// withdrawn`, satisfying that check and answering `ok=false, "unknown status:
		// open|resolved|withdrawn"` when pasted. There is no status=all. So every value
		// the pointer emits is checked against the enum the tool itself validates on,
		// and the pointer must be a call a caller can paste rather than a template with
		// a hole in it.
		for _, m := range regexp.MustCompile(`status=([^\s,)]+)`).FindAllStringSubmatch(joined, -1) {
			if !store.IsValidFindingStatus(m[1]) {
				t.Errorf("detail=%s: the pointer emits status=%q, which is not one of %v: %v — a pointer is a call "+
					"the caller PASTES, and an illegal value comes back as a refusal naming the pointer's own text",
					detail, m[1], store.ValidFindingStatuses, iss)
			}
		}
		if strings.Contains(joined, "…") {
			t.Errorf("detail=%s: the pointer carries an ellipsis: %v — `limit=…` is not a value either, and a "+
				"caller that pastes it is refused before the call is made", detail, iss)
		}
		if detail == "manifest" {
			continue // every heavy body is a byte count here, so nothing was degraded
		}
		if !strings.Contains(joined, "brief_addenda") || len(iss) < 2 {
			t.Errorf("detail=%s issues = %v, want BOTH declarations on one slice: the brief_addenda degradation "+
				"AND the findings cap. This is the assertion B3's restructuring exists for — with one producer, a "+
				"regression to `env[\"issues\"] =` is invisible; with two, whichever ran first disappears",
				detail, iss)
		}
	}
}

// ---------------------------------------------------------------------------
// review_close(revise) — a read pointer, not a step
// ---------------------------------------------------------------------------

// TestReviseCloseNamesTheRoundsRequiredItems closes the brief's second
// consequence at the one moment it bites: the round that just demanded changes.
// A READ pointer creates no obligation — with nothing recorded finding_list
// answers "no open findings in this scope" — and it is the only place the next
// round's reader is told the list exists at all.
func TestReviseCloseNamesTheRoundsRequiredItems(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "revises once", "brief": "the ask."})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	round := func(proposal, decision string) map[string]any {
		t.Helper()
		for _, c := range store.ValidCheckers {
			callEnvelope(t, cs, "review_report", map[string]any{
				"task_id": 1, "checker": c, "verdict": "pass", "report": "report from " + c})
		}
		callEnvelope(t, cs, "review_consolidate", map[string]any{
			"task_id": 1, "proposal": proposal, "report": "the consolidation"})
		if decision == "ship" {
			verifyPass(t, cs, 1)
		}
		env := callEnvelope(t, cs, "review_close", map[string]any{
			"task_id": 1, "decision": decision, "notes": "round notes"})
		if env["ok"] != true {
			t.Fatalf("review_close(%s) not ok: %v", decision, env)
		}
		return env
	}

	next, _ := round("revise", "revise")["next"].(string)
	if !strings.Contains(next, "finding_list") {
		t.Errorf("review_close(revise) next = %q — it never names finding_list. The brief's second consequence is "+
			"that a revise round's items survive only as prose the next round cannot check off; the closer is the "+
			"one reply the next round's reader is guaranteed to see", next)
	}
	if !strings.Contains(next, "required") {
		t.Errorf("review_close(revise) next = %q, want the required=true filter named — without it finding_list "+
			"returns every carried note too, which is not the round's check-off list", next)
	}

	// The SHIP close gains nothing. A read pointer on a revise is an availability;
	// the same string on a ship reads as "clear these first", which is exactly the
	// obligation the gating constraint forbids.
	if s, _ := round("ship", "ship")["next"].(string); strings.Contains(s, "finding") {
		t.Errorf("review_close(ship) next = %q mentions findings — no finding may appear in another tool's `next` "+
			"as a step, and a shipped round has no items to re-read", s)
	}
}

// ---------------------------------------------------------------------------
// refusals stay small
// ---------------------------------------------------------------------------

// TestRefusalsDoNotEchoAWholeArgumentBack: a refusal exists to name the legal
// values. Echoing the rejected one back whole makes the reply as large as the
// argument — a 70 KB `status` yields a 71,841-byte refusal, larger than the
// 56,771 B payload a real client refused, reintroduced through an error path.
// The caller already has its own copy of what it sent.
func TestRefusalsDoNotEchoAWholeArgumentBack(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	id := openFinding(t, cs, 1, "x", nil)
	huge := strings.Repeat("s", 70*1024)

	// This task's OWN echo sites are FIVE: three refusal echoes on finding_list, one on
	// finding_resolve — the four echo-site cells this table opens with (the fifth cell
	// is addendum-2's reach-guard, which is not an echo site today) — plus the
	// success-path echo in findingList's EMPTY-SCOPE declaration, which is an accepted
	// value and cannot join this table at all (see the test below it, and why).
	//
	// The cells after the reach-guard are task 92's sweep: the vocabulary refusals
	// OUTSIDE the findings surface (task 84 recorded them as a carried finding rather
	// than patching the one that was measured; task 92's registry walk then measured
	// ALL of them and swept them together with the reply budget). They stay in THIS
	// table because its 4 KB screen is the only guard that notices an un-wrapped site
	// now that the budget exists: the budget truncates a 70 KB echo to the 32 KiB
	// ceiling, so the walk stays green while the refusal is still ~8x this screen.
	// The remaining un-swept shape is the error PASSTHROUGH, where the caller's bytes
	// are already inside an error string and truncEcho has nothing to wrap — bounded
	// by the budget, unreachable by any cell here.
	//
	// finding_record's `seat` and `class` are NOT here. They are declared as enums in
	// an explicit InputSchema, so the SDK refuses an unknown value before the handler
	// runs and the reply is its validation error, not an envelope — the handler's own
	// echo is reachable only by a direct Go caller.
	for _, c := range []struct {
		tool, field string
		args        map[string]any
	}{
		{"finding_list", "status", map[string]any{"task_id": 1, "status": huge}},
		{"finding_list", "detail", map[string]any{"task_id": 1, "detail": huge}},
		{"finding_list", "repo_path", map[string]any{"task_id": 1, "repo_path": huge}},
		{"finding_resolve", "status", map[string]any{"finding_id": id, "status": huge, "resolution": "r"}},
		// Addendum-2 (task 92) regression cell, not an echo site: repo_path riding
		// BESIDE a refused limit. limit=120 exceeds detail=full's ceiling of 50, so
		// the reply is limitRefusal's — composed with the unbounded
		// FindingFilter.RepoPath inside the composers' reach (finding_list.go:276).
		// Today no composer interpolates it, so this cell passes; it exists so the
		// one-line future mistake of adding `repo_path` to a composed refusal turns
		// this screen red instead of shipping a 71,999-byte refusal.
		{"finding_list", "repo_path beside a refused limit", map[string]any{"repo_path": "/" + huge, "detail": "full", "limit": 120}},
		// The task-92 sweep cells: every vocabulary refusal outside the findings
		// surface. Each vocabulary check runs before any store read, so task 1's
		// state never matters and the refusal under test is always the one reached.
		{"task_list", "status", map[string]any{"status": huge}},
		{"drift_check", "verdict", map[string]any{"task_id": 1, "verdict": huge, "report": "r"}},
		{"task_advance", "to_stage", map[string]any{"task_id": 1, "to_stage": huge, "evidence": "e"}},
		{"verify", "tier", map[string]any{"task_id": 1, "tier": huge, "evidence": "e", "residual": "r", "verdict": "pass"}},
		{"verify", "verdict", map[string]any{"task_id": 1, "tier": "static", "evidence": "e", "residual": "r", "verdict": huge}},
		{"review_report", "checker", map[string]any{"task_id": 1, "checker": huge, "verdict": "pass", "report": "r"}},
		{"review_report", "verdict", map[string]any{"task_id": 1, "checker": "security", "verdict": huge, "report": "r"}},
		{"review_consolidate", "proposal", map[string]any{"task_id": 1, "proposal": huge, "report": "r"}},
		{"review_close", "decision", map[string]any{"task_id": 1, "decision": huge}},
	} {
		env := callEnvelope(t, cs, c.tool, c.args)
		if env["ok"] != false {
			t.Fatalf("%s(%s=70KB) was accepted: %v", c.tool, c.field, env)
		}
		raw, _ := json.Marshal(env)
		if len(raw) > 4096 {
			t.Errorf("%s's refusal of a 70KB %s is %d bytes — the rejected value is echoed back whole. Truncate "+
				"the ECHO rather than capping the field: the refusal has to name the legal values, not repeat the "+
				"illegal one", c.tool, c.field, len(raw))
		}
	}
}

// TestAnAcceptedRepoPathIsNotEchoedWholeEither is the ACCEPTED-value half of the
// same class, and it cannot join the table above: that loop Fatals on ok != false
// before it reaches the size screen, so an ok=true reply is structurally invisible
// to it — the round's own evidence could not have seen this.
//
// finding_list's empty-scope declaration appends `repo_path` raw, 43 lines below
// the truncEcho already applied to the same variable on the refusal path. An
// absolute 70 KB path is a legal argument that matches zero tasks, so it answers
// ok=true in 72,141 bytes: an unbounded reply with no rejected value anywhere in it.
func TestAnAcceptedRepoPathIsNotEchoedWholeEither(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	env := callEnvelope(t, cs, "finding_list", map[string]any{"repo_path": "/" + strings.Repeat("s", 70*1024)})
	if env["ok"] != true {
		t.Fatalf("finding_list(repo_path=70KB absolute) not ok: %v — the path is absolute and Clean, so it is "+
			"ACCEPTED and merely matches nothing; the echo under test is on the success path", env)
	}
	// Non-vacuity: the empty-scope branch is the echo site, so a reply that never
	// reached it would satisfy the size screen for the wrong reason.
	if joined := strings.Join(issuesOf(t, env), " | "); !strings.Contains(joined, "EMPTY SCOPE") {
		t.Fatalf("issues = %v, want the empty-scope declaration — that branch is where repo_path is echoed, and "+
			"without it the size assertion below passes without exercising anything", joined)
	}
	if raw, _ := json.Marshal(env); len(raw) > 4096 {
		t.Errorf("the empty-scope declaration echoes the whole 70KB repo_path back: %d bytes at ok=true. "+
			"maxEchoBytes is not a refusal-path rule — a reply as large as its argument is the payload a real "+
			"client refused, whether or not anything was rejected", len(raw))
	}
}

// ---------------------------------------------------------------------------
// round 6 — every caller-facing sentence is DERIVED from the caller's arguments
// ---------------------------------------------------------------------------
//
// Five rounds each fixed one false sentence in this tool BY HAND and minted a
// new one. The last (round 5, F1) was internal/tools/finding_list.go:239: the
// terminal band composed `changes := "resolving or withdrawing findings, which
// takes them out of the open set"` without reading `filter.Status` at all, so at
// status=resolved and status=withdrawn it named an action that moves the tail
// AWAY, and the one other clause was suppressed by the `filter.TaskID == 0`
// guard — a sentence with ZERO true remedies in it, reachable on valid input.
//
// What all five have in common is not the wording. It is that each clause was
// composed for a REMEMBERED subset of the arguments and shipped under a guard
// that was a hand-written expected string, so the guard could only ever confirm
// the sentence the author already had in mind. The rule this file adopts now:
//
//	no clause may name an axis (task_id, repo_path, status, required, detail,
//	limit), a value, or a call without the code having READ that axis from the
//	filter or the caller's position — and any such clause ships under the
//	enumerating cross-product guard below, not under a case per remembered axis.
//
// So the assertions here are PROPERTIES of the emitted text against the cell's
// own coordinates, never equality with prose. F1 fails rule `resolve-clause-at-
// non-open` by construction, and so do its four siblings.

// narrowsByStatusOrRequired matches the wrong-verb construction: `status` or
// `required` offered under a NARROWING verb. Both are false in the same way and
// for different reasons. `status` PARTITIONS — every row has exactly one, so
// changing it returns a DISJOINT set and never this answer's tail
// (internal/tools/finding_list.go:227-229 states this and the remedy at :235 and
// the refusal at :146 both contradict it). `required` cannot be turned OFF
// through this schema at all (a bool with omitempty), so it is not even a cover.
//
// A NEGATIVE guard over a construction family, deliberately: the round's own rule
// forbids shipping a clause whose only guard is a hand-written expected string,
// and that prohibition is about POSITIVE guards — a matcher that forbids a false
// construction cannot mandate a true one into existence.
var narrowsByStatusOrRequired = regexp.MustCompile(`(?i)\b(narrow|filter|restrict)\w*\b[^.]{0,80}\b(status|required)\b`)

// offersToResolveOrWithdraw matches the clause F1 shipped. Matched on the
// lifecycle VERB rather than the status word, and applied only to the cap
// DECLARATION (never to `next`), because `next` legitimately echoes the status a
// caller asked for — "121 of 122 resolved finding(s)" is a count, not a remedy.
var offersToResolveOrWithdraw = regexp.MustCompile(`(?i)\b(resolv|withdraw)`)

// namedCall extracts a finding_list invocation a reply's own text points at. A
// pointer is a call the caller PASTES, so the only proof it is legal is making it
// — the same claim task_read's pointer got wrong with `status=open|resolved|
// withdrawn`, which satisfied every string check and answered ok=false.
var namedCall = regexp.MustCompile(`finding_list\([^)]*\)`)

// narrowingClause / backquotedAxis pull the axis names a reply offers under a
// NARROWING verb. finding_list backquotes every axis it names and narrowing() is
// the one clause that composes them under such a verb, so the extraction is the
// verb plus the backquoted run it introduces — "Raise `limit`" sits before the
// verb and is not one of them.
var (
	narrowingClause = regexp.MustCompile("(?i)\\b(?:narrowing|narrow|restricting|split the read by)(?:\\s+by)?\\s+" +
		"((?:`[a-z_]+`(?:\\s+or\\s+)?)+)")
	backquotedAxis = regexp.MustCompile("`([a-z_]+)`")
)

// axesOfferedAsNarrowing is that extraction. A list, because the clause offers
// several at once ("narrowing `task_id` or `repo_path`") and each one is a separate
// claim about what changes the answer.
func axesOfferedAsNarrowing(text string) []string {
	out := []string{}
	for _, m := range narrowingClause.FindAllStringSubmatch(text, -1) {
		for _, a := range backquotedAxis.FindAllStringSubmatch(m[1], -1) {
			out = append(out, a[1])
		}
	}
	return out
}

// reissue makes a cell's own call again with one argument changed. mustPasteable
// proves a call the text NAMES is legal; this proves an offer stated as an axis or
// a projection is not a no-op — the difference between what a remedy says and what
// happens when the caller does it, which is the only place a coarser-than-needed
// axis or an unaccepted projection shows up.
func reissue(t *testing.T, cs *mcp.ClientSession, args, change map[string]any) map[string]any {
	t.Helper()
	with := map[string]any{}
	for k, v := range args {
		with[k] = v
	}
	for k, v := range change {
		with[k] = v
	}
	return callEnvelope(t, cs, "finding_list", with)
}

// namedStatus / namedDetail are the argument VALUES a reply hands a caller. Both
// are enum-valued, so an emitted value that is not in the enum is a pointer the
// tool refuses.
var (
	namedStatus = regexp.MustCompile(`status=([^\s,)]+)`)
	namedDetail = regexp.MustCompile(`detail=([^\s,)]+)`)
)

// The ceilings as a CALLER sees them. tests/ is black box and cannot read the
// unexported constants; they are pinned to the constants that enforce them by
// internal/tools/finding_list_test.go and to the refusals by
// TestFindingListLimitDefaultsAndBounds, so restating them here is a coordinate
// system and not a second source of truth.
const (
	leanCeiling = 120
	fullCeiling = 50
	anyCeiling  = leanCeiling // the highest ceiling any projection has
	perStatus   = anyCeiling + 1
)

// recordOne is openFinding without the per-call tool-advertisement lookup, so a
// fixture can write several hundred rows without paying a tools/list round trip
// for each one.
func recordOne(t *testing.T, cs *mcp.ClientSession, task float64, title string, extra map[string]any) float64 {
	t.Helper()
	args := map[string]any{
		"task_id":   task,
		"seat":      "security",
		"title":     title,
		"narrative": title + ": the reply is built without a row cap, then a client with a token ceiling refuses it",
		"citation":  "internal/tools/finding_list.go:239",
		"class":     "defect",
	}
	for k, v := range extra {
		args[k] = v
	}
	env := callEnvelope(t, cs, "finding_record", args)
	if env["ok"] != true {
		t.Fatalf("finding_record(%q) not ok: %v", title, env)
	}
	return findingIDOf(t, env)
}

// pastEveryCeilingInEveryStatus is the cross-product fixture. Every cell below
// must CAP — a cell that returns everything has no declaration to assert on — and
// the cells run at limit=120, the highest ceiling this tool has, in each of the
// three statuses. So each status needs more than 120 rows of its own, and `status`
// is the one axis where a single pile cannot serve all three: it partitions.
//
// Task 1's findings are all `required`, so a required=true cell caps too; task 2's
// are not and live in the same repo, so repo scope is genuinely wider than task
// scope and required=true is not a no-op at repo scope.
//
// EVERY offerable axis must also be able to narrow at every scope the cells pass,
// which is what the second repo and task 2's required row are for. The rule
// `offer-that-changes-nothing` re-issues each offered axis and requires `total` to
// drop, and in a fixture with ONE repo the drop is unavailable for a reason that
// has nothing to do with the tool: an unscoped read and a read scoped to the only
// repo there is match the same rows, so `repo_path` changes nothing when offered
// and the rule cannot tell a real offer from a no-op. Same for `required`: with
// task 2's rows all unrequired, repo+required is exactly task 1, and narrowing
// that to task_id=1 also changes nothing. So:
//
//	task 1 (repo)     perStatus rows per status, all required
//	task 2 (repo)     one unrequired AND one required row per status
//	task 3 (a SECOND repo)  one required row per status
//
// which leaves every (scope × required) cell with a strictly wider answer than the
// axis it is offered narrows to.
func pastEveryCeilingInEveryStatus(t *testing.T, cs *mcp.ClientSession, repo string) {
	t.Helper()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "past every ceiling", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "a second task in the same repo", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "a task in a SECOND repo", "brief": "the ask."})
	startLaneIn(t, cs, 1, repo)
	startLaneIn(t, cs, 2, repo)
	startLaneIn(t, cs, 3, repoDir(t, "another-repo"))

	close := func(id float64, status string) {
		t.Helper()
		if status == "open" {
			return
		}
		if env := callEnvelope(t, cs, "finding_resolve", map[string]any{
			"finding_id": id, "status": status,
			"resolution": "closed by the fixture, with evidence"}); env["ok"] != true {
			t.Fatalf("finding_resolve(%s) not ok: %v", status, env)
		}
	}
	for _, status := range []string{"open", "resolved", "withdrawn"} {
		for i := 1; i <= perStatus; i++ {
			close(recordOne(t, cs, 1, fmt.Sprintf("%s %03d", status, i),
				map[string]any{"round": 1, "required": true}), status)
		}
		close(recordOne(t, cs, 2, "task 2's "+status, nil), status)
		close(recordOne(t, cs, 2, "task 2's required "+status,
			map[string]any{"round": 1, "required": true}), status)
		close(recordOne(t, cs, 3, "the second repo's "+status,
			map[string]any{"round": 1, "required": true}), status)
	}
}

// replyText splits a reply into the two things a caller reads: the `next` line
// and the declaration in `issues`. They are asserted on separately because they
// answer different questions — `next` summarises what came back, `issues`
// explains what did NOT — and a rule aimed at one is a false positive on the
// other.
func replyText(t *testing.T, env map[string]any) (next, declaration string) {
	t.Helper()
	next, _ = env["next"].(string)
	raw, present := env["issues"].([]any)
	if !present {
		t.Fatalf("the reply carries no `issues` array (keys: %v)", keysOf(env))
	}
	parts := make([]string, 0, len(raw))
	for _, v := range raw {
		s, _ := v.(string)
		parts = append(parts, s)
	}
	return next, strings.Join(parts, " | ")
}

// pasteArgs parses a finding_list(...) call a reply named into the argument map a
// caller would paste, or reports that it is not pasteable — a template with a hole
// in it, or an argument this tool does not take. The int cases include
// after_task_id and after_id — task 91's keyset cursor — beside task_id and limit,
// so a next-page call the reply emits round-trips through the same parser a caller's
// paste goes through: a cursor field the schema refuses would surface here as
// "finding_list takes no after_task_id argument".
func pasteArgs(t *testing.T, cell, call string) (map[string]any, bool) {
	t.Helper()
	inner := call[strings.Index(call, "(")+1 : len(call)-1]
	args := map[string]any{}
	for _, part := range strings.Split(inner, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			t.Errorf("%s: the reply names %s, which is not a call a caller can paste — %q is not an argument",
				cell, call, part)
			return nil, false
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "task_id", "limit", "after_task_id", "after_id":
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Errorf("%s: the reply names %s, whose %s=%q is not a number — a template with a hole in it is "+
					"refused before the call is made", cell, call, k, v)
				return nil, false
			}
			args[k] = float64(n)
		case "required":
			b, err := strconv.ParseBool(v)
			if err != nil {
				t.Errorf("%s: the reply names %s, whose required=%q is not a boolean", cell, call, v)
				return nil, false
			}
			args[k] = b
		case "status", "detail", "repo_path":
			args[k] = v
		default:
			t.Errorf("%s: the reply names %s, but finding_list takes no %q argument", cell, call, k)
			return nil, false
		}
	}
	return args, true
}

// mustPasteable runs a finding_list call a reply pointed the caller at. Property
// (ii) of the round's rule — "every call named in the emitted text is one this
// tool actually accepts" — is not checkable by reading the string; it is checkable
// by MAKING the call, which is what a caller does with it.
func mustPasteable(t *testing.T, cs *mcp.ClientSession, cell, call string) {
	t.Helper()
	args, ok := pasteArgs(t, cell, call)
	if !ok {
		return
	}
	if env := callEnvelope(t, cs, "finding_list", args); env["ok"] != true {
		t.Errorf("%s: the reply points the caller at %s, and this same tool REFUSES it: %v\n"+
			"a remedy the emitting tool rejects is worse than no remedy — the caller runs it and the refusal's own "+
			"advice points back here", cell, call, env)
	}
}

// nextCursor reads the structured keyset cursor task 91 adds to a finding_list
// reply: next_cursor = {after_task_id, after_id}, present exactly when total >
// count. Absent (or nil) is the last-page signal, so `present` is returned rather
// than fataled on; a malformed cursor (wrong shape, non-numeric fields) is a real
// defect and fatals.
func nextCursor(t *testing.T, env map[string]any) (afterTaskID, afterID float64, present bool) {
	t.Helper()
	raw, ok := env["next_cursor"]
	if !ok || raw == nil {
		return 0, 0, false
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("next_cursor = %v (%T), want an object {after_task_id, after_id}", raw, raw)
	}
	at, ok1 := m["after_task_id"].(float64)
	ai, ok2 := m["after_id"].(float64)
	if !ok1 || !ok2 {
		t.Fatalf("next_cursor = %v, want numeric after_task_id and after_id — the two fields a caller passes back "+
			"as the keyset anchor", m)
	}
	return at, ai, true
}

// pageVia re-issues the pasteable next-page call a reply names in its `next` line —
// the paste a caller performs to advance the keyset. It returns the call text (to
// assert on) and the envelope the paste produced.
func pageVia(t *testing.T, cs *mcp.ClientSession, env map[string]any) (string, map[string]any) {
	t.Helper()
	next, _ := env["next"].(string)
	call := namedCall.FindString(next)
	if call == "" {
		t.Fatalf("the reply's `next` names no finding_list(...) next-page call: %q — when total > count the next "+
			"line has to end with the call that pages on (the caller's filters plus after_task_id/after_id)", next)
	}
	args, ok := pasteArgs(t, "next-page", call)
	if !ok {
		t.Fatalf("the next-page call is not pasteable: %s", call)
	}
	return call, callEnvelope(t, cs, "finding_list", args)
}

// TestFindingListSaysOnlyWhatTheCallersArgumentsMakeTrue is round 6's spine: ONE
// property test over the cross product of every axis finding_list takes, asserting
// per cell that the text it emits is derived from the arguments that cell passed.
// It replaces five rounds of hand-auditing one site at a time, and it covers the
// five sites those rounds kept re-minting between them:
//
//	finding_list.go:239/:246  the `changes` clause, composed with no read of
//	                          filter.Status — F1, round 5's blocking defect
//	finding_list.go:264       `next` tells a detail=full caller to use detail=full
//	finding_list.go:146       the refusal's trailing clause, inert at full, and
//	                          withholding the route that works (lean's ceiling is
//	                          the higher one)
//	finding_list.go:235       band A's remedy list, unconditional on what the
//	                          caller already set
//	:235 and :146 together    `status` offered as a NARROWING when it partitions
//
// Reported per RULE rather than per cell: 192 cells failing the same way is 192
// copies of one defect, and a red that scrolls is a red nobody reads.
func TestFindingListSaysOnlyWhatTheCallersArgumentsMakeTrue(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := repoDir(t, "mago-mcp")
	pastEveryCeilingInEveryStatus(t, cs, repo)

	// Every rule, with WHY it is a rule. Ordered, so the red reads the same way
	// twice.
	order := []string{
		"cap-did-not-fire", "cursor-iff-more", "wrong-acceptance", "inert-axis", "status-is-a-partition",
		"resolve-clause-at-non-open", "no-remedy-at-the-terminal-band", "own-detail-offered",
		"route-that-works", "offer-that-changes-nothing", "illegal-value",
	}
	why := map[string]string{
		"cap-did-not-fire": "the fixture records " + fmt.Sprint(perStatus) + " findings per status precisely so every " +
			"cell caps; with nothing declared there is nothing to assert on and every rule below passes vacuously",
		"cursor-iff-more": "task 91's keyset cursor. next_cursor is present exactly when total > count — the " +
			"unambiguous last-page signal (present = more remains, absent = this is the last page) — and it is the " +
			"machine-readable half of the pasteable next-page call the text carries. A cursor that lied about whether " +
			"more remained would send the caller into an endless zero-row probe or off the end early",
		"wrong-acceptance": "`limit` is legal up to THIS projection's ceiling and refused above it — the accepted " +
			"surface is a fact about the caller's position, and a cell that is refused when it should not be (or " +
			"vice versa) makes the text assertions read the wrong branch",
		"inert-axis": "the reply names a narrowing axis the caller ALREADY SET. Changing it is not a remedy — the " +
			"caller runs it and gets the same rows, or is refused. This is F1's other half: at task scope the " +
			"`filter.TaskID == 0` guard is what suppressed the only true clause, and the clause that stayed was " +
			"composed for a caller that had not set it",
		"status-is-a-partition": "`status` (or `required`) offered under a NARROWING verb. status partitions — a " +
			"disjoint set, never this answer's tail (finding_list.go:227-229 says exactly this and :235/:146 " +
			"contradict it); `required` cannot be turned off through this schema at all",
		"resolve-clause-at-non-open": "THE ROUND-5 DEFECT. The declaration offers resolving or withdrawing findings " +
			"while the caller is reading resolved or withdrawn ones: the named action moves the tail AWAY from the " +
			"set being read. finding_list.go:239 builds that clause with no read of filter.Status",
		"no-remedy-at-the-terminal-band": "at the highest ceiling with status=open the clause is the ONLY true thing " +
			"left to say, so deleting it everywhere is not the fix either — the fix is deriving it from the status " +
			"the caller actually asked for",
		"own-detail-offered": "the reply tells the caller to pass the projection it is already on " +
			"(finding_list.go:264 hands a detail=full caller \"detail=full adds the narrated failure\"). A remedy " +
			"that is the caller's current position is a no-op dressed as an action",
		"route-that-works": "at or above its own ceiling the caller's `limit` is reachable only through the OTHER " +
			"projection, and only while it is within that one's ceiling. The refusal at finding_list.go:146 " +
			"withholds that route entirely — detail=lean accepts limit=120, which is exactly what detail=full " +
			"refused — and naming it where it does NOT fit is the same dead end one projection over",
		"offer-that-changes-nothing": "every rule above judges what a clause SAYS; this one judges what happens when " +
			"the caller does it. An axis offered as a narrowing is re-issued on top of this cell's own call and must " +
			"return strictly FEWER matching rows, and a projection the reply names must be one this tool accepts at " +
			"this cell's `limit`. Neither gap is visible to a text rule: an axis COARSER than one the caller already " +
			"set reads like a remedy and returns the same rows (a finding's task fixes its repo, so `repo_path` " +
			"beside task_id narrows nothing), and a projection named in `next` is not in the `remedy` string " +
			"route-that-works reads at all",
		"illegal-value": "a pointer is a call the caller PASTES; an emitted argument value outside the enum the tool " +
			"itself validates on comes back as a refusal quoting the pointer's own text",
	}
	type hit struct{ cell, got string }
	viol := map[string][]hit{}
	fail := func(rule, cell, got string) { viol[rule] = append(viol[rule], hit{cell, got}) }

	scopes := []struct {
		name string
		args map[string]any
		set  []string
	}{
		{"unscoped", map[string]any{}, nil},
		{"task", map[string]any{"task_id": float64(1)}, []string{"task_id"}},
		{"repo", map[string]any{"repo_path": repo}, []string{"repo_path"}},
		{"task+repo", map[string]any{"task_id": float64(1), "repo_path": repo}, []string{"task_id", "repo_path"}},
	}
	requireds := []struct {
		name string
		args map[string]any
		set  []string
	}{
		{"required-unset", map[string]any{}, nil},
		{"required=true", map[string]any{"required": true}, []string{"required"}},
	}
	projections := []struct {
		name     string
		max      int
		other    string
		otherMax int
	}{
		{"lean", leanCeiling, "full", fullCeiling},
		{"full", fullCeiling, "lean", leanCeiling},
	}

	cells := 0
	for _, scope := range scopes {
		for _, req := range requireds {
			for _, status := range []string{"open", "resolved", "withdrawn"} {
				for _, proj := range projections {
					for _, pos := range []string{"below", "at-its-own-ceiling", "at-the-highest-ceiling", "past-every-ceiling"} {
						limit := 2
						switch pos {
						case "at-its-own-ceiling":
							limit = proj.max
						case "at-the-highest-ceiling":
							limit = anyCeiling
						case "past-every-ceiling":
							limit = anyCeiling + 1
						}
						cells++
						cell := fmt.Sprintf("%s/%s/status=%s/detail=%s/limit=%d(%s)",
							scope.name, req.name, status, proj.name, limit, pos)

						args := map[string]any{"status": status, "detail": proj.name, "limit": float64(limit)}
						for k, v := range scope.args {
							args[k] = v
						}
						for k, v := range req.args {
							args[k] = v
						}
						env := callEnvelope(t, cs, "finding_list", args)

						// The accepted surface is a fact about the caller's position, so it is
						// derived here the same way every sentence below has to be.
						accepted := env["ok"] == true
						if wantAccepted := limit <= proj.max; accepted != wantAccepted {
							fail("wrong-acceptance", cell, fmt.Sprintf("ok=%v, want ok=%v", accepted, wantAccepted))
							continue
						}
						next, declaration := replyText(t, env)
						if accepted && (int(num(t, env, "total")) <= int(num(t, env, "count")) || declaration == "") {
							fail("cap-did-not-fire", cell,
								fmt.Sprintf("count=%v total=%v issues=%q", env["count"], env["total"], declaration))
							continue
						}

						// cursor-iff-more: task 91's keyset. next_cursor is present exactly when
						// a tail exists (total > count), and it is the machine-readable half of
						// the pasteable next-page call the text carries. Asserted on accepted
						// cells — a refusal returned no rows and so has no cursor to hand out.
						if accepted {
							raw, ok := env["next_cursor"]
							hasCursor := ok && raw != nil
							if wantCursor := int(num(t, env, "total")) > int(num(t, env, "count")); hasCursor != wantCursor {
								fail("cursor-iff-more", cell, fmt.Sprintf(
									"next_cursor present=%v, want %v (count=%v total=%v)",
									hasCursor, wantCursor, env["count"], env["total"]))
							}
						}

						// A refusal's remedy lives in `next`; a success's lives in `issues`.
						// Both are "what you did not get and what to do about it", so the
						// rules that judge a remedy read whichever one is carrying it.
						//
						// The pasteable next-page call finding_list emits when a cursor is
						// available echoes the caller's OWN filters (task_id, detail, …) plus
						// after_task_id/after_id — that verbatim echo is what makes it a paste,
						// so it is judged by EXECUTION (mustPasteable) and by cursor-iff-more,
						// not by the prose rules. The prose rules judge the human remedy
						// sentences, where naming an axis the caller already set is the defect; a
						// paste of the caller's own call is not that. So the call is lifted out
						// before those scans — the same split property (ii) already draws between
						// a value the text CLAIMS and a call the caller PASTES. rawText keeps it
						// for mustPasteable.
						rawText := next + " | " + declaration
						strip := func(s string) string { return strings.TrimSpace(namedCall.ReplaceAllString(s, "")) }
						next, declaration = strip(next), strip(declaration)
						remedy := declaration
						if !accepted {
							remedy = next + " | " + declaration
						}
						text := next + " | " + declaration

						// (i) every axis named is one the caller did NOT set.
						for _, axis := range append(append([]string{}, scope.set...), req.set...) {
							if strings.Contains(text, axis) {
								fail("inert-axis", cell, fmt.Sprintf("names %q, which this call set: %s", axis, strconv.Quote(text)))
							}
						}
						if m := narrowsByStatusOrRequired.FindString(remedy); m != "" {
							fail("status-is-a-partition", cell, strconv.Quote(m))
						}

						// (iii) the resolve/withdraw clause appears iff status=open. The
						// forbidden direction holds at EVERY band (the action moves the tail
						// away from a resolved/withdrawn read wherever it is offered); the
						// required direction is asserted where the clause is the only true
						// sentence left — at the highest ceiling, where there is no offset, no
						// cursor and no higher projection. In between it is neither mandated
						// nor forbidden, because raising `limit` is the remedy owed there and
						// a second true one is not a defect.
						offered := offersToResolveOrWithdraw.MatchString(declaration)
						switch {
						case status != "open" && offered:
							fail("resolve-clause-at-non-open", cell, strconv.Quote(declaration))
						case status == "open" && accepted && limit >= anyCeiling && !offered:
							fail("no-remedy-at-the-terminal-band", cell, strconv.Quote(declaration))
						}

						// The caller's own projection is never the remedy. Asserted on accepted
						// replies only: a refusal names the caller's detail as the CONTEXT the
						// ceiling applies in ("a limit between 1 and 50 at detail=full"), which
						// is a fact about where the caller is, not an instruction to go there.
						if accepted && strings.Contains(text, "detail="+proj.name) {
							fail("own-detail-offered", cell, strconv.Quote(text))
						}
						// At or above its own ceiling, the other projection is the only route
						// left — and only while the caller's `limit` fits under ITS ceiling.
						// Below the ceiling raising `limit` reaches the tail where the caller
						// already is, so the projection is irrelevant and naming it is the
						// round-4 defect (pinned by TestFindingListDeclaresItsCapAndItsOrder).
						if limit >= proj.max {
							wantRoute := limit <= proj.otherMax
							if gotRoute := strings.Contains(remedy, "detail="+proj.other); gotRoute != wantRoute {
								fail("route-that-works", cell,
									fmt.Sprintf("names detail=%s = %v, want %v in %s", proj.other, gotRoute, wantRoute, strconv.Quote(remedy)))
							}
						}

						// (iv) an offer has to CHANGE the answer, which only the call it
						// describes can settle. The axis half needs a `total` to compare, so
						// it runs on accepted cells; `status` and `required` are not
						// re-issued (narrowsByStatusOrRequired owns them, and `required`
						// cannot be turned off through this schema at all).
						if accepted {
							for _, axis := range axesOfferedAsNarrowing(remedy) {
								v, reissuable := map[string]any{"task_id": float64(1), "repo_path": repo}[axis]
								if !reissuable {
									continue
								}
								narrowed := reissue(t, cs, args, map[string]any{axis: v})
								if narrowed["ok"] != true {
									fail("offer-that-changes-nothing", cell,
										fmt.Sprintf("narrowing by `%s` is REFUSED by this same tool: %v", axis, narrowed["next"]))
									continue
								}
								if got, was := int(num(t, narrowed, "total")), int(num(t, env, "total")); got >= was {
									fail("offer-that-changes-nothing", cell, fmt.Sprintf(
										"narrowing by `%s` leaves total at %d of %d: %s", axis, got, was, strconv.Quote(remedy)))
								}
							}
						}
						// The projection half runs on refusals too, where a named route is
						// the whole of the remedy. The caller's OWN projection is skipped: a
						// refusal names it as the context its ceiling applies in, and at a
						// `limit` this tool just refused it is not an offer.
						for _, m := range namedDetail.FindAllStringSubmatch(text, -1) {
							if m[1] == proj.name {
								continue
							}
							if there := reissue(t, cs, args, map[string]any{"detail": m[1]}); there["ok"] != true {
								fail("offer-that-changes-nothing", cell, fmt.Sprintf(
									"the reply names detail=%s and this same tool REFUSES it at limit=%d: %v",
									m[1], limit, there["next"]))
							}
						}

						// (ii) every value and every call named is one this tool accepts.
						for _, m := range namedStatus.FindAllStringSubmatch(text, -1) {
							if !store.IsValidFindingStatus(m[1]) {
								fail("illegal-value", cell, fmt.Sprintf("status=%q is not one of %v", m[1], store.ValidFindingStatuses))
							}
						}
						for _, m := range namedDetail.FindAllStringSubmatch(text, -1) {
							if m[1] != "lean" && m[1] != "full" {
								fail("illegal-value", cell, fmt.Sprintf("detail=%q is neither lean nor full", m[1]))
							}
						}
						if strings.Contains(text, "…") {
							fail("illegal-value", cell, "carries an ellipsis, which is not a value a caller can paste")
						}
						for _, call := range namedCall.FindAllString(rawText, -1) {
							mustPasteable(t, cs, cell, call)
						}
					}
				}
			}
		}
	}

	for _, rule := range order {
		hits := viol[rule]
		if len(hits) == 0 {
			continue
		}
		shown := hits
		if len(shown) > 3 {
			shown = shown[:3]
		}
		lines := make([]string, 0, len(shown))
		for _, h := range shown {
			lines = append(lines, "\t"+h.cell+"\n\t\t"+h.got)
		}
		t.Errorf("%s — %d of %d cells, first %d:\n%s\n\t%s",
			rule, len(hits), cells, len(shown), strings.Join(lines, "\n"), why[rule])
	}
}

// TestTaskReadOperativeDropsAResolvedFinding pins internal/tools/task_read.go:486-488
// as BEHAVIOUR. That filter — `if operativeOnly { filter.Status = "open" }` — is the
// one place the findings section means something different from the other five:
// no gate consults a finding, so "operative" here is OUTSTANDING rather than
// still-consulted. Every existing assertion about it reads a DESCRIPTION
// (TestFindingToolsDocumentTheTriageRule checks task_read's prose for
// "outstanding"), and prose is not the filter. Delete the two lines and every one
// of those stays green while the default read starts answering a question nobody
// asked: what was ONCE wrong with this task.
func TestTaskReadOperativeDropsAResolvedFinding(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	openFinding(t, cs, 1, "still outstanding", nil)
	closed := openFinding(t, cs, 1, "closed with evidence", nil)
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": closed, "status": "resolved",
		"resolution": "closed by task 84's own green run"}); env["ok"] != true {
		t.Fatalf("finding_resolve not ok: %v", env)
	}

	// The default detail IS operative, so this is what a caller lands on.
	for _, detail := range []string{"", "operative"} {
		env := readWithSections(t, cs, 1, detail, "findings")
		if got, want := titlesOf(t, env), []string{"still outstanding"}; !sameStrings(got, want) {
			t.Errorf("detail=%q sections=[\"findings\"] = %v, want %v — at the operative level this section is keyed "+
				"on status, so a RESOLVED finding is history rather than an answer to what is outstanding "+
				"(internal/tools/task_read.go:486-488)", detail, got, want)
		}
	}
	// Discrimination: nothing was deleted, and the two heavier levels still carry
	// it — without this the absence above would also hold for a section that
	// dropped the row on write.
	for _, detail := range []string{"manifest", "full"} {
		env := readWithSections(t, cs, 1, detail, "findings")
		want := []string{"closed with evidence", "still outstanding"}
		if got := titlesOf(t, env); !sameStrings(got, want) {
			t.Errorf("detail=%s sections=[\"findings\"] = %v, want %v — the operative level FILTERS, it does not "+
				"delete, and a resolved finding is exactly what detail=full exists to return", detail, got, want)
		}
	}
}

// TestReviseCloseDescribesTheQueryItActuallyNames is the S6 half of the round.
// internal/tools/review_close.go:66-70 hands the next round "any items recorded as
// required for THIS ROUND are at finding_list(task_id=N, required=true)" — and that
// call is not round-scoped. internal/store/findings.go:117-123 (FindingFilter) has
// no Round field, and its where() clause is a bare `f.required = 1`
// (findings.go:170-172), so the call returns every required item still open on the
// task, from every round it ever ran.
//
// A round-2 closer that trusts the sentence reads round 1's leftovers as its own
// check-off list. The round filter itself is NOT the fix — that is a new
// capability — so what is pinned here is that the sentence describes the query
// that exists: the call is executed, and the claim is checked against what came
// back.
func TestReviseCloseDescribesTheQueryItActuallyNames(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "revises twice", "brief": "the ask."})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	closeRevise := func(r int) map[string]any {
		t.Helper()
		for _, c := range store.ValidCheckers {
			callEnvelope(t, cs, "review_report", map[string]any{
				"task_id": 1, "checker": c, "verdict": "pass", "report": fmt.Sprintf("round %d report from %s", r, c)})
		}
		callEnvelope(t, cs, "review_consolidate", map[string]any{
			"task_id": 1, "proposal": "revise", "report": fmt.Sprintf("round %d consolidation", r)})
		env := callEnvelope(t, cs, "review_close", map[string]any{
			"task_id": 1, "decision": "revise", "notes": fmt.Sprintf("round %d revise", r)})
		if env["ok"] != true {
			t.Fatalf("round %d review_close(revise) not ok: %v", r, env)
		}
		return env
	}

	openFinding(t, cs, 1, "round 1 required item", map[string]any{"round": 1, "required": true})
	closeRevise(1)
	openFinding(t, cs, 1, "round 2 required item", map[string]any{"round": 2, "required": true})
	env := closeRevise(2)
	next, _ := env["next"].(string)

	// Scanned over the INSTRUCTION REGION, not the whole `next` (task 148 round 2).
	// This reply embeds the task's active termination_rule — caller-supplied free
	// text — and every scan below asks what the SERVER claimed. Unfenced, a rule
	// containing `finding_list(...)` makes this count 2 and fatal here, and one
	// containing "this round" trips the round-scoping check below: caller data
	// breaking the repo's own guard. instructionRegion cuts at the first fence
	// marker (and returns the whole string when there is no fence, so this holds
	// for replies that embed nothing).
	instr := instructionRegion(next)
	calls := namedCall.FindAllString(instr, -1)
	if len(calls) != 1 {
		t.Fatalf("review_close(revise) next names %d finding_list calls, want exactly 1: %q", len(calls), instr)
	}
	mustPasteable(t, cs, "review_close(revise)", calls[0])

	// What the named call ACTUALLY returns — both rounds' items, because there is
	// no round clause behind it.
	_, rows := listFindings(t, cs, map[string]any{"task_id": 1, "required": true})
	want := []string{"round 1 required item", "round 2 required item"}
	if got := listTitles(t, rows); !sameStrings(got, want) {
		t.Fatalf("%s returned %v, want %v — the fixture needs one open required item from EACH round, or the claim "+
			"below has nothing to be wrong about", calls[0], got, want)
	}
	if m := regexp.MustCompile(`(?i)\b(this|that|the current|the closing)\s+round\b`).FindString(instr); m != "" {
		t.Errorf("review_close(revise) next scopes %s to %q: %q\n"+
			"it does not scope to a round. store.FindingFilter (internal/store/findings.go:117-123) has no Round "+
			"field and where() emits a bare `f.required = 1` (findings.go:170-172), so that call just returned %v — "+
			"round 1's leftover among them. The closer that pastes it checks off a list it did not make",
			calls[0], m, next, listTitles(t, rows))
	}
	if strings.Contains(instr, "round 2") {
		t.Errorf("review_close(revise) next names the round number: %q — same claim, spelled with a digit", instr)
	}
	// Not weakened: the pointer still has to exist and still has to narrow to the
	// required items (TestReviseCloseNamesTheRoundsRequiredItems' two assertions).
	if !strings.Contains(next, "required") {
		t.Errorf("review_close(revise) next = %q, want the required=true filter named", next)
	}
}

// TestTaskStartRefusalsDoNotEchoAWholeArgumentBack is the other half of the class
// TestRefusalsDoNotEchoAWholeArgumentBack opened, on the two sites THIS diff put a
// caller's bytes next to. internal/tools/task_start.go:41 interpolates `+repo` and
// :50 interpolates `+base`, both raw, four lines below the filepath.Clean this diff
// added — measured 71,836 and 71,837 bytes, each larger than the 56,771 B payload a
// real MCP client refused.
//
// Deliberately BOTH sites in one table. Round 2's ruling on this class was that
// patching one site in isolation "converts a claim false by ten into a claim false
// by nine" — the claim being tools.go:52-56's "truncating the echo rather than
// capping the field is what fixes every echo site, including the ones not written
// yet", which these two falsify by existing.
func TestTaskStartRefusalsDoNotEchoAWholeArgumentBack(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	repo := repoDir(t, "mago-mcp")

	for _, c := range []struct {
		field string
		args  map[string]any
	}{
		// Absolute and Clean, so it passes both up-front checks and is rejected by
		// os.Stat — the branch that echoes it (task_start.go:41).
		{"repo_path", map[string]any{"task_id": float64(1), "repo_path": "/" + strings.Repeat("s", 70*1024)}},
		// A valid repo, so the refusal reached is base_ref's (task_start.go:50).
		{"base_ref", map[string]any{"task_id": float64(1), "repo_path": repo, "base_ref": strings.Repeat("!", 70*1024)}},
	} {
		env := callEnvelope(t, cs, "task_start", c.args)
		if env["ok"] != false {
			t.Fatalf("task_start(%s=70KB) was accepted: %v", c.field, env)
		}
		raw, _ := json.Marshal(env)
		if len(raw) > 4096 {
			t.Errorf("task_start's refusal of a 70KB %s is %d bytes — the rejected value is echoed back whole "+
				"(task_start.go interpolates it raw, where every finding_list refusal in this same diff calls "+
				"truncEcho). A refusal exists to name the legal values; the caller already holds its own copy of "+
				"what it sent", c.field, len(raw))
		}
	}
}

// TestFindingResolveRefusesToOverwriteAResolution is criterion 4 — "resolution
// carries evidence, not just a status flip" — meeting the write path this diff
// introduced. internal/store/findings.go:283-285 is an UNCONDITIONAL
// `UPDATE findings SET status = ?, resolution = ?, resolved_by = ?, resolved_at = …
// WHERE id = ?`: no status in the WHERE, and no read of the row first. So a second
// finding_resolve on an already-closed finding silently overwrites the first
// resolution's evidence, and can relabel a `resolved` row as `withdrawn` — the
// record of WHY it closed, and of whether it was ever a real failure, replaced by
// whoever called last.
//
// Reachable on valid input: every argument here is legal, and the two calls are
// what a second agent picking up a carried note does. The guard is what is pinned;
// whether a resolution should be an append trail rather than a mutable column is a
// different question and is NOT designed here.
func TestFindingResolveRefusesToOverwriteAResolution(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "the closing task", "brief": "the ask."})
	id := openFinding(t, cs, 1, "closed once, with evidence", nil)

	const first = "closed by \"Own the goroutines\" — the ORIGINAL evidence"
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved", "resolution": first, "resolved_by_task": 2}); env["ok"] != true {
		t.Fatalf("the first finding_resolve not ok: %v", env)
	}

	for _, second := range []struct{ status, resolution string }{
		{"withdrawn", "on reflection it was never a real failure"},
		{"resolved", "closed again, by something else entirely"},
	} {
		env := resolveFinding(t, cs, map[string]any{
			"finding_id": id, "status": second.status, "resolution": second.resolution})
		if env["ok"] != false {
			t.Errorf("finding_resolve(status=%s) on an already-resolved finding was accepted: %v\n"+
				"internal/store/findings.go:283-285 UPDATEs unconditionally, so this destroyed the first "+
				"resolution's evidence — and at status=withdrawn it also relabels a finding that WAS a real "+
				"failure as one that never was. Criterion 4 is that a close carries the evidence that closed it; "+
				"an evidence field the next caller can overwrite records nothing", second.status, env)
			continue
		}
		raw, _ := json.Marshal(env)
		if !strings.Contains(string(raw), "resolved") {
			t.Errorf("the refusal never names the status the row already carries: %s — the refusal has to be "+
				"DERIVED from the row that was read, or it cannot tell the caller what it collided with", raw)
		}
		if !strings.Contains(string(raw), "Own the goroutines") {
			t.Errorf("the refusal never names the resolution it protected: %s — the evidence already on the row is "+
				"the thing the caller has to see before deciding it was wrong", raw)
		}
		for _, leak := range []string{"check server logs", "constraint failed"} {
			if strings.Contains(string(raw), leak) {
				t.Errorf("the refusal leaks %q: %s — nothing is wrong with the server and a retry sends the same "+
					"call, so both halves of that advice are untrue", leak, raw)
			}
		}
	}

	// And the first resolution survived, field by field. A refusal that leaves a
	// half-applied row is the same data loss one step later.
	_, rows := listFindings(t, cs, map[string]any{"task_id": 1, "status": "resolved", "detail": "full"})
	if len(rows) != 1 {
		t.Fatalf("finding_list(status=resolved) = %v, want the one originally resolved row", listTitles(t, rows))
	}
	if got, _ := rows[0]["resolution"].(string); got != first {
		t.Errorf("the resolution is now %q, want the original %q — the first close's evidence is the record, and "+
			"a later caller overwrote it", got, first)
	}
	if got := num(t, rows[0], "resolved_by"); got != 2 {
		t.Errorf("resolved_by = %v, want task 2 — \"a task id\" is criterion 4's first named form of evidence, and "+
			"the second resolve passed none", got)
	}
	if _, withdrawn := listFindings(t, cs, map[string]any{"task_id": 1, "status": "withdrawn"}); len(withdrawn) != 0 {
		t.Errorf("finding_list(status=withdrawn) = %v, want none — a resolved finding relabelled as withdrawn says "+
			"the failure was never real, which is the opposite of what the first close recorded",
			listTitles(t, withdrawn))
	}
}

// TestFindingListByIDFindsAClosedFindingRegardlessOfStatus is task 158(c):
// finding_resolve's (finding_resolve.go:43) and finding_correct's
// (finding_correct.go:102-103) own not-found remedies both say "verify the
// finding id with finding_list" — but store.FindingFilter (findings.go:
// 176-191) has no id axis at all, and finding_list's `status` defaults to
// "open" (finding_list.go:397-399). finding_correct acts only on CLOSED
// findings, so a caller chasing ITS not-found refusal is, by construction,
// trying to verify an id that is most likely already resolved or withdrawn —
// exactly the set the bare remedy's default excludes. The remedy as written
// returns zero actionable rows for the case it exists to serve.
func TestFindingListByIDFindsAClosedFindingRegardlessOfStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	id := openFinding(t, cs, 1, "closed, and looked up by id alone", nil)
	if env := resolveFinding(t, cs, map[string]any{
		"finding_id": id, "status": "resolved", "resolution": "fixed by task 158"}); env["ok"] != true {
		t.Fatalf("finding_resolve not ok: %v", env)
	}

	// The literal remedy: finding_list with no status argument at all — the
	// default is "open", and the finding above is now resolved.
	env := callEnvelope(t, cs, "finding_list", map[string]any{"finding_id": id})
	if env["ok"] != true {
		t.Fatalf("finding_list(finding_id=%v) not ok: %v — the not-found remedy this fixes must return the row "+
			"it names, regardless of the finding's status", id, env)
	}
	rows := rowsOf(t, env, "findings")
	if len(rows) != 1 {
		t.Fatalf("finding_list(finding_id=%v) returned %d rows, want exactly the one resolved finding it names: %v",
			id, len(rows), rows)
	}
	if got := num(t, rows[0], "id"); got != id {
		t.Errorf("finding_list(finding_id=%v) returned finding %v, want %v", id, got, id)
	}
}

// sameInts compares a task-id sequence against the expected pattern — the
// ORDERED form of the assertions above, where order is the property under test.
func sameInts(got []int, want ...int) bool {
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

// sameStrings compares two string slices element-wise — the sorted-set form of
// every title assertion above, so row order is never accidentally pinned.
func sameStrings(got, want []string) bool {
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
