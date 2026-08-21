package tests

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests drive task 86's mutation-run surface end to end through the MCP
// client: mutation_record (record one observed run) and mutation_regression
// (the diff — which mutants changed verdict between rounds), plus the
// task_read `mutation_runs` section. mutation_record/mutation_regression are
// UNKNOWN tools and `mutation_runs` an UNKNOWN section until green, so every
// test here is a runtime RED (mustTool / the SDK's section-enum refusal) rather
// than the compile boundary the store tests trip.

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// recordMutation calls mutation_record and returns the reply, ok or not — the
// refusal cases assert on it too. mustTool turns "the server advertises no such
// tool" into a descriptive RED instead of a transport error.
func recordMutation(t *testing.T, cs *mcp.ClientSession, args map[string]any) map[string]any {
	t.Helper()
	mustTool(t, cs, "mutation_record")
	return callEnvelope(t, cs, "mutation_record", args)
}

// openMutation records one run with a full criterion-1 payload — task, round,
// mutant label, location, edit, verdict and observed evidence — and fails on a
// refusal. `extra` overrides any field.
func openMutation(t *testing.T, cs *mcp.ClientSession, id float64, mutant string, round int, verdict string, extra map[string]any) map[string]any {
	t.Helper()
	args := map[string]any{
		"task_id":  id,
		"round":    round,
		"mutant":   mutant,
		"location": "internal/store/findings.go:294",
		"edit":     "deleted the required-round guard",
		"verdict":  verdict,
		"evidence": fmt.Sprintf("%s @r%d: %s", mutant, round, verdict),
	}
	for k, v := range extra {
		args[k] = v
	}
	env := recordMutation(t, cs, args)
	if env["ok"] != true {
		t.Fatalf("mutation_record(%s r%d %s) not ok: %v", mutant, round, verdict, env)
	}
	return env
}

// mutationRegression calls mutation_regression and returns the reply, ok or not.
func mutationRegression(t *testing.T, cs *mcp.ClientSession, args map[string]any) map[string]any {
	t.Helper()
	mustTool(t, cs, "mutation_regression")
	return callEnvelope(t, cs, "mutation_regression", args)
}

// regressionMutants asserts an ok reply and returns its per-mutant rows. The
// diff is grouped by mutant, so the reply's row list is keyed "mutants".
func regressionMutants(t *testing.T, env map[string]any) []map[string]any {
	t.Helper()
	if env["ok"] != true {
		t.Fatalf("mutation_regression not ok: %v", env)
	}
	return rowsOf(t, env, "mutants")
}

// mutantByLabel finds one mutant's row in a regression reply. Grouping is by the
// stable LABEL, so that is how a caller picks a mutant out.
func mutantByLabel(t *testing.T, rows []map[string]any, label string) map[string]any {
	t.Helper()
	for _, r := range rows {
		if r["mutant"] == label {
			return r
		}
	}
	t.Fatalf("mutation_regression returned no mutant %q (rows: %v)", label, rows)
	return nil
}

// verdictSeq decodes a mutant row's verdict SEQUENCE across rounds — an ordered
// array of {round, verdict} objects, the per-mutant history the regression
// exists to surface.
func verdictSeq(t *testing.T, row map[string]any) []map[string]any {
	t.Helper()
	raw, ok := row["verdicts"].([]any)
	if !ok {
		t.Fatalf("mutant %v carries no `verdicts` sequence (keys: %v) — the regression returns each mutant's "+
			"verdict SEQUENCE across rounds, not a single verdict", row["mutant"], keysOf(row))
	}
	out := make([]map[string]any, 0, len(raw))
	for i, e := range raw {
		o, ok := e.(map[string]any)
		if !ok {
			t.Fatalf("mutant %v verdicts[%d] = %T, want a {round, verdict} object", row["mutant"], i, e)
		}
		out = append(out, o)
	}
	return out
}

