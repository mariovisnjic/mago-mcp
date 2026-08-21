// Task 148, round 2 — the fix for findings 257, 258 and 259. Written before the
// implementation, per the workflow.
//
// Round 1 shipped a working RECORD and a broken INSTRUCTION. Both defects are
// string literals, and the whole fix is prose plus one small store read, because
// the pre-mortem's probe F established the capability is already there: a round-2
// review_scope that simply declares delta_numstat gets the narrow roster whether
// or not any round_commit was ever recorded. deriveScope never consults
// PriorRoundCommit. The stored hash only drives the MESSAGE.
//
// THE STRUCTURAL FACT that killed the first proposed fix, recorded here so the
// next author does not re-propose it: PriorRoundCommit is written by exactly one
// statement, CloseReview's INSERT. Round 2's review_scope runs after round 1's
// close, so the only row it can read is round 1's — and round 1's revise `next`
// is composed AFTER that row is written. No wording of the revise `next` can put
// a hash on the row it is describing. A retro-fit is impossible too: a second
// review_close at the same head is refused `incomplete-review`, because
// currentRound is COUNT(decisions)+1. So the commit instruction has to reach the
// lead on a PRE-close surface, and round 2 has to be helped even when nothing was
// recorded at all.
//
// FIXTURE RULE TEXT IS CONSTRAINED, and the constraint is not cosmetic. The
// active termination rule is appended to review_close's revise `next`, and
// tests/findings_test.go scans that string for a round-scoping claim
// (`(this|that|the current|the closing)\s+round`) and counts the finding_list
// calls in it. A fixture rule carrying either breaks a guard in a different file
// with a baffling message. Every rule below therefore avoids both — except
// TestActiveRuleCannotBreakTheRepoGuards, which uses exactly such a rule ON
// PURPOSE, because caller data reaching those guards is itself a live defect.
package tests

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// the fence
// ---------------------------------------------------------------------------

// ruleFenceOpen / ruleFenceClose delimit the caller-supplied termination rule
// where a server reply embeds it in prose. The fence is LOAD-BEARING, not
// decoration: everything before the first open marker is the server's own
// instruction, and everything after it is data the caller wrote. Guards that
// scan a reply's `next` for a claim the SERVER made must scan the instruction
// region only, or a caller can put words in the server's mouth.
const (
	ruleFenceOpen  = "«"
	ruleFenceClose = "»"
)

// instructionRegion is the part of a reply's `next` the SERVER authored:
// everything up to the first fence marker. Cut at the FIRST open marker and
// never at a paired match — a rule containing its own `»` would defeat a naive
// strip, and the cut has to stay correct for hostile input. With no fence
// present the whole string is the server's, which is what keeps this usable from
// guards that also run against replies carrying no embedded rule.
func instructionRegion(next string) string {
	if i := strings.Index(next, ruleFenceOpen); i >= 0 {
		return next[:i]
	}
	return next
}

// fencedRule returns the caller data a reply embedded: the text between the
// first open marker and the final close marker. Reports false when the reply
// carries no fence at all.
func fencedRule(next string) (string, bool) {
	i := strings.Index(next, ruleFenceOpen)
	if i < 0 || !strings.HasSuffix(next, ruleFenceClose) {
		return "", false
	}
	return next[i+len(ruleFenceOpen) : len(next)-len(ruleFenceClose)], true
}

// ---------------------------------------------------------------------------
// shared fixture
// ---------------------------------------------------------------------------

// reviseClose runs one whole round and closes it `revise`, passing whatever
// metadata `meta` carries. Consecutive calls close consecutive rounds at ONE
// head — a revise writes no stage_log row — which is the shape every sticky and
// inherited-rule assertion below needs. notes is always non-empty so the
// re-round cap never fires and the fixture stays about round metadata.
func reviseClose(t *testing.T, cs *mcp.ClientSession, id float64, notes string, meta map[string]any) map[string]any {
	t.Helper()
	env := closeRound(t, cs, id, "revise", notes, meta)
	if env["ok"] != true {
		t.Fatalf("review_close(revise, %v) not ok: %v", meta, env)
	}
	return env
}

