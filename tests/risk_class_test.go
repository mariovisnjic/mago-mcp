package tests

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 145 at the TOOL surface — black-box, over the real MCP transport, because
// acceptance criterion 1 names task_create / task_update / task_read / task_list
// by tool and criterion 4 is about what the tool DESCRIPTION says. A store-level
// round-trip proves the column works; only this proves the surface does.
//
// Deliberately references no new store symbol, so this package still COMPILES
// while internal/store's own test build is red on the missing production
// symbols — the two halves of the red then say different things: "the symbol
// does not exist yet" and "the behaviour does not exist yet".
//
// The grounding record is task 139 (go-torrent): design evidence with no matrix
// (stage_log 523), then four review rounds each spent on one missed cell of the
// same winner-intent × loser-intent × shutdown-latch matrix (findings 221-224).

// noMatrixDesign is design evidence in the shape this repo actually writes it —
// task 139's own ALL-CAPS section labels, no markdown '#' anywhere, and no
// matrix section. This is what the gate must refuse for a classed task.
const noMatrixDesign = `ROOT CAUSE: the remove button calls v.onRemove(hash) directly (gui.go:258).
ALTERNATIVES CONSIDERED:
(a) recompute the root at delete time — REJECTED (chooseTorrentDir returns a free slot).
(b) GUI-owned delete after Remove returns — REJECTED (deletes under open files).
CHOSEN APPROACH: capture the root at attach time; the manager owns the delete.
CLASS SWEEP: all Remove call sites reviewed.`

// matrixDesign is the SAME evidence plus a matrix section — the only difference
// between the refusal and the pass, so nothing else can explain the verdict.
const matrixDesign = noMatrixDesign + `

## Winner-intent × loser-intent × shutdown-latch matrix

| winner | loser  | latch   | outcome                               |
|--------|--------|---------|---------------------------------------|
| delete | delete | open    | loser yields nil                      |
| delete | plain  | open    | loser yields nil                      |
| plain  | delete | open    | loser errors "files were not deleted" |
| delete | delete | latched | fresh delete refused, mark handed back|`

// createClassed creates a task carrying a risk class and asserts the create
// itself was accepted — a refusal here means the field does not exist, which is
// a different failure from the gate's.
func createClassed(t *testing.T, cs *mcp.ClientSession, subject, class string) map[string]any {
	t.Helper()
	args := map[string]any{"subject": subject}
	if class != "" {
		args["risk_class"] = class
	}
	env := callEnvelope(t, cs, "task_create", args)
	if env["ok"] != true {
		t.Fatalf("task_create with risk_class %q not ok: %v", class, env)
	}
	return env
}

// --- Acceptance criterion 1: round-trip ---------------------------------

// TestRiskClassRoundTripsCreateReadList pins criterion 1's read half: what
// task_create accepted is what task_read and task_list report. It is echoed only
// when SET — an unset task's rows stay byte-for-byte what they are today, which
// is what keeps task_list's payload budget (task_list.go:36-42) unchanged for the
// hundred-plus tasks already in the store.
func TestRiskClassRoundTripsCreateReadList(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	created := createClassed(t, cs, "concurrent work", "concurrent")
	if created["risk_class"] != "concurrent" {
		t.Errorf("task_create echoed risk_class = %v, want %q", created["risk_class"], "concurrent")
	}

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["risk_class"] != "concurrent" {
		t.Errorf("task_read risk_class = %v, want %q", read["risk_class"], "concurrent")
	}

	// A second, unclassed task: its row must carry no risk_class key at all.
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "plain work"})

	list := callEnvelope(t, cs, "task_list", map[string]any{})
	items, ok := list["tasks"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("task_list tasks = %v, want 2 rows", list["tasks"])
	}
	first, _ := items[0].(map[string]any)
	if first["risk_class"] != "concurrent" {
		t.Errorf("task_list row 1 risk_class = %v, want %q", first["risk_class"], "concurrent")
	}
	second, _ := items[1].(map[string]any)
	if _, present := second["risk_class"]; present {
		t.Errorf("task_list row 2 carries risk_class = %v for an UNCLASSED task — the key is emitted "+
			"only when set, so an unset task's row costs exactly what it costs today", second["risk_class"])
	}
}

