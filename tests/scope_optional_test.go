package tests

import (
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 146 end-to-end through the MCP tools: on round >= 2 review_scope splits
// the roster into required and optional tiers — a seat that PASSED the previous
// round goes optional when the declared round delta stays within the file set
// that seat already cleared; a failed seat stays required; the consolidate and
// close gates demand only the required set; and the reply tags every entry with
// its reason. The grounding record is task 139: security passed rounds 2-5 and
// re-confirmed untouched lock-order analysis at full price each time, while the
// round-4 consolidator's reduced-roster recommendation had no way into the
// store.
//
// Deliberately references no new store symbol, so this package still COMPILES
// while internal/store's own test build is red on the missing production
// symbols (the risk_class_test.go precedent) — these tests fail on BEHAVIOR:
// today's replies carry no optional_roster key, the consolidate gate demands
// every roster seat, and the force_full_roster input does not exist.
//
// Two tests are designed to PASS today AND after green — the criterion-3 and
// criterion-4 "don't regress" guards, the TestDeriveScopeRound1Unchanged shape.

// seatList flattens an envelope's []any seat list into []string (empty when the
// key is absent), so assertions survive JSON's type erasure.
func seatList(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, fmt.Sprintf("%v", it))
	}
	return out
}

// hasSeat reports whether a flattened seat list contains the seat.
func hasSeat(seats []string, seat string) bool {
	for _, s := range seats {
		if s == seat {
			return true
		}
	}
	return false
}

// scopedReviseRound1 declares a round-1 scope for the given numstat, records a
// report from all four seats (extra-roster reports are allowed and land before
// the consolidation), fails the one named seat ("" fails none), and closes the
// round REVISE — the state every round-2 scenario here starts from.
func scopedReviseRound1(t *testing.T, cs *mcp.ClientSession, id float64, numstat, failChecker string) {
	t.Helper()
	scope := callEnvelope(t, cs, "review_scope", map[string]any{"task_id": id, "numstat": numstat})
	if scope["ok"] != true {
		t.Fatalf("round-1 scope: %v", scope)
	}
	for _, c := range []string{"security", "validity", "coverage", "refuter"} {
		verdict, report := "pass", "no findings"
		if c == failChecker {
			verdict, report = "fail", "criterion 3 uncovered"
		}
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": c, "verdict": verdict, "report": report})
		if env["ok"] != true {
			t.Fatalf("round-1 %s report: %v", c, env)
		}
	}
	if env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "revise", "report": "one item to fix"}); env["ok"] != true {
		t.Fatalf("round-1 consolidation: %v", env)
	}
	if env := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": id, "decision": "revise", "notes": "fix it"}); env["ok"] != true {
		t.Fatalf("round-1 revise close: %v", env)
	}
}

