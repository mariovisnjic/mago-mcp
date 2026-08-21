package tests

import (
	"fmt"
	"strings"
	"testing"
)

// These tests define the risk-scaled checker roster (roadmap step 11): the
// closing step declares the lane's diff shape by pasting `git diff --numstat`
// output into review_scope, the server derives and RECORDS the round's
// required roster — docs-only → coverage; small code diff → security +
// validity + refuter (drift already screened criteria coverage); anything
// else, binary included, → all four — and review_close requires exactly that
// roster at the current head. Fail-safe: no declaration means the full
// roster; a stage move makes a declaration stale. Roadmap step 34 adds the
// leaf class: an optional second declaration, name_status (verbatim `git diff
// --name-status --no-renames`), cross-checked against the numstat (same path
// set both directions, every A path's removed count 0), proves an
// additions-only code diff — every entry status A, no binaries, ≤ 3 files,
// ≤ 200 added lines — and drops the security seat: class "leaf", roster
// validity + coverage + refuter. The refuter — the adversarial seat — joins
// every roster containing a code seat, so only docs-only rounds run without
// it. Precedence: docs-only > binary (full) > small > leaf > full; without
// name_status today's classes stay byte-identical.

func TestReviewScopeRequiresGreen(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	startLane(t, cs, 1)
	env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "1\t1\tREADME.md"})
	if env["ok"] != false || env["reason"] != "not-green" {
		t.Fatalf("scope before green: want not-green, got: %v", env)
	}
}

func TestReviewScopeDocsOnly(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "12\t3\tREADME.md\n5\t0\tdocs/guide.md"})
	if scope["ok"] != true || scope["class"] != "docs-only" {
		t.Fatalf("docs-only scope: got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 1 || roster[0] != "coverage" {
		t.Fatalf("docs-only roster = %v, want [coverage]", scope["roster"])
	}

	// One coverage report (plus the consolidation) is now a complete round.
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "pass", "report": "doc matches the ask"})
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "docs-only round; coverage clean"})
	verifyPass(t, cs, 1)
	closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "docs-only round"})
	if closed["ok"] != true {
		t.Fatalf("docs-only close with coverage alone should succeed: %v", closed)
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("complete after docs-only ship should succeed: %v", done)
	}
}

func TestReviewScopeSmallDiff(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"})
	if scope["ok"] != true || scope["class"] != "small" {
		t.Fatalf("small scope: got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 3 || roster[0] != "security" || roster[1] != "validity" || roster[2] != "refuter" {
		t.Fatalf("small roster = %v, want [security validity refuter]", scope["roster"])
	}

	// The missing list follows the roster, not the full set.
	rep := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "no findings"})
	missing, _ := rep["missing"].([]any)
	if len(missing) != 2 || missing[0] != "validity" || missing[1] != "refuter" {
		t.Fatalf("missing after security = %v, want [validity refuter]", rep["missing"])
	}

	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "validity", "verdict": "pass", "report": "no findings"})
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "refuter", "verdict": "pass", "report": "tried and could not"})
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "small-diff round; all roster reports clean"})
	verifyPass(t, cs, 1)
	closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "small-diff round"})
	if closed["ok"] != true {
		t.Fatalf("small close with security+validity+refuter should succeed: %v", closed)
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("complete after small ship should succeed: %v", done)
	}
}

func TestReviewScopeFullBySize(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	big := "120\t40\tinternal/store/store.go\n80\t10\tinternal/tools/lane.go\n30\t5\tinternal/dashboard/dashboard.go\n25\t2\ttests/tools_test.go"
	scope := callEnvelope(t, cs, "review_scope", map[string]any{"task_id": 1, "numstat": big})
	if scope["ok"] != true || scope["class"] != "full" {
		t.Fatalf("big diff should be class full, got: %v", scope)
	}
	for _, c := range []string{"security", "validity"} {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
	}
	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("full-class close with 2/3: want incomplete-review, got: %v", env)
	}
}

func TestReviewScopeBinaryIsFull(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	// git numstat prints "-\t-\tpath" for binary files: size unknowable, so
	// the class is conservatively full even though it is one file.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "-\t-\tassets/logo.png"})
	if scope["ok"] != true || scope["class"] != "full" {
		t.Fatalf("binary diff should be class full, got: %v", scope)
	}
}