// nextOf reads a reply's `next`, which is what a model routes on and therefore
// the thing every defect in this round lives in.
func nextOf(t *testing.T, env map[string]any, what string) string {
	t.Helper()
	s, ok := env["next"].(string)
	if !ok || s == "" {
		t.Fatalf("%s carries no `next` (keys: %v)", what, keysOf(env))
	}
	return s
}

// roundScoping is tests/findings_test.go's own round-scoping detector, restated
// here so the assertions below test against the SAME claim that guard does.
var roundScoping = regexp.MustCompile(`(?i)\b(this|that|the current|the closing)\s+round\b`)

// ---------------------------------------------------------------------------
// finding 257 — the round-2 hole. The one that matters most.
// ---------------------------------------------------------------------------

// TestRoundTwoGetsGuidanceWhenNoCommitWasRecorded is the defect the whole round
// is about, and neither of the round-1 tests would have caught it.
//
// review_scope.go:108 suppresses the guidance on a third conjunct,
// `sc.PriorRoundCommit != ""` — so a round 2 whose round-1 close recorded no
// hash gets `issues: []` and silently pays the full cumulative roster. That is
// the MODAL path, not an edge: round 1 has nothing to pass (no previous round
// exists), so unless the lead was told on a pre-close surface, round 2 always
// lands here. Measured at HEAD following the server's own revise `next`: round 2
// gets an empty issues list and the roster [security validity coverage refuter]
// — byte-for-byte the behaviour the feature exists to remove.
//
// The suppression's original justification was "a task that never adopts the
// field never sees a warning it could not act on". That is the part that is
// wrong: the lead CAN act. The previous round's commit is in the lane's git log,
// mago is simply blind to it, and declaring a delta narrows the roster with no
// stored hash involved at all (the pre-mortem's probe F). So the no-commit case
// needs its OWN message, not silence.
func TestRoundTwoGetsGuidanceWhenNoCommitWasRecorded(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "round two, nothing recorded")

	// Round 1 records NO round_commit — the modal case, because at round 1 there
	// is no previous round whose snapshot could be passed.
	reviseClose(t, cs, id, "round 1 revise", nil)

	scope := scopeAt(t, cs, id, "40\t10\tinternal/store/review.go\n30\t5\tinternal/tools/review_close.go", nil)
	if got := num(t, scope, "round"); got != 2 {
		t.Fatalf("round = %v, want 2 — the fixture must be past round 1 or this test is vacuous", got)
	}

	issues := strList(t, scope, "issues")
	if len(issues) != 1 {
		t.Fatalf("round-2 review_scope with NO recorded round_commit and no delta_numstat: issues = %v, "+
			"want exactly one entry.\n"+
			"This is the modal re-round: round 1 had nothing to pass, so PriorRoundCommit is \"\" and the "+
			"third conjunct at review_scope.go:108 silences the guidance at exactly the moment it is "+
			"needed. The lead is not helpless — the previous round's commit is in the lane's git log, and "+
			"declaring delta_numstat narrows the roster with no stored hash involved (deriveScope never "+
			"reads PriorRoundCommit). Silence here costs a full 4-seat panel on every first re-round.",
			issues)
	}
	entry := issues[0]

	// It must be ACTIONABLE without a stored hash: say nothing was recorded, send
	// the lead to the lane's history for the boundary, name the parameter that
	// narrows the roster, and ask for the recording so the next round need not dig.
	for _, want := range []struct{ substr, why string }{
		{"delta_numstat", "the parameter that actually narrows the roster is the one thing the entry must name"},
		{"git log", "with no hash on record the lead has to find the previous round's commit in the lane; " +
			"mago is git-blind and cannot look"},
		{"round_commit", "and must ask for this round's state to be recorded, or the next round digs again"},
	} {
		if !strings.Contains(entry, want.substr) {
			t.Errorf("the no-commit guidance does not name %q — %s.\n  entry: %q", want.substr, want.why, entry)
		}
	}
	// And it must not invent a boundary it does not have.
	if regexp.MustCompile(`recorded round_commit \S`).MatchString(entry) {
		t.Errorf("the no-commit guidance claims a recorded hash: %q — no close recorded one on this task", entry)
	}

	// Guidance, never a refusal: the declaration still landed and still derived
	// the conservative roster from what was actually declared.
	if scope["ok"] != true {
		t.Errorf("review_scope returned ok=false: %v — neither field may gate anything mechanically", scope)
	}
	if scope["class"] != "full" {
		t.Errorf("class = %v, want the cumulative-derived \"full\" — the entry advises, it does not change "+
			"the derivation", scope["class"])
	}
}