// TestReviewScopeTagsOptionalSeats — acceptance criteria 1 and 2 through the
// tool surface, in one flow. Round 1 (small scope) fails coverage; round 2's
// delta stays inside the cleared file. The reply must tag the three passed
// seats optional with the reason, keep the carried coverage required, let the
// consolidator proceed on the required set alone, still accept the optional
// seat's late report, and have that late report void the stale consolidation
// exactly as today.
func TestReviewScopeTagsOptionalSeats(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	scopedReviseRound1(t, cs, 1, "3\t1\tinternal/store/store.go", "coverage")

	// Round 2: same cumulative, a delta inside the file round 1's panel cleared.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":           1,
		"numstat":           "3\t1\tinternal/store/store.go",
		"delta_numstat":     "1\t1\tinternal/store/store.go",
		"delta_name_status": "M\tinternal/store/store.go"})
	if scope["ok"] != true {
		t.Fatalf("round-2 scope: %v", scope)
	}
	optional := seatList(scope["optional_roster"])
	if !hasSeat(optional, "security") || !hasSeat(optional, "validity") || !hasSeat(optional, "refuter") {
		t.Fatalf("optional_roster = %v, want security, validity and refuter — each passed round 1 and the "+
			"delta stays within the file set it cleared (criterion 1)", scope["optional_roster"])
	}
	if hasSeat(optional, "coverage") {
		t.Fatalf("optional_roster = %v contains coverage — a seat that FAILED the previous round is "+
			"required regardless (criterion 1)", scope["optional_roster"])
	}
	required := seatList(scope["roster"])
	if !hasSeat(required, "coverage") {
		t.Fatalf("roster = %v, want coverage in it — the carried fail is required", scope["roster"])
	}
	if hasSeat(required, "security") {
		t.Errorf("roster = %v still lists security — an optional seat is tagged, not demanded", scope["roster"])
	}
	why, _ := scope["roster_why"].(map[string]any)
	if s, _ := why["security"].(string); !strings.Contains(s, "passed round 1") ||
		!strings.Contains(s, "delta within cleared surface") {
		t.Errorf("roster_why[security] = %q, want it to say %q and %q", s,
			"passed round 1", "delta within cleared surface")
	}
	if s, _ := why["coverage"].(string); !strings.Contains(s, "coverage: failed round 1") {
		t.Errorf("roster_why[coverage] = %q, want the carried reason %q", s, "coverage: failed round 1")
	}

	// The recorded tags read back: the newest review_scopes row carries them.
	read := readWithSections(t, cs, 1, "full", "review_scopes")
	rows := rowsOf(t, read, "review_scopes")
	if len(rows) == 0 {
		t.Fatalf("task_read returned no review_scopes rows: %v", read)
	}
	if _, present := rows[len(rows)-1]["optional_roster"]; !present {
		t.Errorf("the newest review_scopes row carries no optional_roster key (keys: %v) — the tags are "+
			"recorded per round, not recomputed, so the read must return them", keysOf(rows[len(rows)-1]))
	}

	// Criterion 2, first half: the required seat's report alone unlocks the
	// consolidator.
	if env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "pass", "report": "criterion 3 now covered"}); env["ok"] != true {
		t.Fatalf("round-2 coverage report: %v", env)
	}
	if env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "required seat clean"}); env["ok"] != true {
		t.Fatalf("consolidation with only the required seat reported: %v — the gate must count required "+
			"seats only (criterion 2)", env)
	}

	// Criterion 2, second half: the optional seat still runs — allowed,
	// recorded — and its late report voids the stale consolidation as today.
	if env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "lock order re-confirmed"}); env["ok"] != true {
		t.Fatalf("an optional seat's report must still record: %v", env)
	}
	closed := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if closed["ok"] != false || closed["reason"] != "no-consolidation" {
		t.Fatalf("close after an optional seat's late report = %v, want the no-consolidation refusal — "+
			"the late report voids the stale consolidation (criterion 2)", closed)
	}
}

// TestReviewScopeNoDeltaKeepsEverythingRequired — acceptance criterion 3, the
// guard designed to pass today AND after green: without a delta nothing can be
// proven about cleared surfaces, so the roster is today's cumulative derivation
// with every seat required and no optional tags.
func TestReviewScopeNoDeltaKeepsEverythingRequired(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	scopedReviseRound1(t, cs, 1, "3\t1\tinternal/store/store.go", "coverage")

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"})
	if scope["ok"] != true {
		t.Fatalf("round-2 scope: %v", scope)
	}
	required := seatList(scope["roster"])
	for _, c := range []string{"security", "validity", "coverage", "refuter"} {
		if !hasSeat(required, c) {
			t.Errorf("roster = %v is missing %s — with no delta declared everything stays required "+
				"(criterion 3: current behavior preserved)", scope["roster"], c)
		}
	}
	if optional := seatList(scope["optional_roster"]); len(optional) != 0 {
		t.Errorf("optional_roster = %v, want none — the optional tier is opt-in via the delta", optional)
	}
}

// TestReviewScopeRound1ClassesUnchanged — acceptance criterion 4, the second
// pass-today guard: the docs-only and additions-only (leaf) classes keep their
// exact rosters, and a round-1 declaration never grows optional tags.
func TestReviewScopeRound1ClassesUnchanged(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	callEnvelope(t, cs, "task_create", map[string]any{"subject": "docs"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	docs := callEnvelope(t, cs, "review_scope", map[string]any{"task_id": 1, "numstat": "2\t1\tREADME.md"})
	if docs["ok"] != true || docs["class"] != "docs-only" {
		t.Fatalf("docs-only scope = %v, want class docs-only", docs)
	}
	if roster := seatList(docs["roster"]); len(roster) != 1 || roster[0] != "coverage" {
		t.Errorf("docs-only roster = %v, want [coverage] unchanged (criterion 4)", docs["roster"])
	}
	if optional := seatList(docs["optional_roster"]); len(optional) != 0 {
		t.Errorf("docs-only round 1 grew optional tags %v — round 1 has no previous round to have passed", optional)
	}

	callEnvelope(t, cs, "task_create", map[string]any{"subject": "leaf"})
	toGreen(t, cs, 2)
	driftPass(t, cs, 2)
	leaf := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 2, "numstat": "112\t0\tpuzzles/day7.go", "name_status": "A\tpuzzles/day7.go"})
	if leaf["ok"] != true || leaf["class"] != "leaf" {
		t.Fatalf("leaf scope = %v, want class leaf", leaf)
	}
	if roster := seatList(leaf["roster"]); len(roster) != 3 ||
		roster[0] != "validity" || roster[1] != "coverage" || roster[2] != "refuter" {
		t.Errorf("leaf roster = %v, want [validity coverage refuter] unchanged (criterion 4)", leaf["roster"])
	}
	if optional := seatList(leaf["optional_roster"]); len(optional) != 0 {
		t.Errorf("leaf round 1 grew optional tags %v", optional)
	}
}

