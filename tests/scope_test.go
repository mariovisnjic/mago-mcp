package tests

import (
	"strings"
	"testing"
)

// These tests define the risk-scaled checker roster (roadmap step 11): the
// closing step declares the lane's diff shape by pasting `git diff --numstat`
// output into review_scope, the server derives and RECORDS the round's
// required roster — docs-only → coverage; small code diff → security +
// validity (drift already screened criteria coverage); anything else, binary
// included, → all three — and review_close requires exactly that roster at
// the current head. Fail-safe: no declaration means the full roster; a stage
// move makes a declaration stale.

func TestReviewScopeRequiresGreen(t *testing.T) {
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
	if len(roster) != 2 || roster[0] != "security" || roster[1] != "validity" {
		t.Fatalf("small roster = %v, want [security validity]", scope["roster"])
	}

	// The missing list follows the roster, not the full trio.
	rep := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "no findings"})
	missing, _ := rep["missing"].([]any)
	if len(missing) != 1 || missing[0] != "validity" {
		t.Fatalf("missing after security = %v, want [validity]", rep["missing"])
	}

	callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "validity", "verdict": "pass", "report": "no findings"})
	callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "small-diff round; both reports clean"})
	closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "small-diff round"})
	if closed["ok"] != true {
		t.Fatalf("small close with security+validity should succeed: %v", closed)
	}
	done := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if done["ok"] != true {
		t.Fatalf("complete after small ship should succeed: %v", done)
	}
}

func TestReviewScopeFullBySize(t *testing.T) {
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
	if len(missing) != 2 {
		t.Fatalf("missing should still list the required pair, got %v", env["missing"])
	}
}

func TestDocsDirectoryCodeIsNotDocs(t *testing.T) {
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
	if len(roster) != 2 || roster[0] != "security" || roster[1] != "validity" {
		t.Fatalf("docs-dir code roster = %v, want [security validity]", scope["roster"])
	}
}

func TestDoubleExtensionIsNotDocs(t *testing.T) {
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

func TestTaskReadShowsReviewScopes(t *testing.T) {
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