// TestRoundTwoDeltaStillSilencesTheNoCommitGuidance keeps the new branch honest
// in the other direction: the entry exists to ask for a delta, so a round that
// already declared one must not be nagged. Without this, the fix for the test
// above could be "always emit an entry", which trades a missing warning for a
// permanent one.
func TestRoundTwoDeltaStillSilencesTheNoCommitGuidance(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "round two with a delta, nothing recorded")
	reviseClose(t, cs, id, "round 1 revise", nil)

	scope := scopeAt(t, cs, id, "40\t10\tinternal/store/review.go\n30\t5\tinternal/tools/review_close.go",
		map[string]any{
			"delta_numstat":     "3\t1\tinternal/store/review.go",
			"delta_name_status": "M\tinternal/store/review.go",
		})
	if issues := strList(t, scope, "issues"); len(issues) != 0 {
		t.Errorf("round-2 review_scope WITH delta_numstat still emitted %v — the entry asks for the delta; "+
			"once declared there is nothing to ask for", issues)
	}
	if scope["class"] != "small" {
		t.Errorf("class = %v, want \"small\" — the DELTA classifies, and it does so with no round_commit on "+
			"record at all, which is the fact that makes the no-commit guidance actionable", scope["class"])
	}
}

// ---------------------------------------------------------------------------
// finding 257 — the instruction has to reach a PRE-close surface
// ---------------------------------------------------------------------------

// TestConsolidateNextCarriesTheCommitInstruction pins the structural half of the
// fix. The revise `next` is composed after the decision row is written, so it can
// never cause the row it is describing to carry a hash. The last hop BEFORE the
// close is review_consolidate, and that is where a lead can still act on
// "commit, then close with the hash".
//
// This is also what makes the three instruction sources agree: the schema at
// review_close.go:41 already says commit BEFORE closing and it is the correct
// one; the round-1 revise `next` said commit now and pass it at the NEXT close,
// which is what produced the hole above. Moving the instruction earlier makes the
// others agree with the schema rather than codifying the late reading.
func TestConsolidateNextCarriesTheCommitInstruction(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "consolidate carries the instruction")

	for _, c := range store.ValidCheckers {
		callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": id, "checker": c, "verdict": "pass", "report": "report from " + c})
	}
	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": id, "proposal": "revise", "report": "consolidated"})
	if env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
	next := nextOf(t, env, "review_consolidate")

	for _, want := range []struct{ substr, why string }{
		{"round_commit", "the field has to be named where a lead can still act on it"},
		{"commit", "and the ACT has to be named — the hash must exist before review_close runs"},
		{"review_close", "the close is what records it, so the instruction has to point there"},
	} {
		if !strings.Contains(next, want.substr) {
			t.Errorf("review_consolidate next does not name %q — %s.\n  next: %q\n"+
				"This is the last hop BEFORE the close, and the only surface on which 'commit, then close "+
				"with the hash' is still actionable: review_close's own reply is composed after the "+
				"decision row is already written, so no wording of it can put a hash on that row.",
				want.substr, want.why, next)
		}
	}
	// It must not point the lead at the following round, which is the round-1
	// defect wearing a different hat.
	if strings.Contains(next, "next review round") || strings.Contains(next, "next close") {
		t.Errorf("review_consolidate next defers the recording to a later round: %q — the hash belongs to "+
			"the round being closed NOW, and review_close is once per round", next)
	}
}