// verdictAtRound reads the verdict a mutant carried in one round.
func verdictAtRound(t *testing.T, row map[string]any, round int) string {
	t.Helper()
	for _, o := range verdictSeq(t, row) {
		if int(num(t, o, "round")) == round {
			s, _ := o["verdict"].(string)
			return s
		}
	}
	t.Fatalf("mutant %v has no run at round %d", row["mutant"], round)
	return ""
}

// ---------------------------------------------------------------------------
// C1 — record one, and the vocabulary
// ---------------------------------------------------------------------------

// TestMutationRecordRoundTrips is criterion 1 through the tool and back out of
// the task_read section: every recorded column is readable verbatim.
func TestMutationRecordRoundTrips(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "mutation runs", "brief": "the ask."})

	env := recordMutation(t, cs, map[string]any{
		"task_id":  1,
		"round":    2,
		"mutant":   "M47b",
		"location": "internal/store/migrations/0020_findings.sql:78",
		"edit":     "removed the class CHECK",
		"verdict":  "caught",
		"evidence": "FAIL: TestFindingClassCheckConstraint",
	})
	if env["ok"] != true {
		t.Fatalf("mutation_record not ok: %v", env)
	}

	read := readWithSections(t, cs, 1, "full", "mutation_runs")
	rows := rowsOf(t, read, "mutation_runs")
	if len(rows) != 1 {
		t.Fatalf("full mutation_runs = %d rows, want the 1 recorded", len(rows))
	}
	r := rows[0]
	for k, want := range map[string]any{
		"mutant":   "M47b",
		"location": "internal/store/migrations/0020_findings.sql:78",
		"edit":     "removed the class CHECK",
		"verdict":  "caught",
		"evidence": "FAIL: TestFindingClassCheckConstraint",
	} {
		if r[k] != want {
			t.Errorf("mutation_runs[0].%s = %v, want %v — criterion 1 records the mutant, the location, the edit, "+
				"the verdict and the observed evidence, and they have to read back", k, r[k], want)
		}
	}
	if int(num(t, r, "round")) != 2 {
		t.Errorf("mutation_runs[0].round = %v, want 2 — the round is the regression axis (criterion 1)", r["round"])
	}
}

// TestMutationRecordRefusesUnknownVerdict is the verify-style vocabulary
// refusal: an unknown verdict is refused and the refusal NAMES the five legal
// values, the way verify's unknown-tier refusal names the tiers.
func TestMutationRecordRefusesUnknownVerdict(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	env := recordMutation(t, cs, map[string]any{
		"task_id": 1, "round": 1, "mutant": "M1", "location": "l", "edit": "e",
		"verdict": "killed", "evidence": "ev"})
	if env["ok"] != false {
		t.Errorf("mutation_record(verdict=killed) was accepted: %v — an unknown verdict is refused the way "+
			"verify refuses an unknown tier", env)
	}
	raw, _ := json.Marshal(env)
	for _, v := range []string{"caught", "survived", "equivalent", "timed-out", "not-run"} {
		if !strings.Contains(string(raw), v) {
			t.Errorf("the unknown-verdict refusal never names the legal value %q: %s\n"+
				"the refusal exists to name the vocabulary — all five verdicts (verify's unknown-tier precedent)", v, raw)
		}
	}
}

// TestMutationRecordRefusesEmptyEvidence: evidence is the observed proof — the
// failing test name, or the passing output that proves a survivor — and a blank
// one is refused, like verify's required evidence and finding_record's
// whitespace-only fields.
func TestMutationRecordRefusesEmptyEvidence(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	env := recordMutation(t, cs, map[string]any{
		"task_id": 1, "round": 1, "mutant": "M1", "location": "l", "edit": "e",
		"verdict": "survived", "evidence": "   "})
	if env["ok"] != false {
		t.Errorf("mutation_record with a whitespace-only evidence was accepted: %v — evidence is the observed "+
			"proof (the failing test name, or the passing output that proves it survived) and is required", env)
	}
}