// TestRiskClassRoundTripsThroughUpdate pins criterion 1's write half, including
// the CLEAR. Clearing is the escape hatch the gate's refusal points at: mago has
// no human channel, so a mis-classified task must never be a dead end (the
// ErrReroundCap precedent).
func TestRiskClassRoundTripsThroughUpdate(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "classify me later"})

	set := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "risk_class": "destructive"})
	if set["ok"] != true {
		t.Fatalf("task_update setting risk_class not ok: %v", set)
	}
	if set["risk_class"] != "destructive" {
		t.Errorf("task_update echoed risk_class = %v, want %q", set["risk_class"], "destructive")
	}

	changed := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "risk_class": "concurrent"})
	if changed["risk_class"] != "concurrent" {
		t.Errorf("after change risk_class = %v, want %q", changed["risk_class"], "concurrent")
	}

	cleared := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "risk_class": ""})
	if cleared["ok"] != true {
		t.Fatalf("task_update clearing risk_class not ok: %v", cleared)
	}
	if _, present := cleared["risk_class"]; present {
		t.Errorf("after clearing, the reply still carries risk_class = %v — an empty class is unset, "+
			"and unset is omitted", cleared["risk_class"])
	}
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if _, present := read["risk_class"]; present {
		t.Errorf("task_read still reports risk_class = %v after a clear — a wrong classification "+
			"must be clearable, or the gate's own escape hatch does not exist", read["risk_class"])
	}
}

// TestRiskClassOnlyUpdateIsNotNothingToUpdate is the lesson task_update.go:26-30
// already records for `repo`, applied to the new field: a class-only update is a
// legitimate change, so the "nothing to update" guard has to count it. Missing
// this makes classifying an existing task impossible while every other test
// stays green.
func TestRiskClassOnlyUpdateIsNotNothingToUpdate(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "class me"})

	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "risk_class": "concurrent"})
	if env["ok"] != true {
		t.Fatalf("a risk_class-only update was refused: %v — it is the whole backfill path for the "+
			"tasks that already exist", env)
	}

	// The guard must still fire when genuinely nothing was given.
	empty := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1})
	if empty["ok"] != false || empty["reason"] != "invalid-argument" {
		t.Errorf("an empty task_update should still be refused, got: %v", empty)
	}
}

// TestTaskCreateRefusesUnknownRiskClass and its task_update twin pin the friendly
// refusal the Go mirror exists for (store.go:36-43): the caller is told the legal
// values instead of being handed a raw CHECK-constraint error from the driver.
func TestTaskCreateRefusesUnknownRiskClass(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "bad class", "risk_class": "spicy"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("task_create with risk_class 'spicy': want invalid-argument, got %v", env)
	}
	assertNamesTheClasses(t, env)
}

func TestTaskUpdateRefusesUnknownRiskClass(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "ok"})
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "risk_class": "spicy"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("task_update with risk_class 'spicy': want invalid-argument, got %v", env)
	}
	assertNamesTheClasses(t, env)
}