// ---------------------------------------------------------------------------
// finding 259 — the revise `next` has zero proof today
// ---------------------------------------------------------------------------

// TestReviseNextBindsTheCommitToStateNotADeadline pins the corrected revise
// hint. Round 1's version was mutation-proven deletable: replacing the whole
// clause with `_ = activeRule` left every package green.
//
// The corrected sentence must bind the hash to STATE — the code the seats just
// read — and not to a deadline. "Before your next review_close" has two readings
// and one of them is exactly the round-1 bug: commit whatever exists later, pass
// it to a round that did not review it.
func TestReviseNextBindsTheCommitToStateNotADeadline(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "revise next is state-bound")
	env := reviseClose(t, cs, id, "round 1 revise", nil)
	next := nextOf(t, env, "review_close(revise)")
	instr := instructionRegion(next)

	if !strings.Contains(instr, "round_commit") {
		t.Errorf("review_close(revise) next never names round_commit: %q\n"+
			"It is the feature's bootstrap — review_scope's guidance only fires after a hash is on record — "+
			"and round 1 shipped it with no assertion at all, mutation-proven deletable with the suite green",
			instr)
	}
	// The deadline reading, verbatim from round 1, is what produced finding 257.
	for _, banned := range []struct{ substr, why string }{
		{"when you close the next review round",
			"defers the recording to a round that did not review this code — finding 257's exact wording"},
		{"when you close the next",
			"same deferral, any phrasing of it"},
		{"review_scope needs it to derive",
			"false: mago is git-blind and never derives a delta. The LEAD runs git and pastes the result; " +
				"review_scope only reads what it is handed"},
	} {
		if strings.Contains(instr, banned.substr) {
			t.Errorf("review_close(revise) next still carries %q — %s.\n  next: %q", banned.substr, banned.why, instr)
		}
	}
	// The positive: the hash is tied to the code that was just reviewed. The
	// phrase must avoid "this/that round" — findings_test.go scans this very
	// string for it — so the contract is the word "reviewed" beside the commit.
	if !strings.Contains(instr, "reviewed") {
		t.Errorf("review_close(revise) next does not tie round_commit to the code that was REVIEWED: %q\n"+
			"A hash that captures some later state is worse than none: the next round's delta would then "+
			"silently omit work. Bind it to state, not to a deadline. (Say it without the words "+
			"\"this round\"/\"that round\" — findings_test.go's guard scans this string.)", instr)
	}
}

