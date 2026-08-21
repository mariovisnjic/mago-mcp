package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Task 145: the optional RISK CLASS on a task, and the state/interleaving-matrix
// section a concurrent- or destructive-classed task owes at its design advance.
//
// The grounding record is task 139 (go-torrent, both concurrent AND
// destructive). Its design evidence (stage_log 523) never says "matrix", and
// rounds 2-5 were each one missed cell of the SAME winner-intent x loser-intent
// x shutdown-latch matrix (findings 221, 222, 223, 224). The first mention of a
// matrix anywhere on the task is stage_log 530 — round FOUR, in running prose.
// Nothing in the protocol forced the walk at design time.
//
// The gate's shape, stated once because every test below is a corner of it:
//
//	RequiresMatrix(rc) := rc == "concurrent" || rc == "destructive"
//	gate fires         ⟺ to == "design" && RequiresMatrix(risk_class)
//	                        && !HasMatrixSection(evidence)
//
// Both conjuncts are load-bearing and are pinned separately:
//
//   - `to == "design"` — a concurrent task's design→red, red→green and
//     green→red advances carry TEST OUTPUT, not a matrix. A gate that ignored
//     `to` would deadlock every risk-classed task at its second advance, and
//     nothing else in the suite would notice.
//   - RequiresMatrix — '' (unset) and 'pure' gate nothing. That is acceptance
//     criterion 3 in full.
//
// White-box (package store) because the gate lives in AdvanceStage and the
// recognizer is an unexported regexp: the refusal is matched on the SENTINEL
// (errors.Is ErrNoMatrix), never on message text — matching text is how a
// reverted predicate stays green when a sibling refusal happens to share a word.

// classedTask returns a store holding one task with the given risk class,
// standing at 'plan' with an open lane — the exact state a design advance is
// made from. An empty riskClass means unset, which is what every pre-0028 row
// carries.
func classedTask(t *testing.T, riskClass string) (*Store, context.Context) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "class me", "", "", "", riskClass); err != nil {
		t.Fatalf("create task (risk_class %q): %v", riskClass, err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-lane", "/tmp/lane-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	return st, ctx
}

// noMatrixEvidence is design evidence in the shape this repo actually writes it
// — task 139's own section labels (stage_log 523), which are ALL-CAPS label
// lines with no markdown '#' anywhere. It contains no matrix section, and it is
// the evidence the gate must refuse for a concurrent or destructive task.
const noMatrixEvidence = `ROOT CAUSE / CURRENT BEHAVIOR: The remove button calls v.onRemove(hash) directly (gui.go:258).
KEY FACTS: the wind-up edge is h.done, closed after run() returns (manager.go:237-240).
ALTERNATIVES CONSIDERED:
(a) Recompute root at delete time via chooseTorrentDir — REJECTED.
(b) GUI-owned delete after Remove returns — REJECTED.
CHOSEN APPROACH:
1. Capture the root at attach time.
2. Manager owns the delete.
CLASS SWEEP: All Remove call sites reviewed.`

// matrixEvidence is the SAME evidence with a matrix section added — the only
// difference between a refusal and a pass, so nothing else can explain the
// change in verdict.
const matrixEvidence = noMatrixEvidence + `

## Winner-intent × loser-intent × shutdown-latch matrix

| winner | loser | latch | outcome |
|---|---|---|---|
| delete | delete | open   | loser yields nil |
| delete | plain  | open   | loser yields nil |
| plain  | delete | open   | loser errors "files were not deleted" |
| delete | delete | latched | fresh delete refused, mark handed back |`

// --- The recognizer ------------------------------------------------------

// TestMatrixRecognizerAcceptsHeadingsAndRejectsProse is the whole reason a bare
// substring scan (`strings.Contains(lower(evidence), "matrix")`) was rejected in
// design. Task 139's round-4 stage evidence (stage_log 530) contains the words
// "closing the untested quadrant of the intent matrix" in a SENTENCE — so a
// mention-test would have passed a task whose design carried no matrix section
// at all, which is exactly the failure this gate exists to prevent. That case is
// in the table verbatim and is the load-bearing row.
//
// Two accepted shapes, because this repo's design evidence uses both: an ATX
// heading whose text contains "matrix", and a label line ENDING in "matrix"
// (optional trailing colon) — task 139 writes "CLASS SWEEP:", this seat's own
// evidence writes "## Chosen approach". Case-insensitive, because picking one
// case would be an arbitrary trap for half the authors.
func TestMatrixRecognizerAcceptsHeadingsAndRejectsProse(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
		why  string
	}{
		// Accepted: honest section headings.
		{"atx bare", "## State matrix\n| a | b |\n", true,
			"the plainest markdown heading"},
		{"atx descriptive", "### Winner-intent × loser-intent × shutdown-latch matrix\nrows\n", true,
			"the heading task 139's matrix would actually have carried — a literal-only recognizer would refuse it"},
		{"allcaps label with colon", "CLASS SWEEP: ...\n\nSTATE MATRIX:\nwinner x loser\n", true,
			"task 139's own evidence style (stage_log 523) uses ALL-CAPS labels and no '#' at all"},
		{"allcaps label bare", "INTERLEAVING MATRIX\nrows\n", true,
			"the brief names state OR interleaving; the recognizer keys on the word, not the qualifier"},
		{"crlf", "## State matrix\r\nrows\r\n", true,
			"a Windows-pasted evidence blob must not be refused over a carriage return"},
		{"indented atx", "  ## state matrix\n", true,
			"leading whitespace is not a reason to refuse"},
		{"lowercase label", "state matrix:\n", true,
			"case-insensitive, so neither convention is privileged"},

		// Rejected: mentions, not sections.
		{"task 139 round-4 prose verbatim",
			"Also folded in (currently green, carried per the revise notes): a plain-Remove-loses-to-delete-winner " +
				"nil assertion inside TestRemoveAndDeleteYieldsToWinnersDelete, closing the untested quadrant of the " +
				"intent matrix.\n", false,
			"THE load-bearing row: this is stage_log 530 verbatim. A recognizer this satisfies gates nothing"},
		{"mid-sentence mention",
			"We considered the interleaving matrix but rejected it because the state space is small.\n", false,
			"a mention inside a sentence is not a section"},
		{"task 139 design evidence shape", noMatrixEvidence, false,
			"the real, whole, matrix-less design evidence the gate must refuse"},
		{"word inside another word", "The matrixes were considered elsewhere\n", false,
			"\\b so a longer word never counts"},
		{"empty", "", false,
			"no evidence is no matrix"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := HasMatrixSection(c.in); got != c.want {
				t.Errorf("HasMatrixSection = %v, want %v — %s\ninput: %q", got, c.want, c.why, c.in)
			}
		})
	}
}

