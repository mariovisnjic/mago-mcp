// Task 148 (review_close round metadata): the round's decision row carries two
// optional context fields — `termination_rule`, the severity floor the rest of
// the review chain judges new findings against, and `round_commit`, the lane
// commit capturing the round's code state — and later rounds READ THEM BACK
// through review_scope and task_read.
//
// Written before the implementation, per the workflow. Every test here drives
// the real server through its tool surface, so what it pins is what an agent
// can actually observe.
//
// WHY THIS FILE REFERENCES NO NEW store SYMBOL. `store.DefaultTerminationRule`
// and `store.RoundMeta` do not exist yet, and Go compiles per PACKAGE: one
// reference to either would make the whole `tests` package fail to build, and
// the red run would be a single "undefined:" line instead of the fourteen
// concrete assertion failures below. So the default text is pinned BEHAVIOURALLY
// — the same bytes from review_scope and from task_read, and the same bytes
// across two different tasks — which no implementation can satisfy without a
// single shared constant, plus the phrases the design committed to. The columns
// themselves are pinned in internal/store/round_metadata_migration_test.go.
package tests

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

// closeRound runs one whole review round at the task's CURRENT head — every
// checker reports, the consolidator proposes, and review_close decides — with
// whatever round metadata `meta` carries. The consolidator's proposal always
// matches the decision, so the close reply's `issues` stays empty and an entry
// appearing there is unambiguously the one under test.
//
// A revise close writes no stage_log row, so consecutive calls close
// consecutive rounds at ONE head — which is exactly the shape the sticky
// semantics have to survive.
func closeRound(t *testing.T, cs *mcp.ClientSession, id float64, decision, notes string, meta map[string]any) map[string]any {
	t.Helper()
	for _, c := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": c, "verdict": "pass", "report": "report from " + c})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", c, env)
		}
	}
	if env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": decision, "report": "consolidated"}); env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
	if decision == "ship" {
		verifyPass(t, cs, id)
	}
	args := map[string]any{"task_id": id, "decision": decision, "notes": notes}
	for k, v := range meta {
		args[k] = v
	}
	return callEnvelope(t, cs, "review_close", args)
}

// greenTask creates a task, drives it to green and records the drift pass — the
// state every review round starts from.
func greenTask(t *testing.T, cs *mcp.ClientSession, subject string) float64 {
	t.Helper()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": subject, "brief": "the ask."})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	return 1
}

// scopeAt declares a diff shape and returns the review_scope reply. Extra
// arguments (delta_numstat, delta_name_status) ride `extra`.
func scopeAt(t *testing.T, cs *mcp.ClientSession, id float64, numstat string, extra map[string]any) map[string]any {
	t.Helper()
	args := map[string]any{"task_id": id, "numstat": numstat}
	for k, v := range extra {
		args[k] = v
	}
	env := callEnvelope(t, cs, "review_scope", args)
	if env["ok"] != true {
		t.Fatalf("review_scope not ok: %v", env)
	}
	return env
}

// ruleOf reads the termination_rule a reply carries, failing loudly when the
// key is absent — an absent key is the failure this whole task exists to
// remove, so it must never read as an empty rule.
func ruleOf(t *testing.T, env map[string]any, what string) string {
	t.Helper()
	raw, present := env["termination_rule"]
	if !present {
		t.Fatalf("%s carries no `termination_rule` key (keys: %v) — every review_scope and task_read "+
			"reply must echo the rule in force, defaulted when none was recorded", what, keysOf(env))
	}
	s, ok := raw.(string)
	if !ok {
		t.Fatalf("%s termination_rule = %v (%T), want a string", what, raw, raw)
	}
	return s
}

// commitOf reads the round_commit anchor a task_read reply carries. Present even
// when empty: a reader has to be able to tell "no commit recorded" from "this
// server does not report one".
func commitOf(t *testing.T, env map[string]any, what string) string {
	t.Helper()
	raw, present := env["round_commit"]
	if !present {
		t.Fatalf("%s carries no `round_commit` key (keys: %v) — the anchor is returned even when empty, "+
			"so 'nothing recorded' is distinguishable from 'not reported'", what, keysOf(env))
	}
	s, ok := raw.(string)
	if !ok {
		t.Fatalf("%s round_commit = %v (%T), want a string", what, raw, raw)
	}
	return s
}

// ---------------------------------------------------------------------------
// AC2 — unset means the DEFAULT, and the default is one shared constant
// ---------------------------------------------------------------------------