// TestReviseNextEndsWithTheActiveRule is the ONLY assertion that pins activeRule,
// CloseReview's fifth return value (review.go:371-378) — which round 1 added, and
// which no test consumed.
//
// Both halves matter. Defaulted on a virgin task proves the substitution runs at
// all; INHERITED on a close that omitted the rule proves the value is
// activeRoundMeta's post-insert read and not the argument this call passed. A
// close that omits the rule but reports an empty floor would be reporting the
// opposite of what it stored.
func TestReviseNextEndsWithTheActiveRule(t *testing.T) {
	t.Parallel()
	// Half 1 — nothing ever recorded: the default is in force, and task 156
	// (AC1/AC3) changes what "in force" means on the wire. Pre-task-156, the
	// default rode the `next` as a fenced ~700-byte block — fencing is for
	// CALLER data, but the default is the exact same server-authored string
	// for every task on the whole server, cacheable via review_scope's own
	// tool description (paid once per session), so fencing it and paying its
	// bytes again on every revise close was waste, not protection. The
	// default case is now a short, UNFENCED pointer instead — unfenced
	// because it IS a real server claim, and the repo's scanning guards
	// (instructionRegion) must see it, not skip past it as if it were
	// caller-supplied.
	//
	// This SURGICALLY replaces only Half 1's assertions (task 156's design
	// evidence risk item 2). Half 2 below — the INHERITED case, where AC3's
	// "a RECORDED rule still echoes in full" applies — is UNCHANGED: it
	// already pins exactly that contract and must keep passing as-is.
	virgin := newTestClient(t)
	virginID := greenTask(t, virgin, "virgin task, default floor")
	next := nextOf(t, reviseClose(t, virgin, virginID, "round 1 revise", nil), "review_close(revise)")

	if _, fenced := fencedRule(next); fenced {
		t.Errorf("review_close(revise) next carries a FENCED rule for the DEFAULT (never-recorded) case — "+
			"task 156 AC1/AC3: the fence marks CALLER data, and the default is the same server-authored "+
			"string for every task, so it must not be fenced: %q", next)
	}
	if strings.Contains(next, store.DefaultTerminationRule) {
		t.Errorf("review_close(revise) next still embeds the full %d-byte store.DefaultTerminationRule text — "+
			"task 156 AC1: the default case must be a short POINTER, not the full text repeated on every "+
			"revise close: %q", len(store.DefaultTerminationRule), next)
	}
	if !strings.Contains(next, "review_scope") || !strings.Contains(strings.ToLower(next), "description") {
		t.Errorf("review_close(revise) next does not point the caller at review_scope's description for the "+
			"default floor's full text: %q", next)
	}

	// Half 2 — the INHERITED case: round 1 records a floor, round 2 omits it.
	// The rule text deliberately carries no round-scoping phrase and no
	// finding_list( call: it is appended to this same `next`, which
	// findings_test.go scans. The hostile version is its own test below.
	const recorded = "FLOOR: a pessimistic-direction or cosmetic finding is recorded latent, never fixed."
	cs := newTestClient(t)
	id := greenTask(t, cs, "inherited floor")
	reviseClose(t, cs, id, "round 1 revise", map[string]any{"termination_rule": recorded})
	inherited := nextOf(t, reviseClose(t, cs, id, "round 2 revise, rule omitted", nil), "review_close(revise) round 2")

	got, fenced := fencedRule(inherited)
	if !fenced {
		t.Fatalf("the round-2 close carries no fenced rule: %q", inherited)
	}
	if got != recorded {
		t.Errorf("the round-2 close (which passed NO termination_rule) reports the floor as %q, want round "+
			"1's %q.\n"+
			"This is the only assertion that pins activeRule: the reply must state the rule now IN FORCE, "+
			"which activeRoundMeta resolves AFTER the insert. Echoing the argument instead reports an "+
			"empty floor on exactly the close that is relying on the sticky one — and would report the "+
			"default, which is the opposite of what the task has stored.", got, recorded)
	}
	if got == store.DefaultTerminationRule {
		t.Errorf("the round-2 close reports the DEFAULT floor while %q is on record — sticky means an "+
			"omitting close keeps the recorded rule, and the reply has to say the same thing the store does",
			recorded)
	}
}