// TestRiskClassRefusalIsEntryPointAware pins the OTHER half of the refusal, the
// half riskClassRefusal (task_create.go:39-59) exists for and that nothing
// asserted: the two tools are told different things about how to end up
// unclassified, because "omit it" means two different things.
//
//   - at task_create, an omitted field leaves the task UNSET — so "omit it" is
//     the correct instruction;
//   - at task_update, an omitted field leaves the existing class UNCHANGED — so
//     a caller told to "omit it for unset" would be told to do the one thing
//     that cannot unset anything. The clear is `risk_class=""`.
//
// Asserted in BOTH directions per tool — the wording each one must carry AND the
// other tool's wording it must not — because a single shared sentence would
// satisfy any one-sided presence check while being wrong at task_update, which
// is exactly the state the entry-point-aware refusal replaced. The clear is the
// escape hatch the matrix gate's own refusal points at, so getting it wrong here
// makes a mis-classified task a dead end, and mago has no human channel.
func TestRiskClassRefusalIsEntryPointAware(t *testing.T) {
	t.Parallel()
	t.Run("task_create says OMIT for unclassified", func(t *testing.T) {
		cs := newTestClient(t)
		env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "bad class", "risk_class": "spicy"})
		if env["ok"] != false || env["reason"] != "invalid-argument" {
			t.Fatalf("task_create with risk_class 'spicy': want invalid-argument, got %v", env)
		}
		blob := strings.ToLower(envText(env))
		for _, want := range []string{"omit", "unclassified"} {
			if !strings.Contains(blob, want) {
				t.Errorf("task_create's refusal does not say to %q — at CREATE an omitted field is what "+
					"leaves the task unset, and a refusal that does not say so leaves the caller guessing "+
					"which of the three named classes to invent: %v", want, env)
			}
		}
		if strings.Contains(blob, `risk_class=""`) {
			t.Errorf("task_create's refusal offers the task_update wording (risk_class=\"\") — there is "+
				"nothing to CLEAR on a task that does not exist yet; the create-side instruction is to "+
				"omit the field: %v", env)
		}
	})

	t.Run("task_update names risk_class=\"\" to CLEAR", func(t *testing.T) {
		cs := newTestClient(t)
		callEnvelope(t, cs, "task_create", map[string]any{"subject": "ok"})
		env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "risk_class": "spicy"})
		if env["ok"] != false || env["reason"] != "invalid-argument" {
			t.Fatalf("task_update with risk_class 'spicy': want invalid-argument, got %v", env)
		}
		blob := strings.ToLower(envText(env))
		if !strings.Contains(blob, `risk_class=""`) {
			t.Errorf("task_update's refusal does not name risk_class=\"\" as the clear — at UPDATE, "+
				"omitting the field leaves the existing class UNCHANGED, so the empty string is the only "+
				"way to unset one: %v", env)
		}
		if !strings.Contains(blob, "clear") {
			t.Errorf("task_update's refusal never says what risk_class=\"\" DOES: %v", env)
		}
		if strings.Contains(blob, "omit it to leave this task unclassified") {
			t.Errorf("task_update's refusal carries the task_create wording — it tells the caller to omit "+
				"the field for unset, which at UPDATE leaves whatever is already there unchanged. That is "+
				"the one instruction that cannot unset anything: %v", env)
		}
	})
}

// assertNamesTheClasses checks a refusal lists the legal values somewhere the
// caller reads — a refusal that only says "no" makes the caller guess.
func assertNamesTheClasses(t *testing.T, env map[string]any) {
	t.Helper()
	blob := envText(env)
	for _, want := range []string{"concurrent", "destructive", "pure"} {
		if !strings.Contains(blob, want) {
			t.Errorf("the refusal does not name the legal class %q: %v", want, env)
		}
	}
}