func TestNoScopeMeansFullRoster(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	for _, c := range []string{"security", "validity"} {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
	}
	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("no scope declared: close with 2/3 must be refused, got: %v", env)
	}
	if next, _ := env["next"].(string); !strings.Contains(next, "coverage") {
		t.Errorf("refusal should name the missing checker, got %q", next)
	}
}

func TestScopeStaleAfterCodeMoves(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "2\t1\tREADME.md"})

	// New code lands: the docs-only declaration must not cover it.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail v2"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "pass v2"})
	driftPass(t, cs, 1)

	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "pass", "report": "covered"})
	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("stale scope must fall back to the full roster, got: %v", env)
	}
}

func TestExtraReportOutsideRosterAllowed(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tinternal/store/store.go"})

	// Coverage isn't required for a small diff, but extra review is welcome.
	env := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "coverage", "verdict": "pass", "report": "looked anyway"})
	if env["ok"] != true {
		t.Fatalf("extra report outside the roster should be allowed: %v", env)
	}
	missing, _ := env["missing"].([]any)
	if len(missing) != 3 {
		t.Fatalf("missing should still list the required seats, got %v", env["missing"])
	}
}

func TestDocsDirectoryCodeIsNotDocs(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Round-1 security finding: code under a docs/ directory is still code —
	// the classifier keys on the FILE, never the directory it sits in.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "150\t40\tinternal/docs/database.go"})
	if scope["ok"] != true || scope["class"] != "full" {
		t.Fatalf("go file under docs/ must not reduce the roster: got %v", scope)
	}

	// Small code under docs/ scales to small — but keeps security, never
	// coverage-only.
	scope = callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "5\t1\tdocs/gen.go"})
	if scope["ok"] != true || scope["class"] != "small" {
		t.Fatalf("small go file under docs/ should be class small: got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 3 || roster[0] != "security" || roster[1] != "validity" || roster[2] != "refuter" {
		t.Fatalf("docs-dir code roster = %v, want [security validity refuter]", scope["roster"])
	}
}

func TestDoubleExtensionIsNotDocs(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Round-2 security finding: a docs suffix only counts when the stem has
	// no further extension — exploit.go.md is disguised code, not docs.
	for _, numstat := range []string{
		"10\t2\texploit.go.md",
		"4\t0\tshell.sh.txt",
	} {
		scope := callEnvelope(t, cs, "review_scope", map[string]any{"task_id": 1, "numstat": numstat})
		if scope["ok"] != true || scope["class"] == "docs-only" {
			t.Errorf("%q must not classify docs-only, got: %v", numstat, scope)
		}
		roster, _ := scope["roster"].([]any)
		if len(roster) < 2 || roster[0] != "security" {
			t.Errorf("%q roster = %v, want security kept", numstat, scope["roster"])
		}
	}

	// Plain docs names keep working — the stem carries no extension.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "3\t1\tREADME.md\n2\t0\tdocs/notes.txt"})
	if scope["ok"] != true || scope["class"] != "docs-only" {
		t.Fatalf("plain docs names should stay docs-only, got: %v", scope)
	}
}

func TestRenameSyntaxRefused(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Round-1 validity finding: git's rename syntax is not a path — declaring
	// it must be refused (and steer to --no-renames), never classified.
	for _, numstat := range []string{
		"0\t0\tdocs/old.go => new.go",
		"1\t1\tinternal/{old => new}/store.go",
	} {
		env := callEnvelope(t, cs, "review_scope", map[string]any{"task_id": 1, "numstat": numstat})
		if env["ok"] != false || env["reason"] != "invalid-argument" {
			t.Errorf("rename line %q: want invalid-argument, got: %v", numstat, env)
		}
		if next, _ := env["next"].(string); !strings.Contains(next, "--no-renames") {
			t.Errorf("rename refusal should steer to --no-renames, got %q", next)
		}
	}
}

func TestReviewScopeValidation(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	for name, numstat := range map[string]string{
		"empty":    "   ",
		"garbage":  "this is not numstat output",
		"no path":  "3\t1",
		"oversize": strings.Repeat("1\t1\ta.go\n", 8*1024),
	} {
		env := callEnvelope(t, cs, "review_scope", map[string]any{"task_id": 1, "numstat": numstat})
		if env["ok"] != false || env["reason"] != "invalid-argument" {
			t.Errorf("%s: want invalid-argument, got: %v", name, env)
		}
	}
}