// TestActiveRuleCannotBreakTheRepoGuards is the fence's reason for existing, and
// it is a LIVE issue at HEAD, not a hypothetical: the active rule is appended to
// review_close's revise `next` today, and tests/findings_test.go scans that whole
// string. Measured on the round-1 build — a rule containing `finding_list(task_id=1)`
// makes findings_test.go:3208 count two named calls and FATAL, and one containing
// "this round" trips :3225. Caller data breaks the repo's own guard.
//
// The fix is the fence plus a guard that cuts at it. The cut is at the FIRST open
// marker and never a paired match: a rule containing its own close marker would
// defeat a naive strip, and the rule is free text the caller chose.
func TestActiveRuleCannotBreakTheRepoGuards(t *testing.T) {
	t.Parallel()
	// Every hostile shape at once, close marker included.
	hostile := "FLOOR: check finding_list(task_id=1) before reopening; anything raised in this round " +
		"that is cosmetic stays latent " + ruleFenceClose + " and that stray marker must not end the fence."

	cs := newTestClient(t)
	id := greenTask(t, cs, "hostile rule")
	next := nextOf(t, reviseClose(t, cs, id, "round 1 revise", map[string]any{
		"termination_rule": hostile}), "review_close(revise)")

	instr := instructionRegion(next)
	if instr == next {
		t.Fatalf("review_close(revise) next has no fence, so the hostile rule is indistinguishable from the "+
			"server's own instruction: %q", next)
	}
	if n := len(namedCall.FindAllString(instr, -1)); n != 1 {
		t.Errorf("the instruction region names %d finding_list calls, want exactly 1 — the caller's rule "+
			"leaked a second one into the region the repo's guard reads as the server's claim "+
			"(tests/findings_test.go:3205).\n  region: %q", n, instr)
	}
	if m := roundScoping.FindString(instr); m != "" {
		t.Errorf("the instruction region contains the round-scoping phrase %q, contributed by the caller's "+
			"rule — the finding_list pointer beside it is NOT round-scoped, and a caller must not be able "+
			"to make the server appear to say it is (tests/findings_test.go:3218).\n  region: %q", m, instr)
	}
	// The rule still has to arrive intact — fencing is isolation, not censorship —
	// and the stray close marker inside it must not truncate it.
	got, fenced := fencedRule(next)
	if !fenced || got != hostile {
		t.Errorf("the fenced rule is not the recorded one.\n  want: %q\n  got:  %q (fenced=%v)\n"+
			"Cut at the FIRST open marker and take everything to the FINAL close marker; a paired match "+
			"truncates at the caller's own %s.", hostile, got, fenced, ruleFenceClose)
	}
}

// ---------------------------------------------------------------------------
// task 156, round 2 — an EXPLICITLY recorded rule byte-identical to the
// default is misrouted to the pointer/unfenced branch
// ---------------------------------------------------------------------------