// TestReviewScopeForceFullRosterFlag — the escape hatch at the tool surface:
// force_full_roster=true keeps every derived seat required. Against today's
// schema the input does not exist, so the call itself is the red signal; green
// adds the field and suppresses the tier, not the size narrowing.
func TestReviewScopeForceFullRosterFlag(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	scopedReviseRound1(t, cs, 1, "3\t1\tinternal/store/store.go", "")

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":           1,
		"numstat":           "3\t1\tinternal/store/store.go",
		"delta_numstat":     "1\t1\tinternal/store/store.go",
		"delta_name_status": "M\tinternal/store/store.go",
		"force_full_roster": true})
	if scope["ok"] != true {
		t.Fatalf("round-2 forced scope: %v", scope)
	}
	if optional := seatList(scope["optional_roster"]); len(optional) != 0 {
		t.Errorf("optional_roster = %v, want none — force_full_roster suppresses the optional tier", optional)
	}
	required := seatList(scope["roster"])
	if len(required) != 3 || required[0] != "security" || required[1] != "validity" || required[2] != "refuter" {
		t.Errorf("roster = %v, want the delta class's [security validity refuter] all required — the flag "+
			"forces the tier off, it does not change the size derivation", scope["roster"])
	}
}

// TestReviewScopeRiskClassAdvisoryNamesTheEscapeHatch — a destructive-classed
// task whose round-2 derivation tagged seats optional gets an `issues` advisory
// naming force_full_roster: guidance, never a refusal (the deltaGuidance
// pattern), because auto-forcing on risk_class would nullify the feature on
// exactly its grounding case — task 139 WAS concurrent + destructive and is
// where the waste happened.
func TestReviewScopeRiskClassAdvisoryNamesTheEscapeHatch(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "risky", "risk_class": "destructive"})
	// A destructive task's design advance is matrix-gated, so toGreen's plain
	// evidence would be refused — walk the stages with matrixDesign instead.
	startLane(t, cs, 1)
	for _, stage := range []struct{ to, evidence string }{
		{"design", matrixDesign},
		{"red", "failing"},
		{"green", "passing"},
	} {
		env := callEnvelope(t, cs, "task_advance", map[string]any{
			"task_id": 1, "to_stage": stage.to, "evidence": stage.evidence})
		if env["ok"] != true {
			t.Fatalf("task_advance to %s: %v", stage.to, env)
		}
	}
	driftPass(t, cs, 1)
	scopedReviseRound1(t, cs, 1, "3\t1\tinternal/store/store.go", "")

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":           1,
		"numstat":           "3\t1\tinternal/store/store.go",
		"delta_numstat":     "1\t1\tinternal/store/store.go",
		"delta_name_status": "M\tinternal/store/store.go"})
	if scope["ok"] != true {
		t.Fatalf("round-2 scope on the destructive task: %v", scope)
	}
	if optional := seatList(scope["optional_roster"]); len(optional) == 0 {
		t.Fatalf("optional_roster = %v, want seats tagged — risk_class must NOT auto-force the full "+
			"roster (task 139, the grounding case, was destructive)", scope["optional_roster"])
	}
	if issues := fmt.Sprintf("%v", scope["issues"]); !strings.Contains(issues, "force_full_roster") {
		t.Errorf("issues = %v, want an advisory naming force_full_roster — a destructive-classed task's "+
			"lead is told the escape hatch exists, and told only (guidance, never a refusal)", scope["issues"])
	}
}