func TestReviewScopeLeafAdditionsOnly(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "112\t0\tpuzzles/day7.go",
		"name_status": "A\tpuzzles/day7.go"})
	if scope["ok"] != true || scope["class"] != "leaf" {
		t.Fatalf("additions-only scope: want class leaf, got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 3 || roster[0] != "validity" || roster[1] != "coverage" || roster[2] != "refuter" {
		t.Fatalf("leaf roster = %v, want [validity coverage refuter]", scope["roster"])
	}
	if why, _ := scope["why"].(string); !strings.Contains(why, "additions-only") {
		t.Errorf("leaf why should say additions-only, got %q", scope["why"])
	}

	// The reduced round completes without security.
	driftPass(t, cs, 1)
	for _, c := range []string{"validity", "coverage", "refuter"} {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": c, "verdict": "pass", "report": "no findings"})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", c, env)
		}
	}
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "leaf round; all roster reports clean"})
	verifyPass(t, cs, 1)
	closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "leaf round"})
	if closed["ok"] != true {
		t.Fatalf("leaf close with validity+coverage+refuter should succeed: %v", closed)
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("complete after leaf ship should succeed: %v", done)
	}
}

func TestReviewScopeLeafIncompleteWithoutCoverage(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "112\t0\tpuzzles/day7.go",
		"name_status": "A\tpuzzles/day7.go"})
	if scope["ok"] != true || scope["class"] != "leaf" {
		t.Fatalf("leaf scope: got %v", scope)
	}
	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "validity", "verdict": "pass", "report": "no findings"})

	env := callEnvelope(t, cs, "review_close", map[string]any{"task_id": 1, "decision": "ship"})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("leaf close with validity alone: want incomplete-review, got: %v", env)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "coverage") {
		t.Errorf("refusal should name the missing coverage seat, got %q", next)
	}
	if strings.Contains(next, "security") {
		t.Errorf("security is not in the leaf roster — the refusal must not demand it, got %q", next)
	}
}

func TestReviewScopeLeafRequiresNameStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// The same additions-only numstat WITHOUT the name_status declaration
	// cannot prove additions-only — today's size rules stand: 112 changed
	// lines is over the small cap, so the class is full.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "112\t0\tpuzzles/day7.go"})
	if scope["ok"] != true || scope["class"] != "full" {
		t.Fatalf("no name_status: want class full, got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 4 {
		t.Fatalf("no-name_status roster = %v, want the full roster", scope["roster"])
	}
	if why, _ := scope["why"].(string); !strings.Contains(why, "file(s)") || !strings.Contains(why, "full roster") {
		t.Errorf("why should keep today's size shape, got %q", scope["why"])
	}
}

func TestReviewScopeLeafCap(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// All additions, but 250 added lines is over the 200 leaf cap → full.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "90\t0\ta.go\n90\t0\tb.go\n70\t0\tc.go",
		"name_status": "A\ta.go\nA\tb.go\nA\tc.go"})
	if scope["ok"] != true || scope["class"] != "full" {
		t.Fatalf("250 added lines is over the leaf cap: want class full, got %v", scope)
	}
}

func TestReviewScopeLeafDefeatedByModification(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// One modified file poisons the additions-only claim — the size rules
	// stand (80 changed lines across 2 files → full) and security stays.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "77\t0\tinternal/tools/newtool.go\n3\t0\tinternal/tools/tools.go",
		"name_status": "A\tinternal/tools/newtool.go\nM\tinternal/tools/tools.go"})
	if scope["ok"] != true || scope["class"] != "full" {
		t.Fatalf("an M entry must defeat leaf: want class full, got %v", scope)
	}
	if roster := fmt.Sprintf("%v", scope["roster"]); !strings.Contains(roster, "security") {
		t.Errorf("roster = %v, want security kept", scope["roster"])
	}
}

func TestReviewScopeLeafDocsStayDocs(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// An all-A docs diff is still docs-only — the docs class outranks leaf.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "10\t0\tnotes/readme.md",
		"name_status": "A\tnotes/readme.md"})
	if scope["ok"] != true || scope["class"] != "docs-only" {
		t.Fatalf("all-A docs diff: want class docs-only, got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 1 || roster[0] != "coverage" {
		t.Fatalf("docs-only roster = %v, want [coverage]", scope["roster"])
	}
}