// TestRequiresMatrixCoversExactlyConcurrentAndDestructive pins which classes owe
// a matrix. 'pure' is a RECORDED statement that the classification was considered
// and answered — the difference between "not risky" and "nobody asked" — so it is
// a named class that gates nothing, and "" (unset, what every pre-0028 row
// carries) gates nothing either.
func TestRequiresMatrixCoversExactlyConcurrentAndDestructive(t *testing.T) {
	for _, c := range []struct {
		class string
		want  bool
	}{
		{"concurrent", true},
		{"destructive", true},
		{"pure", false},
		{"", false},
		{"spicy", false}, // never storable (the column CHECK), still answered
	} {
		if got := RequiresMatrix(c.class); got != c.want {
			t.Errorf("RequiresMatrix(%q) = %v, want %v", c.class, got, c.want)
		}
	}
}

// --- Enum mirroring ------------------------------------------------------

// checkValues extracts the literal list from a `CHECK (<col> IN ('a', 'b'))`
// clause in a migration body, so the mirror assertion reads the DB's own
// vocabulary rather than a second hand-written copy of it.
func checkValues(t *testing.T, body, column string) []string {
	t.Helper()
	re := regexp.MustCompile(`CHECK\s*\(\s*` + regexp.QuoteMeta(column) + `\s+IN\s*\(([^)]*)\)`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no `CHECK (%s IN (...))` clause found in the migration body:\n%s", column, body)
	}
	var out []string
	for _, raw := range strings.Split(m[1], ",") {
		out = append(out, strings.Trim(strings.TrimSpace(raw), "'"))
	}
	sort.Strings(out)
	return out
}

