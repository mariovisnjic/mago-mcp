package tests

import (
	"strings"
	"testing"
)

// Task 114: the REFUTER seat through the MCP surface. The accepted design —
// roster rule (b): the refuter joins every roster containing a code seat
// (security OR validity), so small, leaf and full rounds gain a fourth,
// purely adversarial checker ("this code has a bug; find it"), while a
// docs-only round stays coverage-only. review_report accepts
// checker=refuter, the no-scope fail-safe demands the refuter's report, and
// finding_record accepts seat=refuter for provenance.
//
// Every test here compiles against today's tool surface — "refuter" is data.
// RED today unless marked GREEN PIN.

// rosterStrings converts a reply's roster ([]any of strings) for contains
// checks.
func rosterStrings(t *testing.T, env map[string]any, key string) []string {
	t.Helper()
	raw, _ := env[key].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("%s entry %v is not a string in %v", key, v, env)
		}
		out = append(out, s)
	}
	return out
}

// TestReviewReportAcceptsRefuterChecker — RED today (invalid-argument at the
// tool enum; after the Go change alone, the DB CHECK — which is what stages
// migration 0024's necessity).
func TestReviewReportAcceptsRefuterChecker(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "refute me"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "refuter", "verdict": "fail",
		"report": "concrete failure: X happens at store.go:42, then Y breaks"})
	if env["ok"] != true {
		t.Fatalf("review_report(checker=refuter) not ok: %v — the refuter is a first-class seat", env)
	}
	if env["checker"] != "refuter" {
		t.Errorf("reply checker = %v, want refuter", env["checker"])
	}
}

// TestReviewScopeRosterIncludesRefuterForCode — RED today: both code classes
// below must derive a roster containing the refuter (rule (b)).
func TestReviewScopeRosterIncludesRefuterForCode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		args      map[string]any
		wantClass string
	}{
		{"small", map[string]any{
			"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"}, "small"},
		{"leaf", map[string]any{
			"task_id": 1, "numstat": "120\t0\tnewpkg/new.go",
			"name_status": "A\tnewpkg/new.go"}, "leaf"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := newTestClient(t)
			callEnvelope(t, cs, "task_create", map[string]any{"subject": "scope " + tc.name})
			toGreen(t, cs, 1)

			env := callEnvelope(t, cs, "review_scope", tc.args)
			if env["ok"] != true || env["class"] != tc.wantClass {
				t.Fatalf("scope not ok / class = %v, want %s: %v", env["class"], tc.wantClass, env)
			}
			roster := rosterStrings(t, env, "roster")
			found := false
			for _, c := range roster {
				if c == "refuter" {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s roster = %v, want it to include refuter — rule (b): the refuter joins "+
					"every roster containing a code seat", tc.wantClass, roster)
			}
		})
	}
}

// TestReviewScopeDocsOnlyRosterExcludesRefuter — GREEN PIN (must pass today
// AND after green): a docs-only round has no code to refute, so its roster
// stays exactly [coverage] — rule (b)'s negative half.
func TestReviewScopeDocsOnlyRosterExcludesRefuter(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "docs only"})
	toGreen(t, cs, 1)

	env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "2\t1\tREADME.md"})
	if env["ok"] != true || env["class"] != "docs-only" {
		t.Fatalf("scope not ok / class = %v, want docs-only: %v", env["class"], env)
	}
	roster := rosterStrings(t, env, "roster")
	if len(roster) != 1 || roster[0] != "coverage" {
		t.Fatalf("docs-only roster = %v, want exactly [coverage] — no code, no refuter", roster)
	}
}