// TestMutationRecordRefusesEmptyMutant: the mutant LABEL is the comparison key
// the regression groups on, so a blank one is refused — without it the diff has
// nothing to match runs across rounds by.
func TestMutationRecordRefusesEmptyMutant(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	env := recordMutation(t, cs, map[string]any{
		"task_id": 1, "round": 1, "mutant": "   ", "location": "l", "edit": "e",
		"verdict": "caught", "evidence": "ev"})
	if env["ok"] != false {
		t.Errorf("mutation_record with a whitespace-only mutant was accepted: %v — the mutant label is the "+
			"stable key the regression matches on across rounds; a blank one makes the diff impossible", env)
	}
}

// TestMutationRecordRefusesRoundBelowOne: round is the regression axis and the
// table CHECKs round > 0, so the tool refuses round < 1 with a message naming
// round (finding_record's negative-round precedent).
func TestMutationRecordRefusesRoundBelowOne(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	for _, round := range []int{0, -1} {
		env := recordMutation(t, cs, map[string]any{
			"task_id": 1, "round": round, "mutant": "M1", "location": "l", "edit": "e",
			"verdict": "caught", "evidence": "ev"})
		if env["ok"] != false {
			t.Errorf("mutation_record(round=%d) was accepted: %v — round is the regression axis and CHECK "+
				"(round > 0) is the backstop; a run belongs to a real round", round, env)
		}
		if raw, _ := json.Marshal(env); !strings.Contains(strings.ToLower(string(raw)), "round") {
			t.Errorf("the round=%d refusal never names `round`: %s — a caller cannot fix what the refusal does "+
				"not name", round, raw)
		}
	}
}

// ---------------------------------------------------------------------------
// C2 — the regression diff (the headline)
// ---------------------------------------------------------------------------

// TestMutationRegressionFlagsCaughtThenSurvived is the go-torrent M5 case as
// rows: caught in round 1, survived in round 3 — a guard that silently stopped
// guarding. The regression must FLAG it changed and name the caught→survived
// direction, the dangerous signal the design singles out. A design that stores
// rows but leaves the diff to the reader has not delivered criterion 2.
func TestMutationRegressionFlagsCaughtThenSurvived(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "regression", "brief": "the ask."})

	openMutation(t, cs, 1, "M5", 1, "caught", nil)
	openMutation(t, cs, 1, "M5", 3, "survived", nil)

	rows := regressionMutants(t, mutationRegression(t, cs, map[string]any{"task_id": 1}))
	m5 := mutantByLabel(t, rows, "M5")

	if m5["changed"] != true {
		t.Errorf("M5 (caught@r1, survived@r3) has changed = %v, want true — a verdict that flipped is exactly "+
			"what a review round must see, and computing that diff IS criterion 2", m5["changed"])
	}
	dir, _ := m5["direction"].(string)
	ci, si := strings.Index(dir, "caught"), strings.Index(dir, "survived")
	if ci < 0 || si < 0 || ci >= si {
		t.Errorf("M5's direction = %q, want the caught→survived transition (caught named before survived) — the "+
			"dangerous \"guard stopped guarding\" signal, which the design keeps distinct from the improving "+
			"transitions", dir)
	}
}

// TestMutationRegressionIgnoresStableVerdict: a mutant caught in both rounds did
// not change, so it must NOT be flagged — a diff that flags a stable verdict is
// noise that buries the one signal that matters.
func TestMutationRegressionIgnoresStableVerdict(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "regression", "brief": "the ask."})

	openMutation(t, cs, 1, "M5", 1, "caught", nil)
	openMutation(t, cs, 1, "M5", 3, "caught", nil)

	rows := regressionMutants(t, mutationRegression(t, cs, map[string]any{"task_id": 1}))
	m5 := mutantByLabel(t, rows, "M5")
	if m5["changed"] != false {
		t.Errorf("M5 (caught in both rounds) has changed = %v, want false — a verdict that held is not a "+
			"regression", m5["changed"])
	}
}