// TestValidRiskClassesMirrorsTheColumnCheck holds the convention store.go:36-43
// states verbatim for ValidStatuses: the Go slice MUST stay in sync with the
// CHECK constraint, because the DB is the ultimate gate and the mirror only
// exists to make the tools layer's refusal friendly.
//
// It also pins the ONE documented deviation: "" is legal in the COLUMN (it is
// the default every pre-0028 row carries) and deliberately ABSENT from
// ValidRiskClasses, because "" is the ABSENCE of a class — listing it would
// offer "unset" to a caller as a fourth class. An undocumented deviation and a
// drifted mirror look identical from the outside, so the deviation is asserted
// in both directions rather than tolerated by omission.
func TestValidRiskClassesMirrorsTheColumnCheck(t *testing.T) {
	body := riskClassMigrationBody(t)
	inColumn := checkValues(t, body, "risk_class")

	if !slices.Contains(inColumn, "") {
		t.Errorf("the risk_class CHECK does not admit '' (%v) — every pre-0028 row defaults to it, "+
			"so a CHECK without '' makes the migration itself unappliable", inColumn)
	}
	if slices.Contains(ValidRiskClasses, "") {
		t.Errorf("ValidRiskClasses contains '' (%v) — '' is the ABSENCE of a class, not a fourth choice; "+
			"the tools layer handles it explicitly as omit/clear", ValidRiskClasses)
	}

	wantSlice := make([]string, 0, len(inColumn))
	for _, v := range inColumn {
		if v != "" {
			wantSlice = append(wantSlice, v)
		}
	}
	gotSlice := slices.Clone(ValidRiskClasses)
	sort.Strings(gotSlice)
	if !slices.Equal(gotSlice, wantSlice) {
		t.Errorf("ValidRiskClasses = %v, want %v (the CHECK's named values, minus '') — "+
			"the mirror has drifted from the constraint it mirrors", gotSlice, wantSlice)
	}

	for _, v := range ValidRiskClasses {
		if !IsValidRiskClass(v) {
			t.Errorf("IsValidRiskClass(%q) = false for a value in ValidRiskClasses", v)
		}
	}
	if IsValidRiskClass("") {
		t.Error("IsValidRiskClass(\"\") = true — '' must not read as a named class")
	}
	if IsValidRiskClass("spicy") {
		t.Error("IsValidRiskClass(\"spicy\") = true — an unknown value must be refused")
	}
}

// riskClassMigrationBody returns the body of the migration that introduces
// risk_class, selected by CONTENT rather than by number so the assertion does
// not depend on which slot the implementation picks.
func riskClassMigrationBody(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var names []string
	var body string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		names = append(names, e.Name())
		b, err := os.ReadFile(filepath.Join("migrations", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if strings.Contains(string(b), "risk_class") {
			if body != "" {
				t.Fatalf("more than one migration mentions risk_class — the column is added once")
			}
			body = string(b)
		}
	}
	if body == "" {
		sort.Strings(names)
		t.Fatalf("no migration introduces risk_class (applied all of %v)", names)
	}
	return body
}

// --- Round-trip through the store ---------------------------------------

// TestRiskClassRoundTripsThroughTheStore pins acceptance criterion 1 at the
// layer that owns the column: created with a class, read back with it, listed
// with it, changed, and CLEARED. The clear is the escape hatch the gate's
// refusal points at — a mis-classified task must not be a dead end, since mago
// has no human channel (the ErrReroundCap precedent, store.go:113-124).
func TestRiskClassRoundTripsThroughTheStore(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")

	got, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if got.RiskClass != "concurrent" {
		t.Errorf("GetTask risk_class = %q, want %q", got.RiskClass, "concurrent")
	}

	list, err := st.ListTasks(ctx, "")
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	if len(list) != 1 || list[0].RiskClass != "concurrent" {
		t.Errorf("ListTasks risk_class = %+v, want one row carrying %q", list, "concurrent")
	}

	// Change it.
	destructive := "destructive"
	updated, err := st.UpdateTask(ctx, 1, nil, nil, nil, &destructive)
	if err != nil {
		t.Fatalf("update risk_class: %v", err)
	}
	if updated.RiskClass != "destructive" {
		t.Errorf("after update risk_class = %q, want %q", updated.RiskClass, "destructive")
	}

	// Clear it. nil means "leave unchanged"; a pointer to "" means "clear".
	blank := ""
	cleared, err := st.UpdateTask(ctx, 1, nil, nil, nil, &blank)
	if err != nil {
		t.Fatalf("clear risk_class: %v", err)
	}
	if cleared.RiskClass != "" {
		t.Errorf("after clear risk_class = %q, want \"\" — a wrong classification must be clearable", cleared.RiskClass)
	}

	// nil leaves it alone, which is what makes the clear above meaningful.
	concurrent := "concurrent"
	if _, err := st.UpdateTask(ctx, 1, nil, nil, nil, &concurrent); err != nil {
		t.Fatalf("re-set risk_class: %v", err)
	}
	subject := "renamed"
	untouched, err := st.UpdateTask(ctx, 1, &subject, nil, nil, nil)
	if err != nil {
		t.Fatalf("update subject only: %v", err)
	}
	if untouched.RiskClass != "concurrent" {
		t.Errorf("a subject-only update changed risk_class to %q — nil must mean unchanged", untouched.RiskClass)
	}
}

// TestUnclassedTaskReadsAsUnset pins the migration-safety property at the Go
// level: a task created without a class carries "", not a NULL and not a
// surprise default. "" is ONE value for "unknown", per 0020_findings.sql:44-46.
func TestUnclassedTaskReadsAsUnset(t *testing.T) {
	st, ctx := classedTask(t, "")
	got, err := st.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if got.RiskClass != "" {
		t.Errorf("unclassed task risk_class = %q, want \"\"", got.RiskClass)
	}
}

// --- The gate fires ------------------------------------------------------

// TestDesignAdvanceRefusedWithoutMatrixSection is acceptance criterion 2. Both
// gating classes are covered, because task 139 was BOTH — and a gate wired to
// only one of them would have caught it anyway, which is exactly the kind of
// half-fix a single-class test cannot see.
func TestDesignAdvanceRefusedWithoutMatrixSection(t *testing.T) {
	for _, class := range []string{"concurrent", "destructive"} {
		t.Run(class, func(t *testing.T) {
			st, ctx := classedTask(t, class)
			_, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence)
			if !errors.Is(err, ErrNoMatrix) {
				t.Fatalf("advance to design with no matrix section: err = %v, want ErrNoMatrix", err)
			}
			// The refusal must NAME what is missing (criterion 2). Matched on the
			// sentinel above; the text is checked only for the noun a reader needs.
			if !strings.Contains(strings.ToLower(err.Error()), "matrix") {
				t.Errorf("refusal does not name the matrix: %q", err)
			}

			// And the stage must not have moved: a refused advance writes nothing.
			task, gerr := st.GetTask(ctx, 1)
			if gerr != nil {
				t.Fatalf("get task: %v", gerr)
			}
			if task.Stage != "plan" {
				t.Errorf("stage = %q after a refused advance, want plan — the transaction must roll back", task.Stage)
			}
			log, lerr := st.StageLog(ctx, 1)
			if lerr != nil {
				t.Fatalf("stage log: %v", lerr)
			}
			if len(log) != 0 {
				t.Errorf("stage_log has %d row(s) after a refused advance, want 0 — "+
					"a refused advance must not record evidence", len(log))
			}
		})
	}
}