func TestReviewScopeLeafSmallStaysSmall(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Within the small thresholds the small class outranks leaf — security
	// never drops for a diff small already covers.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "30\t0\tx/y.go",
		"name_status": "A\tx/y.go"})
	if scope["ok"] != true || scope["class"] != "small" {
		t.Fatalf("30-line all-A code diff: want class small, got %v", scope)
	}
	roster, _ := scope["roster"].([]any)
	if len(roster) != 3 || roster[0] != "security" || roster[1] != "validity" || roster[2] != "refuter" {
		t.Fatalf("small roster = %v, want [security validity refuter]", scope["roster"])
	}
}

func TestReviewScopeNameStatusMismatch(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// The two declarations must describe the same diff — a path-set mismatch
	// is refused, never classified.
	env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "5\t0\ta.go", "name_status": "A\tb.go"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("path-set mismatch: want invalid-argument, got: %v", env)
	}
	if mention := fmt.Sprintf("%v %v", env["next"], env["issues"]); !strings.Contains(mention, "same diff") {
		t.Errorf("refusal should say both declarations must describe the same diff, got %q", mention)
	}
}

func TestReviewScopeNameStatusRenameRefused(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Rename statuses (R100, C75) mean the declaration wasn't made with
	// --no-renames — refused and steered, never classified.
	env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "1\t1\tnew.go",
		"name_status": "R100\told.go\tnew.go"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("rename status line: want invalid-argument, got: %v", env)
	}
	if next, _ := env["next"].(string); !strings.Contains(next, "--no-renames") {
		t.Errorf("rename refusal should steer to --no-renames, got %q", next)
	}
}

func TestReviewScopeLeafBinaryStaysFull(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// A binary's size is unknowable from numstat — the conservative full
	// class wins even when the file is a pure addition.
	scope := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "-\t-\tassets/img.png",
		"name_status": "A\tassets/img.png"})
	if scope["ok"] != true || scope["class"] != "full" {
		t.Fatalf("binary addition: want class full, got %v", scope)
	}
}

func TestReviewScopeDuplicateNumstatPathRefused(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// Revise-round security finding: a duplicate path in the numstat collapses
	// last-wins in the parser map, so a garbled double-paste whose LAST line
	// removes nothing defeats the "an A file removed nothing" cross-check and
	// silently classes leaf — dropping the security seat over a hidden
	// modification. A duplicate is a garbled paste; refuse it, never classify.
	env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "5\t3\tx.go\n100\t0\tx.go",
		"name_status": "A\tx.go"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("duplicate numstat path: want invalid-argument, got: %v", env)
	}
	mention := strings.ToLower(fmt.Sprintf("%v %v", env["next"], env["issues"]))
	if !strings.Contains(mention, "twice") && !strings.Contains(mention, "duplicate") {
		t.Errorf("refusal should name the duplicate path, got %q", mention)
	}
}

func TestReviewScopeDuplicateNumstatPathRefusedWithoutNameStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// A duplicate path is a garbled paste per se — refused even without a
	// name_status declaration and any leaf claim, never silently classified
	// by the summed sizes.
	env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "5\t3\tx.go\n100\t0\tx.go"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("duplicate numstat path without name_status: want invalid-argument, got: %v", env)
	}
	mention := strings.ToLower(fmt.Sprintf("%v %v", env["next"], env["issues"]))
	if !strings.Contains(mention, "twice") && !strings.Contains(mention, "duplicate") {
		t.Errorf("refusal should name the duplicate path, got %q", mention)
	}
}

func TestReviewScopeDuplicateNameStatusPathRefused(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)

	// The same last-wins collapse lives in the name_status parser — a path
	// declared twice there is the same garbled paste, refused the same way.
	env := callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id":     1,
		"numstat":     "10\t0\tx.go",
		"name_status": "A\tx.go\nA\tx.go"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("duplicate name_status path: want invalid-argument, got: %v", env)
	}
	mention := strings.ToLower(fmt.Sprintf("%v %v", env["next"], env["issues"]))
	if !strings.Contains(mention, "twice") && !strings.Contains(mention, "duplicate") {
		t.Errorf("refusal should name the duplicate path, got %q", mention)
	}
}

func TestTaskReadShowsReviewScopes(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	callEnvelope(t, cs, "review_scope", map[string]any{
		"task_id": 1, "numstat": "2\t1\tREADME.md"})

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	scopes, ok := read["review_scopes"].([]any)
	if !ok || len(scopes) != 1 {
		t.Fatalf("review_scopes = %v, want 1 entry", read["review_scopes"])
	}
	first := scopes[0].(map[string]any)
	if first["class"] != "docs-only" {
		t.Errorf("scope entry = %v, want the recorded docs-only class", first)
	}
}