// TestMutationRegressionMatchesOnStableLabel pins that the diff groups by the
// mutant LABEL: the same label across rounds is ONE mutant with a multi-round
// sequence, and a different label is its own row. This is why mutation_record
// mandates reusing the same label for the same edit across rounds.
func TestMutationRegressionMatchesOnStableLabel(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "regression", "brief": "the ask."})

	openMutation(t, cs, 1, "M5", 1, "caught", nil)
	openMutation(t, cs, 1, "M5", 3, "survived", nil)
	openMutation(t, cs, 1, "M6", 1, "caught", nil)

	rows := regressionMutants(t, mutationRegression(t, cs, map[string]any{"task_id": 1}))
	if len(rows) != 2 {
		t.Fatalf("regression returned %d mutant rows, want 2 (M5, M6) — runs are grouped by the mutant label, "+
			"not one row per run", len(rows))
	}
	m5 := mutantByLabel(t, rows, "M5")
	if got := len(verdictSeq(t, m5)); got != 2 {
		t.Errorf("M5 spans %d rounds, want 2 — the same label in two rounds is one mutant with a two-round "+
			"sequence", got)
	}
	if m5["changed"] != true {
		t.Errorf("M5 (caught@r1, survived@r3) changed = %v, want true", m5["changed"])
	}
	m6 := mutantByLabel(t, rows, "M6")
	if got := len(verdictSeq(t, m6)); got != 1 {
		t.Errorf("M6 spans %d rounds, want 1 — a distinct label is its own row", got)
	}
	if m6["changed"] != false {
		t.Errorf("M6 (a single round) changed = %v, want false", m6["changed"])
	}
}

// TestMutationRegressionSurvivedToEquivalent: a survivor retired by PROOF
// (survived→equivalent) is an improving transition, surfaced DISTINCTLY from the
// dangerous caught→survived. Round 6 produced both; a home that cannot express
// the difference loses the round's best work.
func TestMutationRegressionSurvivedToEquivalent(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "regression", "brief": "the ask."})

	openMutation(t, cs, 1, "M9", 1, "survived", nil)
	openMutation(t, cs, 1, "M9", 2, "equivalent", nil)

	rows := regressionMutants(t, mutationRegression(t, cs, map[string]any{"task_id": 1}))
	m9 := mutantByLabel(t, rows, "M9")
	if m9["changed"] != true {
		t.Errorf("M9 (survived@r1, equivalent@r2) changed = %v, want true", m9["changed"])
	}
	dir, _ := m9["direction"].(string)
	si, ei := strings.Index(dir, "survived"), strings.Index(dir, "equivalent")
	if si < 0 || ei < 0 || si >= ei {
		t.Errorf("M9's direction = %q, want the survived→equivalent transition (survived before equivalent) — a "+
			"survivor retired by proof, kept distinct from the dangerous caught→survived signal", dir)
	}
}

// TestMutationRegressionTakesNewestPerRoundMutant: there is no
// UNIQUE(task_id, round, mutant), so a re-run in the SAME round supersedes by
// newest id — mirroring verify's re-run-supersedes. Reading the older row would
// resurrect a verdict the re-run corrected.
func TestMutationRegressionTakesNewestPerRoundMutant(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "regression", "brief": "the ask."})

	openMutation(t, cs, 1, "M5", 1, "caught", nil)
	openMutation(t, cs, 1, "M5", 2, "survived", nil) // a first, mistaken read
	openMutation(t, cs, 1, "M5", 2, "caught", nil)   // the re-run, newer id, supersedes

	rows := regressionMutants(t, mutationRegression(t, cs, map[string]any{"task_id": 1}))
	m5 := mutantByLabel(t, rows, "M5")
	if got := verdictAtRound(t, m5, 2); got != "caught" {
		t.Errorf("M5's round-2 verdict = %q, want caught — a re-run supersedes by newest id (no "+
			"UNIQUE(task_id, round, mutant)); taking the older survived resurrects a corrected verdict", got)
	}
	if m5["changed"] != false {
		t.Errorf("M5 (caught@r1, caught@r2 after the re-run) changed = %v, want false — flagging it would mean "+
			"the diff read the superseded survived", m5["changed"])
	}
}