// TestDesignAdvanceAcceptedWithMatrixSection is the other half of criterion 2:
// the SAME evidence plus a matrix heading passes. Same fixture, one added
// section — so nothing but the heading can explain the change in verdict.
func TestDesignAdvanceAcceptedWithMatrixSection(t *testing.T) {
	for _, class := range []string{"concurrent", "destructive"} {
		t.Run(class, func(t *testing.T) {
			st, ctx := classedTask(t, class)
			task, err := st.AdvanceStage(ctx, 1, "design", matrixEvidence)
			if err != nil {
				t.Fatalf("advance to design WITH a matrix section: %v", err)
			}
			if task.Stage != "design" {
				t.Errorf("stage = %q, want design", task.Stage)
			}
		})
	}
}

// TestReclassifyingBeforeTheAdvanceClearsTheObligation pins the escape hatch the
// refusal's `next` points at, and the reason it works: AdvanceStage reads
// risk_class FRESH inside its own transaction rather than from a value cached at
// task_create. Without that, the refusal would be a dead end — and mago has no
// human channel to appeal to.
func TestReclassifyingBeforeTheAdvanceClearsTheObligation(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")
	if _, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence); !errors.Is(err, ErrNoMatrix) {
		t.Fatalf("precondition: want ErrNoMatrix, got %v", err)
	}
	pure := "pure"
	if _, err := st.UpdateTask(ctx, 1, nil, nil, nil, &pure); err != nil {
		t.Fatalf("reclassify to pure: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence); err != nil {
		t.Fatalf("advance after reclassifying to pure: %v — the gate must re-read the class, "+
			"or a mis-classified task can never advance", err)
	}
}

// --- The gate does NOT fire ---------------------------------------------