// TestTerminationRuleDefaultsWhenUnset pins criterion 2, SURGICALLY UPDATED by
// task 156 (AC1/AC3): the routine `termination_rule` echo on review_scope and
// task_read no longer carries the full ~700-byte default guidance text on
// EVERY call — that was task 156's own root-cause measurement, "697 bytes to
// say no rule was recorded" — it now carries a short pointer to
// review_scope's own tool description, which is where the full text moved
// (paid once per session, per AC2). See
// TestReviewScopeDescriptionCarriesTheDefaultTerminationRule below for the
// other half of that claim: the full text actually lives somewhere a caller
// can still read it.
//
// The STRUCTURAL checks this test pinned are unchanged and still matter just
// as much for a short pointer as for the old long text: the two SURFACES
// must agree byte for byte, and two different TASKS must agree byte for
// byte — a per-surface literal or a per-task derivation would fail either
// one even though both are short strings.
func TestTerminationRuleDefaultsWhenUnset(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "default rule")

	scope := scopeAt(t, cs, id, "3\t1\tinternal/store/review.go", nil)
	fromScope := ruleOf(t, scope, "review_scope (round 1, nothing recorded)")
	fromRead := ruleOf(t, readAt(t, cs, id, "operative"), "task_read (round 1, nothing recorded)")

	if fromScope != fromRead {
		t.Errorf("review_scope and task_read disagree about the default rule.\n"+
			"  review_scope: %q\n  task_read:    %q\n"+
			"Both must resolve through ONE constant, or a consolidator reading one surface judges by a "+
			"different floor than one reading the other", fromScope, fromRead)
	}
	if fromScope == store.DefaultTerminationRule {
		t.Errorf("the default rule echo is still the full %d-byte store.DefaultTerminationRule text — "+
			"task 156 AC1/AC3: the routine echo must be a short POINTER now; the full text moved to "+
			"review_scope's own description (paid once per session), not repeated on every call: %q",
			len(store.DefaultTerminationRule), fromScope)
	}
	if n := len(fromScope); n > maxNextBytes {
		t.Errorf("the default rule echo is %d bytes, over the %d-byte next-text budget (task 156, AC1): %q",
			n, maxNextBytes, fromScope)
	}
	if !strings.Contains(fromScope, "review_scope") || !strings.Contains(strings.ToLower(fromScope), "description") {
		t.Errorf("the default rule echo does not point the caller at review_scope's description for the "+
			"full default floor text: %q", fromScope)
	}

	// A second task, same server: a default derived per task is not a default.
	other := newTestClient(t)
	otherID := greenTask(t, other, "default rule, second task")
	otherScope := scopeAt(t, other, otherID, "3\t1\tinternal/store/review.go", nil)
	if got := ruleOf(t, otherScope, "review_scope (second task)"); got != fromScope {
		t.Errorf("two tasks got different default rules — the default is a constant, not a derivation.\n"+
			"  task A: %q\n  task B: %q", fromScope, got)
	}
}

// TestReviewScopeDescriptionCarriesTheDefaultTerminationRule is task 156's
// companion to the shrink above (AC2/AC3): the full default floor text must
// still be reachable somewhere a caller reads ONCE per session, or shrinking
// the routine echo just deletes the guidance instead of relocating it.
// Mirrors internal/tools/matrixspec_test.go's description-pinning pattern
// (TestTaskAdvanceDescriptionUsesTheSharedMatrixSpec) — the description is
// the ONE place the full text now lives, so this proves the "paid once per
// session" claim rather than merely asserting it in a comment.
func TestReviewScopeDescriptionCarriesTheDefaultTerminationRule(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	toolsMap := advertised(t, cs)
	scope, ok := toolsMap["review_scope"]
	if !ok {
		t.Fatalf("review_scope is not advertised")
	}
	if !strings.Contains(scope.Description, store.DefaultTerminationRule) {
		t.Errorf("review_scope's description does not contain store.DefaultTerminationRule verbatim "+
			"(%d bytes) — task 156 AC2/AC3: the full default floor text must be paid ONCE per session, in "+
			"the description, since the runtime termination_rule echo now carries only a short pointer to it",
			len(store.DefaultTerminationRule))
	}
}

// ---------------------------------------------------------------------------
// AC1 — a recorded rule comes back VERBATIM on both surfaces
// ---------------------------------------------------------------------------

// TestTerminationRuleEchoedVerbatimAfterClose pins criterion 1. The rule is free
// text — deliberately not an enum — so it must survive the round trip exactly:
// the fixture's rule carries an em-dash, a newline and a quote, none of which
// may be normalised, re-wrapped or escaped away.
func TestTerminationRuleEchoedVerbatimAfterClose(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "verbatim rule")

	rule := "Round floor — a NEW finding that is pessimistic-direction, cosmetic, or needs a narrower\n" +
		"interleaving than the last confirmed defect is recorded latent (\"note, not fix\"), not fixed."

	if env := closeRound(t, cs, id, "revise", "round 1 revise", map[string]any{
		"termination_rule": rule}); env["ok"] != true {
		t.Fatalf("review_close(revise, termination_rule=...) not ok: %v", env)
	}

	scope := scopeAt(t, cs, id, "3\t1\tinternal/store/review.go", nil)
	if got := ruleOf(t, scope, "round-2 review_scope"); got != rule {
		t.Errorf("review_scope returned a MANGLED rule.\n  want: %q\n  got:  %q\n"+
			"The rule is free text recorded verbatim — the server never parses, trims or re-wraps it", rule, got)
	}
	if got := ruleOf(t, readAt(t, cs, id, "operative"), "task_read after the close"); got != rule {
		t.Errorf("task_read returned a MANGLED rule.\n  want: %q\n  got:  %q", rule, got)
	}
}

// ---------------------------------------------------------------------------
// THE STICKY SEMANTICS — the subtlest decision in the task
// ---------------------------------------------------------------------------