// ---------------------------------------------------------------------------
// C3 — a survivor gates nothing, and records against any task state
// ---------------------------------------------------------------------------

// TestMutationSurvivorDoesNotGateShipOrCompletion is criterion 3's negative: a
// recorded survivor — even the strongest case — blocks neither review_close(ship)
// nor task_update(completed), and is not even a caveat on the ship. The record
// holds the evidence; a human or consolidator judges it.
func TestMutationSurvivorDoesNotGateShipOrCompletion(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "ships with a survivor", "brief": "the ask."})
	toGreen(t, cs, 1)

	openMutation(t, cs, 1, "M5", 1, "survived", nil)

	driftPass(t, cs, 1)
	for _, c := range store.ValidCheckers {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings from " + c})
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "the survivor is carried evidence, not a blocker"})
	verifyPass(t, cs, 1)

	ship := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "shipping with a recorded survivor"})
	if ship["ok"] != true {
		t.Fatalf("review_close(ship) was refused with a recorded survivor: %v\n"+
			"criterion 3 forbids gating on a mutation run — no trigger may consult mutation_runs and no gate "+
			"may block on a survivor", ship)
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("task_update status=completed was refused with a recorded survivor: %v — a survivor is "+
			"evidence about test strength, never an obligation", done)
	}
	for _, env := range []map[string]any{ship, done} {
		raw, _ := json.Marshal(env["issues"])
		low := strings.ToLower(string(raw))
		if strings.Contains(low, "mutation") || strings.Contains(low, "surviv") {
			t.Errorf("the reply's issues mention the mutation survivor: %s — a survivor is not a caveat on the "+
				"ship either; nothing may make mutation_record a step in the close protocol", raw)
		}
	}
}

// TestMutationRecordWorksOnClosedTask: RecordMutationRun mirrors
// RecordFinding/CloseDispatch and takes a task in any status — a sweep is often
// reconstructed after the fact, against a task that already shipped — and the
// after-the-fact run is readable.
func TestMutationRecordWorksOnClosedTask(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "already shipped", "brief": "the ask."})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1)
	if done := callEnvelope(t, cs, "task_update", map[string]any{
		"task_id": 1, "status": "completed"}); done["ok"] != true {
		t.Fatalf("task_update status=completed not ok: %v", done)
	}

	env := recordMutation(t, cs, map[string]any{
		"task_id": 1, "round": 1, "mutant": "M5", "location": "internal/store/mutation.go:1",
		"edit": "swapped the verdict CHECK", "verdict": "survived",
		"evidence": "go test ./... still green after the edit"})
	if env["ok"] != true {
		t.Fatalf("mutation_record on a COMPLETED task was refused: %v\n"+
			"the store must follow RecordFinding/CloseDispatch, not the review writers' reviewOpenTask — a "+
			"reconstructed sweep is filed against a task that already shipped", env)
	}

	read := readWithSections(t, cs, 1, "full", "mutation_runs")
	if got := len(rowsOf(t, read, "mutation_runs")); got != 1 {
		t.Errorf("full mutation_runs on the completed task = %d, want the 1 recorded after it closed — "+
			"recording on a closed task has to be READABLE too", got)
	}
}

// ---------------------------------------------------------------------------
// C4 — the bounded task_read section, and the M2 default-payload decision
// ---------------------------------------------------------------------------