// TestUnclassedAndPureDesignAdvanceUnchanged is acceptance criterion 3: a task
// with no class, and one classed 'pure', advance to design on exactly today's
// terms — matrix-less evidence and all.
func TestUnclassedAndPureDesignAdvanceUnchanged(t *testing.T) {
	for _, class := range []string{"", "pure"} {
		name := class
		if name == "" {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			st, ctx := classedTask(t, class)
			task, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence)
			if err != nil {
				t.Fatalf("advance to design with risk_class %q: %v — unset and pure gate NOTHING", class, err)
			}
			if task.Stage != "design" {
				t.Errorf("stage = %q, want design", task.Stage)
			}
		})
	}
}

// TestMatrixGateFiresOnlyAtTheDesignAdvance pins the `to == "design"` conjunct
// the design evidence called load-bearing. A concurrent task's design→red,
// red→green and green→red advances carry TEST OUTPUT — there is no matrix in a
// `--- FAIL: TestX` block and there should not be. A gate that dropped the `to`
// check would deadlock every risk-classed task at its second advance, and no
// other test in this suite would notice, because every other task is unclassed.
func TestMatrixGateFiresOnlyAtTheDesignAdvance(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")

	if _, err := st.AdvanceStage(ctx, 1, "design", matrixEvidence); err != nil {
		t.Fatalf("advance to design: %v", err)
	}
	// Each of these carries evidence with no matrix in it, which is correct for
	// what the stage claims.
	for _, step := range []struct{ to, evidence string }{
		{"red", "--- FAIL: TestShutdownYieldsToClaimedDelete\n    remove_files_test.go:425: a delete asked during shutdown must yield nil"},
		{"green", "ok mariovisnjic/go-torrent 117.141s — full -race suite green"},
		{"red", "--- FAIL: TestShutdownRefusalRepeats — the second delete must be refused too"},
	} {
		task, err := st.AdvanceStage(ctx, 1, step.to, step.evidence)
		if err != nil {
			t.Fatalf("advance to %q on a concurrent task: %v — the matrix gate must fire ONLY at "+
				"to_stage=design; test output has no matrix and needs none", step.to, err)
		}
		if task.Stage != step.to {
			t.Errorf("stage = %q, want %q", task.Stage, step.to)
		}
	}
}

// TestClassifyingAfterTheDesignAdvanceRefusesNothing states the boundary a
// reader may reasonably expect the other way: the gate is evaluated AT the
// advance and stores no obligation, so classifying a task mid-flight does not
// retroactively invalidate a design that already landed.
func TestClassifyingAfterTheDesignAdvanceRefusesNothing(t *testing.T) {
	st, ctx := classedTask(t, "")
	if _, err := st.AdvanceStage(ctx, 1, "design", noMatrixEvidence); err != nil {
		t.Fatalf("advance to design unclassed: %v", err)
	}
	concurrent := "concurrent"
	if _, err := st.UpdateTask(ctx, 1, nil, nil, nil, &concurrent); err != nil {
		t.Fatalf("classify after the fact: %v", err)
	}
	if _, err := st.AdvanceStage(ctx, 1, "red", "--- FAIL: TestX"); err != nil {
		t.Fatalf("advance to red after a late classification: %v — the gate keys on the ADVANCE, "+
			"not on a stored obligation", err)
	}
}

// TestIllegalTransitionOutranksTheMatrixGate pins the ORDER of the two checks. A
// plan→green skip is a stage skip whatever the evidence says, and reporting it
// as a missing matrix would send the caller to fix the wrong thing.
func TestIllegalTransitionOutranksTheMatrixGate(t *testing.T) {
	st, ctx := classedTask(t, "concurrent")
	_, err := st.AdvanceStage(ctx, 1, "green", noMatrixEvidence)
	if !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("plan→green on a concurrent task: err = %v, want ErrIllegalTransition", err)
	}
	if errors.Is(err, ErrNoMatrix) {
		t.Error("a stage skip was reported as a missing matrix — the caller would fix the wrong thing")
	}
}

// TestLaneGateOutranksTheMatrixGate keeps the existing first gate first: a task
// with no lane is refused for the lane, not for the matrix, whatever its class.
// The lane is the enforced FIRST step of every task (0007_lane_gate.sql).
func TestLaneGateOutranksTheMatrixGate(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "no lane", "", "", "", "concurrent"); err != nil {
		t.Fatalf("create task: %v", err)
	}
	_, err = st.AdvanceStage(ctx, 1, "design", noMatrixEvidence)
	if !errors.Is(err, ErrNoLane) {
		t.Fatalf("laneless concurrent task: err = %v, want ErrNoLane", err)
	}
}