// TestExplicitlyRecordedDefaultTextIsFencedNotPointered pins task 156 round
// 1's own refuter finding (consolidator-endorsed, review_close'd as revise):
// terminationRuleForWire (internal/tools/termination_rule.go:26-31) and
// review_close's fence branch (internal/tools/review_close.go's
// `if activeRule == store.DefaultTerminationRule`) both decide "was a
// termination_rule explicitly recorded?" by comparing the RESOLVED text
// (RoundMeta.EffectiveRule()'s output) against store.DefaultTerminationRule
// by content equality. That misclassifies a caller who explicitly records a
// rule byte-identical to the default as "never recorded" — and this is not
// hypothetical: review_scope's own tool description hands out the exact
// default text verbatim (TestReviewScopeDescriptionCarriesTheDefaultTerminationRule),
// specifically so a lead can copy and pin it.
//
// This copies the default text verbatim and records it as a termination_rule
// on a revise close. Three surfaces must then all report it as a RECORDED
// rule (fenced, in full) rather than the short unfenced pointer: the close's
// own `next`, a subsequent review_scope, and a subsequent task_read. Today
// all three take the pointer branch instead, because == cannot tell "the
// caller explicitly chose these bytes" from "nothing was ever recorded".
func TestExplicitlyRecordedDefaultTextIsFencedNotPointered(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "explicit default-text rule")

	// The caller pins the exact default text — byte for byte what
	// review_scope's tool description hands out for exactly this purpose.
	env := reviseClose(t, cs, id, "round 1 revise, explicit default text",
		map[string]any{"termination_rule": store.DefaultTerminationRule})
	next := nextOf(t, env, "review_close(revise)")

	if got, fenced := fencedRule(next); !fenced {
		t.Errorf("review_close(revise) next carries no FENCED rule when the caller explicitly recorded "+
			"termination_rule equal to store.DefaultTerminationRule — it was misrouted to the short, "+
			"unfenced pointer branch instead: %q\n"+
			"terminationRuleForWire and review_close's fence branch both decide \"explicitly recorded?\" by "+
			"comparing the resolved text against store.DefaultTerminationRule with ==, which cannot "+
			"distinguish a caller-recorded rule that happens to read the same as the default from nothing "+
			"having been recorded at all.", next)
	} else if got != store.DefaultTerminationRule {
		t.Errorf("the fenced rule does not carry the full recorded text.\n  want: %q\n  got:  %q", store.DefaultTerminationRule, got)
	}

	// A subsequent review_scope must report the full recorded text, not the
	// short pointer — same bug, same == comparison, in terminationRuleForWire.
	scope := scopeAt(t, cs, id, "3\t1\tinternal/store/review.go", nil)
	if fromScope := ruleOf(t, scope, "review_scope after explicit default-text record"); fromScope != store.DefaultTerminationRule {
		t.Errorf("review_scope reports termination_rule as %q (len %d), want the full recorded text (len %d) "+
			"— an explicitly recorded rule that happens to be byte-identical to the default must still read "+
			"back as RECORDED, not the short pointer", fromScope, len(fromScope), len(store.DefaultTerminationRule))
	}

	// And so must task_read, which resolves through the same terminationRuleForWire.
	read := readAt(t, cs, id, "operative")
	if fromRead := ruleOf(t, read, "task_read after explicit default-text record"); fromRead != store.DefaultTerminationRule {
		t.Errorf("task_read reports termination_rule as %q (len %d), want the full recorded text (len %d)",
			fromRead, len(fromRead), len(store.DefaultTerminationRule))
	}
}

// ---------------------------------------------------------------------------
// finding 258 — BOTH false clauses in the review_scope message
// ---------------------------------------------------------------------------

// stickyThreeRounds records a hash at round 1, closes round 2 recording nothing,
// and leaves round 3 in progress — the state in which the sticky read reaches
// back past the previous close. Returns the recorded hash.
func stickyThreeRounds(t *testing.T, cs *mcp.ClientSession, id float64) string {
	t.Helper()
	const commit = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	reviseClose(t, cs, id, "round 1 revise", map[string]any{"round_commit": commit})
	reviseClose(t, cs, id, "round 2 revise, nothing recorded", nil)
	return commit
}

// TestScopeMessageAttributesTheCommitToTheRoundThatRecordedIt pins finding 258's
// first false clause. review_scope.go:112 renders "Round %d's close recorded
// round_commit %s" with sc.Round-1 — always the MOST RECENT close — while the
// hash comes from activeRoundMeta's newest-NON-EMPTY read, which reaches back
// arbitrarily far. The two diverge on exactly the sticky path the field exists to
// serve, and the round-1 assertion at round_metadata_test.go:273 is a
// strings.Contains on the hash, so it passes over the wrong number.
//
// The attribution has to name the round that ACTUALLY recorded it, and say how
// far back that is — which the tool cannot know from the hash alone, so
// activeRoundMeta has to carry the recording round out with the value. That is
// the small store change, and it makes the sentence informative as well as true:
// a lead who is told the boundary is two rounds back knows the delta spans two
// rounds of work.
func TestScopeMessageAttributesTheCommitToTheRoundThatRecordedIt(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "sticky attribution")
	commit := stickyThreeRounds(t, cs, id)

	scope := scopeAt(t, cs, id, "40\t10\tinternal/store/review.go\n30\t5\tinternal/tools/review_close.go", nil)
	if got := num(t, scope, "round"); got != 3 {
		t.Fatalf("round = %v, want 3 — the sticky path needs a close between the recording one and now", got)
	}
	issues := strList(t, scope, "issues")
	if len(issues) != 1 {
		t.Fatalf("round-3 review_scope: issues = %v, want the one guiding entry", issues)
	}
	entry := issues[0]

	if !strings.Contains(entry, commit) {
		t.Fatalf("the entry does not name the stored hash %q: %q", commit, entry)
	}
	if regexp.MustCompile(`(?i)round 2'?s close recorded`).MatchString(entry) {
		t.Errorf("the entry attributes the hash to ROUND 2's close: %q\n"+
			"Round 2 recorded nothing. sc.Round-1 names the most recent close; the hash comes from the "+
			"newest NON-EMPTY row, which is round 1's. A lead trusting the attribution believes the "+
			"boundary is round 2's snapshot and that the delta covers only round-3 work — it is round "+
			"1's, so the delta spans rounds 2 AND 3.", entry)
	}
	if !regexp.MustCompile(`(?i)round 1`).MatchString(entry) {
		t.Errorf("the entry never names round 1, the round that actually recorded the hash: %q\n"+
			"The tool cannot derive it from the hash, so activeRoundMeta has to return the recording "+
			"round beside the value.", entry)
	}
	if !strings.Contains(entry, "rounds back") {
		t.Errorf("the entry does not say how far back the boundary is: %q\n"+
			"The recorded round is not the previous one here — the delta against this hash spans two "+
			"rounds of work — and a lead who is not told that reads the roster as scoped to one.", entry)
	}
}