// TestTaskReadMutationRunsAskedForByName is the M2 decision: mutation runs are
// numerous (a real sweep is ~54 rows), an order of magnitude more than findings,
// so the section is EXCLUDED from every default read (askedForByName) and comes
// back only when `sections` names it — the same call that would otherwise reload
// task 83's whole deliverable.
func TestTaskReadMutationRunsAskedForByName(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	openMutation(t, cs, 1, "M1", 1, "survived", nil)
	openMutation(t, cs, 1, "M2", 1, "caught", nil)

	// Absent from every default read.
	for _, detail := range []string{"manifest", "operative", "full"} {
		env := readAt(t, cs, 1, detail)
		if v, present := env["mutation_runs"]; present {
			t.Errorf("detail=%s: a DEFAULT task_read returned mutation_runs = %v. The section must be asked for "+
				"by name (askedForByName, internal/tools/task_read.go) — a per-round sweep is far more numerous "+
				"than findings, so it is out of the default AND the manifest payloads", detail, v)
		}
		// The eight default sections are still there, so the absence above is a
		// decision and not a broken selector.
		for _, sect := range []string{
			"stage_log", "drift_checks", "verify_runs", "review_scopes",
			"review_reports", "review_decisions", "review_consolidations",
		} {
			if _, present := env[sect]; !present {
				t.Errorf("detail=%s: the default read lost %q (keys: %v) — adding mutation_runs to "+
					"askedForByName must not take anything else out of the default", detail, sect, keysOf(env))
			}
		}
	}

	// Asked for by name it comes back, at every level.
	for _, detail := range []string{"manifest", "operative", "full"} {
		env := readWithSections(t, cs, 1, detail, "mutation_runs")
		if rows := section(t, env, "mutation_runs"); len(rows) == 0 {
			t.Errorf("detail=%s sections=[\"mutation_runs\"] returned none, want the recorded runs — a section a "+
				"caller must name is still a section it can GET", detail)
		}
	}

	// And the name is DECLARED, not merely handled — black-box, the only surface an
	// agent sees.
	read, ok := advertised(t, cs)["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}
	if s := string(mustJSON(t, toolSchema(t, read))); !strings.Contains(s, `"mutation_runs"`) {
		t.Errorf("task_read's sections schema declares no \"mutation_runs\" item: %s", s)
	}
	if !strings.Contains(read.Description, "mutation_runs") {
		t.Errorf("task_read's description never names the mutation_runs section: %q\n"+
			"the description is the only place a caller learns a section it must ask for by name exists at all",
			read.Description)
	}
}

// TestTaskReadMutationRunsOperativeIsCurrentRound: at detail=operative the
// section returns the CURRENT round's sweep (the latest round recorded), at
// detail=full every round. A reader on the default level wants the round in
// play, not the whole history.
func TestTaskReadMutationRunsOperativeIsCurrentRound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	openMutation(t, cs, 1, "M1", 1, "caught", nil)
	openMutation(t, cs, 1, "M2", 1, "survived", nil)
	openMutation(t, cs, 1, "M1", 2, "survived", nil) // round 2 is the current round

	op := readWithSections(t, cs, 1, "operative", "mutation_runs")
	opRows := rowsOf(t, op, "mutation_runs")
	if len(opRows) != 1 {
		t.Fatalf("operative mutation_runs = %d rows, want 1 — operative is the CURRENT round's sweep, not every "+
			"round", len(opRows))
	}
	if int(num(t, opRows[0], "round")) != 2 {
		t.Errorf("operative mutation_runs[0].round = %v, want the current round 2 — a later round supersedes an "+
			"earlier one at the operative level", opRows[0]["round"])
	}

	full := readWithSections(t, cs, 1, "full", "mutation_runs")
	if got := len(rowsOf(t, full, "mutation_runs")); got != 3 {
		t.Errorf("full mutation_runs = %d rows, want all 3 across both rounds — detail=full returns every "+
			"recorded run", got)
	}
}