// TestRoundMetadataIsStickyAcrossOmittingCloses is the load-bearing test of this
// change, and the one an implementer writing the obvious thing will fail.
//
// The obvious implementation is LAST ROW WINS: read the newest decision row and
// return its termination_rule. Every other test in this file passes under it,
// because every other test either records on every close or records on none.
// This one does not: round 1 records a rule and a commit, round 2 records
// NEITHER, and round 3 must still see round 1's values.
//
// Why that is the right answer rather than a preference: the field exists
// because task 139's severity floor was invented ad hoc in round 4 — it is there
// to survive a lead who does not re-type it. Under last-row-wins one forgetful
// close deletes the rule INVISIBLY, and the next consolidator cannot tell "no
// rule was ever set" from "a rule was set and dropped". The cost of sticky — a
// rule is replaced, never cleared — falls the safe way: nothing gates on either
// field, so a stale floor is one the consolidator can read and disagree with,
// where a vanished one is nothing at all.
//
// Round 3 then records DIFFERENT values, pinning the other half: sticky is
// newest-NON-EMPTY, not first-wins.
func TestRoundMetadataIsStickyAcrossOmittingCloses(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "sticky round metadata")

	const ruleOne = "ROUND-1 FLOOR: a new pessimistic-direction or cosmetic finding is a latent note, not a fix."
	const ruleThree = "ROUND-3 FLOOR: only a valid-input defect reopens the chain; everything else is a note."
	const commitOne = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	const commitThree = "fedcba9876543210fedcba9876543210fedcba98"

	// Round 1 — both fields recorded.
	if env := closeRound(t, cs, id, "revise", "round 1 revise", map[string]any{
		"termination_rule": ruleOne, "round_commit": commitOne}); env["ok"] != true {
		t.Fatalf("round 1 close not ok: %v", env)
	}

	// Round 2 — NEITHER field recorded. This is the forgetful lead.
	if env := closeRound(t, cs, id, "revise", "round 2 revise, metadata omitted", nil); env["ok"] != true {
		t.Fatalf("round 2 close not ok: %v", env)
	}

	// Round 3 in progress: round 1's values must still be in force.
	scope := scopeAt(t, cs, id, "3\t1\tinternal/store/review.go", nil)
	if got := ruleOf(t, scope, "round-3 review_scope after an omitting round-2 close"); got != ruleOne {
		t.Errorf("STICKY FAILURE (review_scope): rule = %q, want round 1's %q.\n"+
			"Round 2 closed WITHOUT a termination_rule. Last-row-wins reads round 2's empty column and "+
			"either clears the rule or falls back to the default — both delete a recorded floor invisibly, "+
			"which is the exact forgetting this field exists to survive. The active rule is the newest "+
			"NON-EMPTY value across the task's closes.", got, ruleOne)
	}
	read := readAt(t, cs, id, "operative")
	if got := ruleOf(t, read, "task_read after an omitting round-2 close"); got != ruleOne {
		t.Errorf("STICKY FAILURE (task_read): rule = %q, want round 1's %q", got, ruleOne)
	}
	if got := commitOf(t, read, "task_read after an omitting round-2 close"); got != commitOne {
		t.Errorf("STICKY FAILURE (round_commit): commit = %q, want round 1's %q.\n"+
			"Same rule, same reason, and one extra: falling back to an OLDER commit yields a LARGER delta "+
			"and therefore a WIDER roster — the fail-safe direction — whereas clearing it drops the round "+
			"back to the ever-growing cumulative diff, which is the cost this field exists to remove.",
			got, commitOne)
	}
	// The round-3 scope warned, and it named ROUND 1's commit — the newest one
	// on record, not the empty one round 2 wrote.
	issues := strList(t, scope, "issues")
	if len(issues) != 1 || !strings.Contains(issues[0], commitOne) {
		t.Errorf("round-3 review_scope issues = %v, want exactly one entry naming the sticky commit %q",
			issues, commitOne)
	}

	// Round 3 — different values. Sticky is newest-non-empty, not first-wins.
	if env := closeRound(t, cs, id, "revise", "round 3 revise, human approved another round", map[string]any{
		"termination_rule": ruleThree, "round_commit": commitThree}); env["ok"] != true {
		t.Fatalf("round 3 close not ok: %v", env)
	}
	scope4 := scopeAt(t, cs, id, "3\t1\tinternal/store/review.go", nil)
	if got := ruleOf(t, scope4, "round-4 review_scope"); got != ruleThree {
		t.Errorf("REPLACEMENT FAILURE: rule = %q, want round 3's %q — a later NON-EMPTY value replaces "+
			"the sticky one; sticky is newest-non-empty, never first-wins", got, ruleThree)
	}
	read4 := readAt(t, cs, id, "operative")
	if got := commitOf(t, read4, "task_read after round 3"); got != commitThree {
		t.Errorf("REPLACEMENT FAILURE: commit = %q, want round 3's %q", got, commitThree)
	}

	// And the audit trail is intact: every close's OWN value stays on its own
	// row, so "when did the floor change, and to what" is answerable. That is
	// what makes sticky safe — nothing is overwritten, only shadowed.
	rows := rowsOf(t, readWithSections(t, cs, id, "full", "review_decisions"), "review_decisions")
	if len(rows) != 3 {
		t.Fatalf("review_decisions = %d rows, want the 3 closed rounds", len(rows))
	}
	wantRules := []string{ruleOne, "", ruleThree}
	wantCommits := []string{commitOne, "", commitThree}
	for i, row := range rows {
		if got, _ := row["termination_rule"].(string); got != wantRules[i] {
			t.Errorf("review_decisions[%d].termination_rule = %q, want %q — each close's own value stays "+
				"on its own row (an omitting close stores ''), so the sticky read shadows history "+
				"rather than rewriting it", i, got, wantRules[i])
		}
		if got, _ := row["round_commit"].(string); got != wantCommits[i] {
			t.Errorf("review_decisions[%d].round_commit = %q, want %q", i, got, wantCommits[i])
		}
	}
}