// envText flattens an envelope's next + issues into one searchable string, so an
// assertion about what the caller is TOLD does not depend on which of the two
// fields the implementation chose.
func envText(env map[string]any) string {
	var b strings.Builder
	if s, ok := env["next"].(string); ok {
		b.WriteString(s)
		b.WriteString("\n")
	}
	if issues, ok := env["issues"].([]any); ok {
		for _, i := range issues {
			if s, ok := i.(string); ok {
				b.WriteString(s)
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

// --- Acceptance criterion 2: the gate fires -----------------------------

// TestDesignAdvanceRefusedWithoutMatrixSection is criterion 2 at the tool
// surface: refused, with a `no-matrix` reason, and a message that NAMES what is
// missing. Both gating classes, because task 139 was both.
func TestDesignAdvanceRefusedWithoutMatrixSection(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"concurrent", "destructive"} {
		t.Run(class, func(t *testing.T) {
			cs := newTestClient(t)
			createClassed(t, cs, "risky work", class)
			startLane(t, cs, 1)

			env := callEnvelope(t, cs, "task_advance", map[string]any{
				"task_id": 1, "to_stage": "design", "evidence": noMatrixDesign})
			if env["ok"] != false {
				t.Fatalf("advance to design with no matrix section was ACCEPTED for a %s task: %v", class, env)
			}
			if env["reason"] != "no-matrix" {
				t.Errorf("reason = %v, want %q — the `no-…` family every \"you owe an artifact\" gate uses "+
					"(no-lane, no-premortem, no-drift-pass, no-verify-pass)", env["reason"], "no-matrix")
			}
			blob := strings.ToLower(envText(env))
			for _, want := range []string{"matrix", "design"} {
				if !strings.Contains(blob, want) {
					t.Errorf("the refusal does not name %q — criterion 2 requires it to say what is missing: %v", want, env)
				}
			}
			// The escape hatch has to be reachable from the refusal itself.
			if !strings.Contains(blob, "risk_class") {
				t.Errorf("the refusal does not mention risk_class — a mis-classified task would be a dead "+
					"end, and mago has no human channel to appeal to: %v", env)
			}

			// Nothing moved.
			read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
			if read["stage"] != "plan" {
				t.Errorf("stage = %v after a refused advance, want plan", read["stage"])
			}
		})
	}
}

// TestDesignAdvanceAcceptedWithMatrixSection is the other half: the same
// evidence plus the heading passes. Same fixture, one added section.
func TestDesignAdvanceAcceptedWithMatrixSection(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"concurrent", "destructive"} {
		t.Run(class, func(t *testing.T) {
			cs := newTestClient(t)
			createClassed(t, cs, "risky work", class)
			startLane(t, cs, 1)

			env := callEnvelope(t, cs, "task_advance", map[string]any{
				"task_id": 1, "to_stage": "design", "evidence": matrixDesign})
			if env["ok"] != true {
				t.Fatalf("advance to design WITH a matrix section was refused for a %s task: %v", class, env)
			}
			if env["stage"] != "design" {
				t.Errorf("stage = %v, want design", env["stage"])
			}
		})
	}
}

// TestAllCapsMatrixLabelSatisfiesTheGate pins the second accepted shape end to
// end: task 139's own evidence style is ALL-CAPS labels with no markdown at all
// (stage_log 523), so requiring an ATX heading would refuse the convention this
// repo actually writes in.
func TestAllCapsMatrixLabelSatisfiesTheGate(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	createClassed(t, cs, "allcaps style", "concurrent")
	startLane(t, cs, 1)

	evidence := noMatrixDesign + "\n\nSTATE MATRIX:\nwinner=delete loser=delete latch=open -> loser yields nil"
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": evidence})
	if env["ok"] != true {
		t.Fatalf("an ALL-CAPS \"STATE MATRIX:\" label was refused: %v — that is task 139's own "+
			"evidence style, and the recognizer accepts it deliberately", env)
	}
}

// TestLabelContentMatrixSectionSatisfiesTheGate is finding 255 at the tool
// surface. Round 1's gate-level accept fixtures were ATX (matrixDesign here,
// matrixEvidence in the store tests), and the one label fixture above writes a
// BARE `STATE MATRIX:` with the cells on the NEXT line — which is the single
// label shape the shipped recognizer happens to accept. The shape a lead
// actually writes, `LABEL: content` on one line, was never exercised end to end.
//
// ADDED beside the ATX fixture, never swapped for it: the pre-mortem flagged the
// swap, because switching trades one uncovered branch for the other and leaves
// the suite exactly as blind as it was.
func TestLabelContentMatrixSectionSatisfiesTheGate(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	createClassed(t, cs, "label style", "concurrent")
	startLane(t, cs, 1)

	evidence := noMatrixDesign + "\n\nSTATE MATRIX: winner-intent × loser-intent × shutdown-latch\n" +
		"| winner | loser  | latch   | outcome          |\n" +
		"|--------|--------|---------|------------------|\n" +
		"| delete | delete | open    | loser yields nil |\n"
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": evidence})
	if env["ok"] != true {
		t.Fatalf("a `STATE MATRIX: <cells>` label was refused: %v — finding 255. This evidence carries a "+
			"REAL, fully enumerated matrix in the repo's dominant style and the gate answers no-matrix; "+
			"the shipped tool descriptions lead with \"a heading LINE containing the word matrix\", so the "+
			"refused shape is the documented one", env)
	}
}

// TestQuotedConventionTextDoesNotSatisfyTheGate is finding 254 at the tool
// surface, in the shape it actually occurs: a lead on a concurrent task pastes
// the CLAUDE.md convention text into design evidence as context — ordinary
// practice here — and the gate passes with no matrix enumerated anywhere. The
// quoted line is CLAUDE.md:81 verbatim, and the denial is finding 254's own
// example; neither is a matrix.
//
// Worse than a silent pass: the green gate then reads as positive evidence that
// the matrix walk happened, which is the one claim it exists to make.
func TestQuotedConventionTextDoesNotSatisfyTheGate(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	createClassed(t, cs, "pastes the convention", "concurrent")
	startLane(t, cs, 1)

	evidence := noMatrixDesign + "\n\nContext, quoted from CLAUDE.md's risk-class convention:\n" +
		"  walked the whole matrix, every cell checked out immediately, so the matrix\n" +
		"  was cheap and only its ABSENCE was expensive.\n\n" +
		"ROOT CAUSE: nothing to do with a matrix\n"
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": evidence})
	if env["ok"] != false || env["reason"] != "no-matrix" {
		t.Fatalf("pasted CLAUDE.md convention text satisfied the gate: %v — finding 254. Nothing here is a "+
			"matrix: one line is the convention paragraph that SPECIFIES the gate (CLAUDE.md:81) and "+
			"another explicitly DENIES one. A gate that passes on evidence denying a matrix gates nothing, "+
			"and its green then reads as proof the walk happened", env)
	}
}

// TestPassingMentionDoesNotSatisfyTheGate is the whole reason a bare substring
// scan was rejected in design, asserted through the real surface. The evidence
// below is task 139's round-4 stage evidence verbatim (stage_log 530) — it
// contains the word "matrix" in a SENTENCE and no matrix section anywhere.
func TestPassingMentionDoesNotSatisfyTheGate(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	createClassed(t, cs, "mentions a matrix", "concurrent")
	startLane(t, cs, 1)

	evidence := noMatrixDesign + "\n\nAlso folded in (currently green, carried per the revise notes): a " +
		"plain-Remove-loses-to-delete-winner nil assertion inside TestRemoveAndDeleteYieldsToWinnersDelete, " +
		"closing the untested quadrant of the intent matrix."
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": evidence})
	if env["ok"] != false || env["reason"] != "no-matrix" {
		t.Fatalf("a passing MENTION of the word \"matrix\" satisfied the gate: %v — this text is task "+
			"139's stage_log 530 verbatim, from a task whose design carried no matrix section at all. "+
			"A recognizer this satisfies gates nothing", env)
	}
}

// --- Acceptance criterion 3: the gate does not fire ---------------------

// TestUnsetAndPureDesignAdvanceUnaffected is criterion 3: unset and pure advance
// on exactly today's terms. `investigated` — the one-word evidence half this
// suite already uses — must keep working, or every existing test is a casualty.
func TestUnsetAndPureDesignAdvanceUnaffected(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"", "pure"} {
		name := class
		if name == "" {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			cs := newTestClient(t)
			createClassed(t, cs, "ordinary work", class)
			startLane(t, cs, 1)

			env := callEnvelope(t, cs, "task_advance", map[string]any{
				"task_id": 1, "to_stage": "design", "evidence": "investigated"})
			if env["ok"] != true {
				t.Fatalf("advance to design with risk_class %q was refused: %v — unset and pure gate NOTHING",
					class, env)
			}
			if env["stage"] != "design" {
				t.Errorf("stage = %v, want design", env["stage"])
			}
		})
	}
}