// TestTaskReadMutationRunsCapped: the section is bounded by a fixed
// maxReadMutationRuns, BELOW a real 54-row sweep so the cap declares itself on
// live data (the design's own sizing), and the declaration points at
// mutation_regression — the heavy per-round analysis is that tool's job, the way
// the findings cap points at finding_list.
func TestTaskReadMutationRunsCapped(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	// A real sweep, one round: 54 runs is the canonical size the design keeps
	// citing, and the cap has to be below it.
	const sweep = 54
	for i := 0; i < sweep; i++ {
		openMutation(t, cs, 1, fmt.Sprintf("M%02d", i), 1, "caught", nil)
	}

	env := readWithSections(t, cs, 1, "full", "mutation_runs")
	rows := rowsOf(t, env, "mutation_runs")
	if len(rows) >= sweep {
		t.Errorf("full mutation_runs returned %d of %d rows — a fixed cap (maxReadMutationRuns) must fire below "+
			"a real %d-row sweep, the way maxReadFindings caps the findings section", len(rows), sweep, sweep)
	}
	raw, _ := json.Marshal(env["issues"])
	if !strings.Contains(strings.ToLower(string(raw)), "mutation_regression") {
		t.Errorf("the capped read's issues do not point at mutation_regression: %s — the cap declaration has to "+
			"name the tool that answers the heavy question, the way the findings cap names finding_list", raw)
	}
}

// ---------------------------------------------------------------------------
// M4 — the bound is MEASURED, not merely shaped (task 84's red lesson)
// ---------------------------------------------------------------------------

// TestMutationRegressionLimitDefaultAndMax: a bare call applies a positive
// default (never an unbounded read), and a limit past the ceiling is REFUSED
// with a message naming the bound — not a shape bound that caps nothing.
func TestMutationRegressionLimitDefaultAndMax(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	openMutation(t, cs, 1, "M1", 1, "caught", nil)
	openMutation(t, cs, 1, "M2", 1, "caught", nil)

	// A bare call carries a positive default limit and, with only two mutants,
	// drops nothing.
	bare := mutationRegression(t, cs, map[string]any{"task_id": 1})
	if bare["ok"] != true {
		t.Fatalf("bare mutation_regression not ok: %v", bare)
	}
	if l := num(t, bare, "limit"); l <= 0 {
		t.Errorf("bare mutation_regression carries limit = %v, want a positive default — a 0/absent default "+
			"ships the query with NO LIMIT clause, the unbounded read task 84's red stage caught", l)
	}
	if c, total := num(t, bare, "count"), num(t, bare, "total"); c != 2 || total != 2 {
		t.Errorf("bare mutation_regression count/total = %v/%v, want 2/2 (nothing dropped under the default)", c, total)
	}

	// A limit far past any real ceiling is refused, and the refusal names the
	// bound. A ceiling that accepts a million is a shape bound that caps nothing —
	// exactly what task 84's red stage found for finding_list.
	over := mutationRegression(t, cs, map[string]any{"task_id": 1, "limit": 1000000})
	if over["ok"] != false {
		t.Errorf("mutation_regression(limit=1000000) was accepted: %v — the ceiling must be a real cap below a "+
			"payload a client refuses, not a number no input exceeds", over)
	}
	low := strings.ToLower(string(mustJSON(t, over)))
	if !strings.ContainsAny(low, "0123456789") || !mutationTextHasAny(low, "range", "max", "between") {
		t.Errorf("the out-of-range refusal does not name the bound: %s — the refusal has to state the ceiling a "+
			"caller may pass, the way finding_list's does", low)
	}
}