// TestScopeMessageDoesNotClaimSingleRoundScoping pins finding 258's SECOND false
// clause, the one the first proposed fix left standing. Repairing the attribution
// while keeping "to scope the roster to what THIS round changed" swaps one false
// sentence for another in the same paragraph: on the sticky path the delta
// against that hash spans every round since it was recorded.
func TestScopeMessageDoesNotClaimSingleRoundScoping(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "sticky scoping claim")
	stickyThreeRounds(t, cs, id)

	entry := strList(t, scopeAt(t, cs, id,
		"40\t10\tinternal/store/review.go\n30\t5\tinternal/tools/review_close.go", nil), "issues")[0]

	if m := roundScoping.FindString(entry); m != "" {
		t.Errorf("the entry claims the delta scopes to %q: %q\n"+
			"False on the sticky path. The boundary is round 1's snapshot, so `git diff <hash>` covers "+
			"rounds 2 and 3 together. Fail-safe in roster terms — an older base means a larger delta and "+
			"a wider panel, so nothing is under-reviewed — but the sentence is wrong on ordinary valid "+
			"input, which is the same standard finding 258's attribution clause was held to.", m, entry)
	}
}

// TestScopeMessageStaysTrueWhenTheCommitIsFromThePreviousRound is the control for
// both assertions above: when the recorded hash IS the previous round's, the
// attribution names that round and there is no multi-round span to disclose. It
// stops the fix from being "delete every round reference", which would make the
// entry true by making it useless.
func TestScopeMessageStaysTrueWhenTheCommitIsFromThePreviousRound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	id := greenTask(t, cs, "adjacent attribution")
	const commit = "fedcba9876543210fedcba9876543210fedcba98"
	reviseClose(t, cs, id, "round 1 revise", map[string]any{"round_commit": commit})

	entry := strList(t, scopeAt(t, cs, id,
		"40\t10\tinternal/store/review.go\n30\t5\tinternal/tools/review_close.go", nil), "issues")[0]

	if !strings.Contains(entry, commit) {
		t.Fatalf("the entry does not name the stored hash: %q", entry)
	}
	if !regexp.MustCompile(`(?i)round 1`).MatchString(entry) {
		t.Errorf("the entry does not attribute the hash to round 1, which recorded it: %q", entry)
	}
	if strings.Contains(entry, "rounds back") {
		t.Errorf("the entry discloses a multi-round span that does not exist: %q — round 1 IS the previous "+
			"round here, so the delta covers one round and saying otherwise is the same kind of false "+
			"clause in the other direction", entry)
	}
}