// TestMatrixGateDoesNotFireOnLaterStages pins the `to == "design"` conjunct. A
// concurrent task's design→red, red→green and green→red advances carry TEST
// OUTPUT — there is no matrix in a `--- FAIL:` block and there should not be. A
// gate that dropped the `to` check would deadlock every risk-classed task at its
// second advance, and no other test here would notice, because every other task
// in this package is unclassed.
func TestMatrixGateDoesNotFireOnLaterStages(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	createClassed(t, cs, "risky work", "concurrent")
	startLane(t, cs, 1)
	if env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": matrixDesign}); env["ok"] != true {
		t.Fatalf("precondition — advance to design with a matrix: %v", env)
	}

	for _, step := range []struct{ to, evidence string }{
		{"red", "--- FAIL: TestShutdownYieldsToClaimedDelete\n    remove_files_test.go:425: must yield nil"},
		{"green", "ok mariovisnjic/go-torrent 117.141s — full -race suite green"},
		{"red", "--- FAIL: TestShutdownRefusalRepeats — the second delete must be refused too"},
	} {
		env := callEnvelope(t, cs, "task_advance", map[string]any{
			"task_id": 1, "to_stage": step.to, "evidence": step.evidence})
		if env["ok"] != true {
			t.Fatalf("advance to %q on a concurrent task was refused: %v — the matrix gate must fire "+
				"ONLY at to_stage=design", step.to, env)
		}
		if env["stage"] != step.to {
			t.Errorf("stage = %v, want %q", env["stage"], step.to)
		}
	}
}