// TestMutationRegressionCountVsTotal MUST assert the declaration fires at a REAL
// row count, not merely that a limit field exists — task 84's red lesson, where
// three claimed bounds all capped nothing. With two mutants and limit=1, count
// and total differ and `issues` has to declare it.
func TestMutationRegressionCountVsTotal(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
	openMutation(t, cs, 1, "M1", 1, "caught", nil)
	openMutation(t, cs, 1, "M2", 1, "caught", nil)

	env := mutationRegression(t, cs, map[string]any{"task_id": 1, "limit": 1})
	if env["ok"] != true {
		t.Fatalf("mutation_regression(limit=1) not ok: %v", env)
	}
	if c, total := num(t, env, "count"), num(t, env, "total"); c != 1 || total != 2 {
		t.Fatalf("mutation_regression(limit=1) count/total = %v/%v, want 1/2 — `count` is rows returned and "+
			"`total` is rows matching, two DISTINCT keys, so a caller can always tell what it did not get", c, total)
	}
	iss, ok := env["issues"].([]any)
	if !ok || len(iss) == 0 {
		t.Errorf("count(1) < total(2) but issues = %v — the cap must DECLARE itself (naming the remedy and the "+
			"dropped rows); a silent row cap is the very defect task 84's red stage exposed, where a bound that "+
			"capped nothing passed for a bound", env["issues"])
	}
}

// TestMutationRegressionDeterministicOrder: the reply order is stated and
// deterministic — grouped by mutant, each mutant's runs by round — and
// INDEPENDENT of insertion order. The fixture uses two mutants inserted
// INTERLEAVED with the alphabetically-later one first, because task 84 learned a
// single-mutant fixture leaves the first sort key constant and undiscriminable.
func TestMutationRegressionDeterministicOrder(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})

	// M2 recorded before M1, rounds interleaved: an order that fell back to
	// insertion id would put M2 first.
	openMutation(t, cs, 1, "M2", 1, "survived", nil)
	openMutation(t, cs, 1, "M1", 1, "caught", nil)
	openMutation(t, cs, 1, "M2", 2, "survived", nil)
	openMutation(t, cs, 1, "M1", 2, "caught", nil)

	rows := regressionMutants(t, mutationRegression(t, cs, map[string]any{"task_id": 1}))
	if len(rows) != 2 {
		t.Fatalf("regression returned %d mutant rows, want 2", len(rows))
	}
	if rows[0]["mutant"] != "M1" || rows[1]["mutant"] != "M2" {
		t.Errorf("mutant rows came back as [%v, %v], want [M1, M2] — the order is by mutant (the shared "+
			"mutationRunsOrder), deterministic and INDEPENDENT of insertion order (M2 was recorded first). An "+
			"order keyed on insertion id is not stable", rows[0]["mutant"], rows[1]["mutant"])
	}
	// Within a mutant, runs ascend by round.
	seq := verdictSeq(t, mutantByLabel(t, rows, "M1"))
	if len(seq) != 2 {
		t.Fatalf("M1 has %d rounds, want 2", len(seq))
	}
	if int(num(t, seq[0], "round")) != 1 || int(num(t, seq[1], "round")) != 2 {
		t.Errorf("M1's rounds came back as [%v, %v], want [1, 2] ascending — each mutant's runs order by round",
			seq[0]["round"], seq[1]["round"])
	}
	// Deterministic: a second identical call returns the same order.
	rows2 := regressionMutants(t, mutationRegression(t, cs, map[string]any{"task_id": 1}))
	if len(rows2) != 2 || rows2[0]["mutant"] != rows[0]["mutant"] || rows2[1]["mutant"] != rows[1]["mutant"] {
		t.Errorf("a second identical mutation_regression returned a different order (%v then %v vs %v then %v) — "+
			"the order must be deterministic across calls, so `limit` means the same thing",
			rows[0]["mutant"], rows[1]["mutant"], rows2[0]["mutant"], rows2[1]["mutant"])
	}
}

// mutationTextHasAny reports whether s contains any of subs.
func mutationTextHasAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