// ---------------------------------------------------------------------------
// AC3 — readable back per round, at EVERY detail level
// ---------------------------------------------------------------------------

// TestRoundMetadataReadableAtEveryDetailLevel pins criterion 3. Decision rows are
// the one head-pinned history with NO per-row freshness flag — the ship gate is
// over MAX(review_decisions.id), reported once as shipped_at_head — so they are
// never filtered at any level (pinned by bounded_reads_test.go:876-909). The new
// columns inherit that: both rounds' values come back at manifest, operative and
// full alike.
//
// manifest matters most. The manifest projection is a SEPARATE struct and a
// SEPARATE reader, and adding a column takes four coordinated edits; a manifest
// that silently drops one hands a manifest-first reader a shape the task does
// not have. These fields are short shape-class values, not bodies, so they ride
// manifest VERBATIM — there is no termination_rule_bytes.
func TestRoundMetadataReadableAtEveryDetailLevel(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "per-round metadata")

	const ruleOne = "ROUND-1 FLOOR: pessimistic-direction findings are notes."
	const ruleTwo = "ROUND-2 FLOOR: only valid-input defects reopen the chain."
	const commitOne = "1111111111111111111111111111111111111111"
	const commitTwo = "2222222222222222222222222222222222222222"

	if env := closeRound(t, cs, id, "revise", "round 1", map[string]any{
		"termination_rule": ruleOne, "round_commit": commitOne}); env["ok"] != true {
		t.Fatalf("round 1 close not ok: %v", env)
	}
	if env := closeRound(t, cs, id, "ship", "round 2", map[string]any{
		"termination_rule": ruleTwo, "round_commit": commitTwo}); env["ok"] != true {
		t.Fatalf("round 2 close not ok: %v", env)
	}

	for _, detail := range []string{"manifest", "operative", "full"} {
		rows := rowsOf(t, readWithSections(t, cs, id, detail, "review_decisions"), "review_decisions")
		if len(rows) != 2 {
			t.Fatalf("detail=%s review_decisions = %d rows, want both closed rounds — decisions carry no "+
				"freshness flag and are never filtered", detail, len(rows))
		}
		for i, want := range []struct{ rule, commit string }{{ruleOne, commitOne}, {ruleTwo, commitTwo}} {
			got, present := rows[i]["termination_rule"]
			if !present {
				t.Errorf("detail=%s review_decisions[%d] carries no `termination_rule` (keys: %v). "+
					"The manifest projection is a separate struct AND a separate reader; both halves "+
					"have to gain the column or a manifest-first reader gets a shape the task lacks",
					detail, i, keysOf(rows[i]))
			} else if got != want.rule {
				t.Errorf("detail=%s review_decisions[%d].termination_rule = %v, want %q", detail, i, got, want.rule)
			}
			got, present = rows[i]["round_commit"]
			if !present {
				t.Errorf("detail=%s review_decisions[%d] carries no `round_commit` (keys: %v)",
					detail, i, keysOf(rows[i]))
			} else if got != want.commit {
				t.Errorf("detail=%s review_decisions[%d].round_commit = %v, want %q", detail, i, got, want.commit)
			}
			// Short shape-class values, not bodies: no byte-count twin.
			if _, present := rows[i]["termination_rule_bytes"]; present {
				t.Errorf("detail=%s review_decisions[%d] carries termination_rule_bytes — the rule is a "+
					"short shape field like class/round, returned verbatim at manifest; only `notes` is "+
					"this section's body", detail, i)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// AC4 — the round >= 2 delta guidance
// ---------------------------------------------------------------------------

// deltaHintSetup drives a task to a round-2 scope with `commit` recorded at the
// round-1 close (pass "" to record none), and returns the task id plus the
// cumulative numstat the caller should declare.
func deltaHintSetup(t *testing.T, cs *mcp.ClientSession, subject, commit string) (float64, string) {
	t.Helper()
	id := greenTask(t, cs, subject)
	meta := map[string]any{}
	if commit != "" {
		meta["round_commit"] = commit
	}
	if env := closeRound(t, cs, id, "revise", "round 1 revise", meta); env["ok"] != true {
		t.Fatalf("round 1 close not ok: %v", env)
	}
	return id, "40\t10\tinternal/store/review.go\n30\t5\tinternal/tools/review_close.go"
}

// TestReviewScopeWarnsWhenDeltaOmittedAndCommitStored pins criterion 4's first
// half. A round-2 declaration with a stored commit and no delta_numstat derives
// the roster from the CUMULATIVE lane diff, which only grows — task 139 paid a
// full four-seat roster three times for deltas of ~30-120 lines. The reply says
// so, names the stored hash, and hands over the exact command that produces the
// delta.
//
// A WARNING, not a refusal, and that is a decision rather than an omission:
// neither field may gate anything mechanically; omitting the delta yields the
// WIDER roster, which is the conservative outcome a refusal would be blocking to
// make cheaper; and mago never runs git, so it cannot check that the stored hash
// still resolves — refusing on a hash it cannot validate would strand a lead
// whose only way out is a fabricated paste.
func TestReviewScopeWarnsWhenDeltaOmittedAndCommitStored(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	const commit = "beefcafe0123456789abcdef0123456789abcdef"
	id, cumulative := deltaHintSetup(t, cs, "delta hint", commit)

	scope := scopeAt(t, cs, id, cumulative, nil)
	issues := strList(t, scope, "issues")
	if len(issues) != 1 {
		t.Fatalf("round-2 review_scope with a stored commit and no delta_numstat: issues = %v, want "+
			"exactly one guiding entry", issues)
	}
	entry := issues[0]
	if !strings.Contains(entry, commit) {
		t.Errorf("the guidance does not name the stored hash %q: %q\n"+
			"The hash is the whole point — the lead cannot compose the delta command without it, and "+
			"mago is git-blind so it cannot find the boundary itself", commit, entry)
	}
	for _, want := range []string{
		"delta_numstat",
		"git diff --numstat --no-renames " + commit,
		"git diff --name-status --no-renames " + commit,
	} {
		if !strings.Contains(entry, want) {
			t.Errorf("the guidance does not carry %q: %q — it has to be a command the lead can paste, "+
				"both halves of it", want, entry)
		}
	}
	// It is guidance, not a refusal: the declaration still landed.
	if scope["ok"] != true {
		t.Errorf("review_scope returned ok=false: %v — neither new field may gate anything mechanically, "+
			"and the cumulative-derived roster is the conservative one", scope)
	}
	if scope["class"] != "full" {
		t.Errorf("class = %v, want the cumulative-derived \"full\" — the roster still derives from what "+
			"was declared; the entry only says a cheaper, truer declaration was available", scope["class"])
	}
}

// TestReviewScopeSilentWhenDeltaDeclared pins criterion 4's second half: with
// delta_numstat provided, review_scope behaves exactly as it did before this
// change — the delta narrows the roster and NO entry appears.
//
// "Byte-identical to today" cannot be asserted literally, because the reply
// gains a `termination_rule` key on every call by design. What is asserted is
// the operative equivalent: an empty `issues`, and a class/roster/why identical
// to the same declaration made on a task with no stored commit at all — the
// control that IS today's behaviour.
func TestReviewScopeSilentWhenDeltaDeclared(t *testing.T) {
	t.Parallel()
	delta := map[string]any{
		"delta_numstat":     "3\t1\tinternal/store/review.go",
		"delta_name_status": "M\tinternal/store/review.go",
	}

	cs := newTestClient(t)
	id, cumulative := deltaHintSetup(t, cs, "delta declared", "beefcafe0123456789abcdef0123456789abcdef")
	scope := scopeAt(t, cs, id, cumulative, delta)

	if issues := strList(t, scope, "issues"); len(issues) != 0 {
		t.Errorf("review_scope WITH delta_numstat still emitted %v — the entry exists to ask for the "+
			"delta; once declared there is nothing to ask for", issues)
	}

	// The control: no commit was ever stored, so nothing about this path can
	// have changed. Same declaration, same derivation.
	ctrl := newTestClient(t)
	ctrlID, ctrlCumulative := deltaHintSetup(t, ctrl, "delta declared, no commit", "")
	ctrlScope := scopeAt(t, ctrl, ctrlID, ctrlCumulative, delta)

	for _, key := range []string{"class", "why", "round", "stage_log_id"} {
		if fmt.Sprint(scope[key]) != fmt.Sprint(ctrlScope[key]) {
			t.Errorf("%s diverged from the no-commit control: %v vs %v — a stored round_commit must not "+
				"change the derivation, only the guidance", key, scope[key], ctrlScope[key])
		}
	}
	got := strList(t, scope, "roster")
	if strings.Join(got, ",") != strings.Join(strList(t, ctrlScope, "roster"), ",") {
		t.Errorf("roster diverged from the no-commit control: %v vs %v", got, strList(t, ctrlScope, "roster"))
	}
	if scope["class"] != "small" {
		t.Errorf("class = %v, want \"small\" — the DELTA classifies (1 file, 4 changed lines), not the "+
			"70-line cumulative; without that this test would pass even if the delta were ignored", scope["class"])
	}
}

// ---------------------------------------------------------------------------
// AC5 — round 1, and tasks with no stored commit, are untouched
// ---------------------------------------------------------------------------

// TestRoundOneIsUntouched pins criterion 5. Round 1 has no previous round to
// diff against, so no delta exists to ask for and no entry may appear.
//
// CORRECTED IN ROUND 2 (finding 257). This test used to assert a SECOND case —
// that a round-2 task whose closes recorded no commit also gets silence — and
// that half was wrong: it encoded the defect as a contract. Round 1 has nothing
// to pass (no previous round exists), so a commitless round 2 is the MODAL
// re-round, and silencing it there is exactly the full-panel waste the feature
// exists to remove. The lead is not helpless without a stored hash: deriveScope
// never reads one, so the boundary can come from the lane's own git log and the
// pasted delta narrows the roster regardless. That case now has a POSITIVE
// expectation and lives in TestRoundTwoGetsGuidanceWhenNoCommitWasRecorded; what
// remains here is the case that is still genuinely untouched.
func TestRoundOneIsUntouched(t *testing.T) {
	t.Parallel()
	// Round 1: no closes at all, so nothing could have been stored.
	cs := newTestClient(t)
	id := greenTask(t, cs, "round one untouched")
	scope := scopeAt(t, cs, id, "40\t10\tinternal/store/review.go\n30\t5\tinternal/tools/review_close.go", nil)
	if issues := strList(t, scope, "issues"); len(issues) != 0 {
		t.Errorf("ROUND 1 review_scope emitted %v — round 1 has no previous round, so there is no delta "+
			"to declare and nothing to guide toward", issues)
	}
	if got := num(t, scope, "round"); got != 1 {
		t.Fatalf("round = %v, want 1 — the fixture must actually be in round 1 or this test is vacuous", got)
	}
	// "Untouched" is about the WARNING, not about the rule echo: the rule rides
	// every declaration, round 1 included, so a consolidator on the very first
	// round already has a floor. Asserted here so this criterion's test cannot
	// pass merely because the feature does not exist yet — the absence of an
	// entry is true of today's server too.
	if ruleOf(t, scope, "round-1 review_scope") == "" {
		t.Errorf("the round-1 declaration carries an empty termination_rule — round 1 is untouched by the " +
			"DELTA guidance, not excluded from the rule echo")
	}

}

// ---------------------------------------------------------------------------
// AC6 — neither field gates anything
// ---------------------------------------------------------------------------

// TestRoundMetadataGatesNothing pins criterion 6. Both fields are CONTEXT, like
// findings: no gate consults them, so a close that carries both and a close that
// carries neither must succeed identically, and no refusal path may mention or
// depend on them.
func TestRoundMetadataGatesNothing(t *testing.T) {
	t.Parallel()
	with := newTestClient(t)
	withID := greenTask(t, with, "close with metadata")
	withEnv := closeRound(t, with, withID, "ship", "unanimous", map[string]any{
		"termination_rule": "FLOOR: latent notes only from here.",
		"round_commit":     "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f",
	})

	without := newTestClient(t)
	withoutID := greenTask(t, without, "close without metadata")
	withoutEnv := closeRound(t, without, withoutID, "ship", "unanimous", nil)

	if withEnv["ok"] != true || withoutEnv["ok"] != true {
		t.Fatalf("a close must succeed with the fields and without them.\n  with:    %v\n  without: %v",
			withEnv, withoutEnv)
	}
	for _, key := range []string{"round", "decision", "proposal"} {
		if fmt.Sprint(withEnv[key]) != fmt.Sprint(withoutEnv[key]) {
			t.Errorf("%s diverged between the two closes: %v vs %v — the fields are recorded, never "+
				"consulted, so they cannot change the outcome", key, withEnv[key], withoutEnv[key])
		}
	}
	if len(strList(t, withEnv, "issues")) != 0 {
		t.Errorf("the close carrying both fields reported %v — recording context is not an anomaly",
			strList(t, withEnv, "issues"))
	}
	// The reply echoes what was recorded and nothing more, so a present key is a
	// declaration and an absent key an omission.
	if got, _ := withEnv["termination_rule"].(string); got != "FLOOR: latent notes only from here." {
		t.Errorf("the close reply echoed termination_rule = %v, want the recorded value — the round trip "+
			"is confirmable at the call the lead already makes", withEnv["termination_rule"])
	}
	if _, present := withoutEnv["round_commit"]; present {
		t.Errorf("the close that recorded NOTHING still carries round_commit = %v — an absent key is how "+
			"the reply says 'not recorded'", withoutEnv["round_commit"])
	}

	// And no refusal path consults them: an incomplete round refuses for the
	// reason it always did, with both fields passed.
	inc := newTestClient(t)
	incID := greenTask(t, inc, "incomplete round with metadata")
	callEnvelope(t, inc, "review_report", map[string]any{
		"task_id": incID, "checker": "security", "verdict": "pass", "report": "only seat to report"})
	env := callEnvelope(t, inc, "review_close", map[string]any{
		"task_id": incID, "decision": "ship", "notes": "",
		"termination_rule": "FLOOR", "round_commit": "abc1234",
	})
	if env["ok"] != false || env["reason"] != "incomplete-review" {
		t.Fatalf("an incomplete round closed with both fields set: want the unchanged incomplete-review "+
			"refusal, got %v", env)
	}
}

// ---------------------------------------------------------------------------
// the screens: safeRef on round_commit, and the size caps
// ---------------------------------------------------------------------------

// TestRoundCommitRefusesUnsafeRef pins a screen the brief does NOT ask for and
// the design added: the stored hash is interpolated into a
// `git diff --numstat --no-renames <hash>` command that a HUMAN pastes into a
// shell. mago never runs it — but a value like `--force` reads as a git FLAG at
// the command's ref position, which is argv-level and survives quoting, and a
// value carrying `$(...)` or `;` is a shell injection into the lead's terminal.
// This is the same class store.safeBranch and tools.safeRef already refuse for,
// and the same alphabet.
//
// It also pins that the screen runs BEFORE the write: after a refusal the round
// is still open and closeable, which is only true if nothing was stamped.
func TestRoundCommitRefusesUnsafeRef(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		"--force",                // reads as a git flag at the ref position
		"-b",                     // same, short form
		"$(rm -rf /)",            // command substitution in the pasted line
		"abc; id",                // statement separator
		"abc`id`",                // backtick substitution
		"head~1 --output=/tmp/x", // an argument smuggled past the ref
		"deadbeef\nrm -rf /",     // newline splits the pasted command
	} {
		cs := newTestClient(t)
		id := greenTask(t, cs, "unsafe ref")
		for _, c := range store.ValidCheckers {
			callEnvelope(t, cs, "review_report", map[string]any{
				"task_id": id, "checker": c, "verdict": "pass", "report": "report from " + c})
		}
		callEnvelope(t, cs, "review_consolidate", map[string]any{
			"task_id": id, "proposal": "revise", "report": "consolidated"})

		env := callEnvelope(t, cs, "review_close", map[string]any{
			"task_id": id, "decision": "revise", "notes": "round 1", "round_commit": bad})
		if env["ok"] != false || env["reason"] != "invalid-argument" {
			t.Errorf("round_commit=%q was ACCEPTED (%v). It is echoed back inside a git command the lead "+
				"pastes into a shell; a leading '-' reads as a flag at the ref position even quoted "+
				"(store.safeBranch and tools.safeRef refuse exactly this), and a shell metacharacter is "+
				"injection into the lead's terminal", bad, env)
			continue
		}
		if next, _ := env["next"].(string); !strings.Contains(next, "round_commit") {
			t.Errorf("round_commit=%q refusal does not name the offending parameter: next = %q", bad, next)
		}

		// Screened BEFORE the write: the round is untouched and still closes.
		good := callEnvelope(t, cs, "review_close", map[string]any{
			"task_id": id, "decision": "revise", "notes": "round 1", "round_commit": "abc1234"})
		if good["ok"] != true {
			t.Errorf("after the round_commit=%q refusal the round could not be closed: %v — the screen "+
				"must run before any write, or a refusal leaves a round that can never record its "+
				"metadata", bad, good)
		}
	}

	// The legitimate shapes the alphabet must keep accepting. Git's RELATIVE
	// revision syntax (HEAD~1, HEAD^) is deliberately NOT among them: '~' and '^'
	// fall outside tools.safeRef, and widening that alphabet to admit them would
	// loosen the screen store.safeBranch shares — '~' is tilde expansion at the
	// start of a shell word and '^' is a metacharacter in several shells. No loss
	// here: a round_commit is a SNAPSHOT the lead has just made, so an absolute
	// hash is exactly what the field asks for.
	for _, ok := range []string{
		"a1b2c3d", // short sha
		"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", // full sha
		"mago/148-review-close-round",
		"v1.2.3",
	} {
		cs := newTestClient(t)
		id := greenTask(t, cs, "safe ref")
		if env := closeRound(t, cs, id, "revise", "round 1", map[string]any{
			"round_commit": ok}); env["ok"] != true {
			t.Errorf("round_commit=%q was refused: %v — it is inside the ref-safe alphabet "+
				"(^[A-Za-z0-9][A-Za-z0-9._/-]*$) that tools.safeRef already accepts", ok, env)
		}
	}
}

// TestRoundMetadataSizeCaps pins both caps and the no-echo rule.
//
// The caps are much tighter than the 64 KB free-text ceiling every other body
// gets, for a reason specific to these two: they are echoed into review_scope's
// AND task_read's replies on EVERY later call, against a 32 KiB reply ceiling. A
// severity floor is a sentence or two (task 139's real one is ~180 bytes) and a
// commit hash is 40 — the dispatch label's 200-byte cap is the precedent for
// "this is a caption, not a report".
//
// The refusal must NOT echo the rejected rule: a refusal exists to name the
// legal bound, the caller already holds its own copy, and echoing an oversized
// value back is how a 70 KB argument became a 71,841-byte reply.
func TestRoundMetadataSizeCaps(t *testing.T) {
	t.Parallel()
	// 2048 = maxTerminationRuleBytes. 8 bytes per token, so the counts are exact.
	const atCap = 2048
	token := "RULEBODY"
	fits := strings.Repeat(token, atCap/len(token))
	over := fits + "x"

	cs := newTestClient(t)
	id := greenTask(t, cs, "rule at the cap")
	if env := closeRound(t, cs, id, "revise", "round 1", map[string]any{
		"termination_rule": fits}); env["ok"] != true {
		t.Fatalf("a %d-byte termination_rule was refused at the cap: %v", len(fits), env)
	}

	over1 := newTestClient(t)
	overID := greenTask(t, over1, "rule over the cap")
	for _, c := range store.ValidCheckers {
		callEnvelope(t, over1, "review_report", map[string]any{
			"task_id": overID, "checker": c, "verdict": "pass", "report": "report from " + c})
	}
	callEnvelope(t, over1, "review_consolidate", map[string]any{
		"task_id": overID, "proposal": "revise", "report": "consolidated"})
	isErr, text := callResult(t, over1, "review_close", map[string]any{
		"task_id": overID, "decision": "revise", "notes": "round 1", "termination_rule": over})
	if !isErr && !strings.Contains(text, `"ok": false`) {
		t.Errorf("a %d-byte termination_rule was ACCEPTED — it is echoed by review_scope and task_read "+
			"on every later call, against a 32 KiB reply ceiling", len(over))
	}
	if strings.Contains(text, token) {
		t.Errorf("the over-cap refusal ECHOES the rejected rule (it contains %q, %d bytes of reply). "+
			"A refusal names the legal bound; the caller already holds its own copy, and echoing an "+
			"oversized value is how a 70 KB argument became a 71,841-byte reply", token, len(text))
	}

	// 200 = maxRoundCommitBytes, the dispatch-handle cap. Ref-safe on both
	// sides, so length is the only thing under test.
	commitFits := strings.Repeat("a", 200)
	commitOver := strings.Repeat("a", 201)

	okc := newTestClient(t)
	okcID := greenTask(t, okc, "commit at the cap")
	if env := closeRound(t, okc, okcID, "revise", "round 1", map[string]any{
		"round_commit": commitFits}); env["ok"] != true {
		t.Fatalf("a 200-byte round_commit was refused at the cap: %v", env)
	}

	overc := newTestClient(t)
	overcID := greenTask(t, overc, "commit over the cap")
	for _, c := range store.ValidCheckers {
		callEnvelope(t, overc, "review_report", map[string]any{
			"task_id": overcID, "checker": c, "verdict": "pass", "report": "report from " + c})
	}
	callEnvelope(t, overc, "review_consolidate", map[string]any{
		"task_id": overcID, "proposal": "revise", "report": "consolidated"})
	env := callEnvelope(t, overc, "review_close", map[string]any{
		"task_id": overcID, "decision": "revise", "notes": "round 1", "round_commit": commitOver})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Errorf("a 201-byte round_commit was accepted: %v — it is an opaque token mago never parses, "+
			"capped the way the dispatch handle is", env)
	}
}

// ---------------------------------------------------------------------------
// discoverability
// ---------------------------------------------------------------------------

// TestReviewCloseAdvertisesRoundMetadata pins that the two fields are reachable
// at all. The advertised schema and the tool description are the ONLY
// documentation an agent ever sees: a parameter that exists but is not declared
// is refused as an unknown property (the inferred schemas disallow those), and
// one that is declared but undocumented is never passed.
func TestReviewCloseAdvertisesRoundMetadata(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	byName := advertised(t, cs)

	closeTool, ok := byName["review_close"]
	if !ok {
		t.Fatalf("review_close is not advertised")
	}
	schema := toolSchema(t, closeTool)
	props, _ := schema["properties"].(map[string]any)
	for _, p := range []string{"termination_rule", "round_commit"} {
		if _, declared := props[p]; !declared {
			t.Fatalf("review_close declares no %q (properties: %v). The inferred schema disallows unknown "+
				"properties, so an undeclared field is refused before the handler runs", p, keysOf(props))
		}
	}
	if desc := propDescription(t, schema, "termination_rule"); !strings.Contains(desc, "review_scope") {
		t.Errorf("termination_rule's description does not say where it is read back (%q) — a field whose "+
			"consumer is unnamed is a field nobody passes", desc)
	}
	if desc := propDescription(t, schema, "round_commit"); !strings.Contains(desc, "commit") {
		t.Errorf("round_commit's description does not say the lead must commit first (%q) — mago never "+
			"runs git, so creating the boundary is the caller's job", desc)
	}
	for _, want := range []string{"termination_rule", "round_commit"} {
		if !strings.Contains(closeTool.Description, want) {
			t.Errorf("the review_close description does not mention %q: %q", want, closeTool.Description)
		}
	}

	// review_scope's reply is where the rule is read back, and its description
	// is the only place that says so.
	scope, ok := byName["review_scope"]
	if !ok {
		t.Fatalf("review_scope is not advertised")
	}
	if !strings.Contains(scope.Description, "termination_rule") {
		t.Errorf("the review_scope description does not mention termination_rule: %q", scope.Description)
	}
}

// TestTaskReadAnchorsRoundMetadata pins the task_read side of the surface: both
// values ride the envelope as anchors — like required_roster and shipped_at_head
// — so a reader sees them whatever `sections` asked for, and the description
// enumerates them the way it enumerates the other six.
func TestTaskReadAnchorsRoundMetadata(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "task_read anchors")

	// Nothing recorded yet: the rule anchor defaults, the commit anchor is
	// present and empty.
	env := readWithSections(t, cs, id, "operative", "stage_log")
	if r := ruleOf(t, env, "task_read(sections=[stage_log])"); r == "" {
		t.Errorf("termination_rule anchor is empty on a task with no rule recorded — unset resolves to " +
			"the default, and the anchor rides every reply whatever sections asked for")
	}
	if c := commitOf(t, env, "task_read(sections=[stage_log])"); c != "" {
		t.Errorf("round_commit anchor = %q on a task that never recorded one, want \"\"", c)
	}

	read, ok := advertised(t, cs)["task_read"]
	if !ok {
		t.Fatalf("task_read is not advertised")
	}
	for _, want := range []string{"termination_rule", "round_commit"} {
		if !strings.Contains(read.Description, want) {
			t.Errorf("the task_read description does not name the %q anchor: %q\n"+
				"It enumerates stage_head, round, operative_round, required_roster, shipped_at_head and "+
				"findings_open for the same reason — the description is the only documentation there is",
				want, read.Description)
		}
	}
}