// --- The drift guidance -------------------------------------------------

// TestDriftCheckNamesThePinnedBehaviourQuestionForClassedTasks pins the brief's
// secondary ask. Task 139's ROUND-1 drift check passed with "Test fidelity:
// assertions are behavioral … No drift" — while a test pinned the
// safety-contradicting behaviour that became finding 215 (empty-root → nil while
// a marked folder existed, remove_files_test.go:132-148). Round 2's drift report
// then had to say the test "now pins the honest side". A risk-classed task's
// drift guidance has to ask the question that would have caught it.
func TestDriftCheckNamesThePinnedBehaviourQuestionForClassedTasks(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	createClassed(t, cs, "risky work", "concurrent")
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "design", "evidence": matrixDesign})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "--- FAIL: TestX"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "ok 1.4s"})

	env := callEnvelope(t, cs, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "no drift"})
	if env["ok"] != true {
		t.Fatalf("drift_check not ok: %v", env)
	}
	next, _ := env["next"].(string)
	lower := strings.ToLower(next)
	for _, want := range []string{"pin", "contradict"} {
		if !strings.Contains(lower, want) {
			t.Errorf("a risk-classed task's drift `next` does not name the pinned-wrong-behaviour "+
				"question (missing %q): %q", want, next)
		}
	}

	// An UNCLASSED task keeps today's hint exactly — criterion 3 covers the
	// guidance too, not just the gate.
	cs2 := newTestClient(t)
	callEnvelope(t, cs2, "task_create", map[string]any{"subject": "ordinary"})
	toGreen(t, cs2, 1)
	plain := callEnvelope(t, cs2, "drift_check", map[string]any{
		"task_id": 1, "verdict": "pass", "report": "no drift"})
	plainNext, _ := plain["next"].(string)
	if strings.Contains(strings.ToLower(plainNext), "contradict") {
		t.Errorf("an UNCLASSED task's drift `next` gained the risk-class clause: %q — pure/unset "+
			"tasks are zero behaviour change", plainNext)
	}
}

// --- Acceptance criterion 4: the recognizer is documented ---------------

// TestToolDescriptionsDocumentTheRecognizer is criterion 4 stated as a test. The
// description and the input schema are the ONLY documentation an agent ever sees
// (bounded_reads_test.go:170-172 says so for its own criteria), so a recognizer
// that is not in the description is a recognizer no lead can satisfy on purpose —
// which turns the gate from a prompt into a trap.
func TestToolDescriptionsDocumentTheRecognizer(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	// Not named `tools`: this package imports internal/tools in
	// reply_budget_test.go, and shadowing a package name inside a test reads as a
	// mistake even where it compiles.
	advertisedTools := advertised(t, cs)

	for _, c := range []struct {
		tool string
		want []string
		why  string
	}{
		{"task_create", []string{"risk_class", "concurrent", "destructive", "pure", "matrix", "heading"},
			"a lead classifying a task has to learn here what the class will COST at the design advance"},
		{"task_update", []string{"risk_class", "concurrent", "destructive", "pure", "matrix"},
			"the same, plus the clear — task_update is the backfill path for tasks that already exist"},
		{"task_advance", []string{"matrix", "concurrent", "destructive", "heading"},
			"the tool that REFUSES has to document the shape it accepts, or the refusal is unactionable"},
		{"drift_check", []string{"concurrent", "destructive", "pin"},
			"the brief's secondary ask: a risk-classed task's drift checklist names the pinned-wrong-behaviour question"},
	} {
		tool, ok := advertisedTools[c.tool]
		if !ok {
			t.Fatalf("%s is not advertised", c.tool)
		}
		desc := strings.ToLower(tool.Description)
		for _, want := range c.want {
			if !strings.Contains(desc, strings.ToLower(want)) {
				t.Errorf("%s's description does not mention %q — %s\ngot: %s", c.tool, want, c.why, tool.Description)
			}
		}
	}

	// The field must also be DECLARED, not just described: a parameter the schema
	// does not carry is one the SDK rejects before any handler runs.
	for _, name := range []string{"task_create", "task_update"} {
		schema := toolSchema(t, advertisedTools[name])
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["risk_class"]; !ok {
			t.Errorf("%s's input schema declares no risk_class property (properties: %v)", name, props)
		}
	}
}