// TestNoScopeFallbackRequiresRefuter — RED today: with no scope declared the
// fail-safe roster is ALL of ValidCheckers, so after the three lens seats
// reported, the reply must still name the refuter as missing, and the close
// must refuse naming it.
func TestNoScopeFallbackRequiresRefuter(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "fail-safe"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	var last map[string]any
	for _, c := range []string{"security", "validity", "coverage"} {
		last = callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
		if last["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", c, last)
		}
	}
	missing := rosterStrings(t, last, "missing")
	if len(missing) != 1 || missing[0] != "refuter" {
		t.Fatalf("missing after the three lens reports = %v, want [refuter] — the no-declaration "+
			"fail-safe roster includes the refuter", missing)
	}

	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("close over 3 of 4 fail-safe seats: want incomplete-review, got: %v", env)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "refuter") {
		t.Errorf("the incomplete-review refusal does not name the refuter: %q", next)
	}
}

// TestReviewCloseSmallRosterRequiresRefuter — RED today: a declared small
// scope derives {security, validity, refuter}; with only the two lens
// reports in, the close must refuse as incomplete and name the refuter.
func TestReviewCloseSmallRosterRequiresRefuter(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "small"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"})
	if scope["ok"] != true || scope["class"] != "small" {
		t.Fatalf("small scope not recorded: %v", scope)
	}
	for _, c := range []string{"security", "validity"} {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", c, env)
		}
	}

	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("small-roster close without the refuter: want incomplete-review, got: %v", env)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "refuter") {
		t.Errorf("the incomplete-review refusal does not name the refuter: %q", next)
	}
}

// TestReviewRoundWithRefuterShips — RED today at the refuter's report: the
// happy path end-to-end. All four fail-safe seats report pass, the round
// consolidates, ships, and the task completes — the widened machinery closes
// cleanly.
func TestReviewRoundWithRefuterShips(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "four seats"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	for _, c := range []string{"security", "validity", "coverage", "refuter"} {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings from " + c})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", c, env)
		}
	}
	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "four clean reports; nothing to screen"})
	if env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
	verifyPass(t, cs, 1)
	env = callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "all four checkers pass"})
	if env["ok"] != true {
		t.Fatalf("review_close not ok: %v", env)
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("complete after a four-seat ship should succeed: %v", done)
	}
}

// TestFindingRecordAcceptsRefuterSeat — RED today: a refuter finding must
// carry its own provenance through finding_record.
func TestFindingRecordAcceptsRefuterSeat(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "provenance"})

	env := callEnvelope(t, cs, "finding_record", map[string]any{
		"task_id": 1, "seat": "refuter", "title": "adversarial catch",
		"narrative": "X happens at store.go:42, then Y breaks",
		"citation":  "internal/store/store.go:42", "class": "latent-note"})
	if env["ok"] != true {
		t.Fatalf("finding_record(seat=refuter) not ok: %v — refuter findings must not be forced "+
			"into a lens seat's name", env)
	}
}

// TestRefuterToolTextsNameTheSeat — RED today: the tool surface must teach
// the seat where a caller reads — review_report's checker schema and
// review_scope's roster-derivation description. Fact pins (the word), not
// phrasings.
func TestRefuterToolTextsNameTheSeat(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	byName := advertised(t, cs)

	mustTool(t, cs, "review_report")
	schema := strings.ToLower(string(mustJSON(t, toolSchema(t, byName["review_report"]))))
	if !strings.Contains(schema, "refuter") {
		t.Errorf("review_report's input schema never says refuter: a checker agent reading only "+
			"the schema cannot learn the seat exists\n%s", schema)
	}

	mustTool(t, cs, "review_scope")
	desc := strings.ToLower(byName["review_scope"].Description)
	if !strings.Contains(desc, "refuter") {
		t.Errorf("review_scope's description never says refuter: the roster derivation it "+
			"documents is the caller's contract\n%q", byName["review_scope"].Description)
	}

	mustTool(t, cs, "finding_record")
	fschema := strings.ToLower(string(mustJSON(t, toolSchema(t, byName["finding_record"]))))
	if !strings.Contains(fschema, "refuter") {
		t.Errorf("finding_record's input schema never lists the refuter seat\n%s", fschema)
	}
}
