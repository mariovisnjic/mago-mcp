package tools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 155 (context diet), AC2: the matrix-recognizer shape spec collapses
// from ~6 hand-copied sites (tools.go:291/315/343, task_create.go:19,
// task_update.go:27, task_advance.go:49-69) into ONE constant,
// matrixRecognizerSpec (internal/tools/matrixspec.go), mirroring
// store.DefaultTerminationRule's "one constant, substituted in ONE place"
// pattern (internal/store/review.go:48-58: "Restated in a jsonschema tag or a
// tool description it would drift from the text actually returned —
// tools.greenCloseProtocol is the same constant for the same reason") and
// tools.greenCloseProtocol's own placement (internal/tools/green_next.go:7,
// same package as its call sites). Each full-substitution site below must
// draw from the SAME string instead of restating it, so the description a
// caller reads UP FRONT and the refusal it gets on failure can never
// independently drift (findings 254/255/265/266 in riskclass_test.go are the
// history of exactly that kind of drift happening to the recognizer's own
// regex vs. its hand-copied prose).
//
// RED: matrixRecognizerSpec does not exist yet — internal/tools/matrixspec.go
// is not written — so this file does not compile and `go test
// ./internal/tools/...` build-fails naming the missing symbol. That is the
// expected RED signal for introducing a new symbol via TDD in this codebase:
// internal/store/riskclass_test.go's own history introduced
// HasMatrixSection/RequiresMatrix/ErrNoMatrix the same way, test-first
// against symbols that did not exist yet.

// advertisedToolDescriptions connects an in-memory MCP client/server pair —
// the same wiring tests/bounded_reads_test.go's advertised() helper uses from
// outside the package — and returns each tool's Description by name. Built
// locally (not shared with tests/) because tests/ cannot see the unexported
// matrixRecognizerSpec this file asserts against; only a test IN package
// tools can name it.
func advertisedToolDescriptions(t *testing.T) map[string]string {
	t.Helper()
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := NewServer(st, nil).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { ss.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "matrixspec-test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	out := map[string]string{}
	for _, tool := range res.Tools {
		out[tool.Name] = tool.Description
	}
	return out
}

// TestTaskCreateDescriptionUsesTheSharedMatrixSpec is AC2's first
// full-substitution site: task_create's description (tools.go:291 today,
// which hand-writes the (a)/(b)/(c) shape enumeration inline) must draw it
// from matrixRecognizerSpec instead.
func TestTaskCreateDescriptionUsesTheSharedMatrixSpec(t *testing.T) {
	desc, ok := advertisedToolDescriptions(t)["task_create"]
	if !ok {
		t.Fatalf("task_create is not advertised")
	}
	if !strings.Contains(desc, matrixRecognizerSpec) {
		t.Errorf("task_create's description does not contain matrixRecognizerSpec verbatim — "+
			"it must be substituted, not restated\ngot: %s", desc)
	}
}

// TestTaskAdvanceDescriptionUsesTheSharedMatrixSpec is AC2's second
// full-substitution site: task_advance's description (tools.go:343 today).
func TestTaskAdvanceDescriptionUsesTheSharedMatrixSpec(t *testing.T) {
	desc, ok := advertisedToolDescriptions(t)["task_advance"]
	if !ok {
		t.Fatalf("task_advance is not advertised")
	}
	if !strings.Contains(desc, matrixRecognizerSpec) {
		t.Errorf("task_advance's description does not contain matrixRecognizerSpec verbatim — "+
			"it must be substituted, not restated\ngot: %s", desc)
	}
}

// classedTaskWithLane builds a task classed concurrent, with an open lane, so
// task_advance(to_stage=design) is reachable and the no-matrix refusal fires
// against evidence carrying no matrix section — the same setup shape
// reround_test.go's twoPriorRevises uses (store's exported writers directly;
// no shared tools-package harness exists, so each test file builds its own).
func classedTaskWithLane(t *testing.T) (*handlers, context.Context) {
	t.Helper()
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "matrix spec probe", "", "", "", "concurrent"); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-lane", "/tmp/lane-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	return &handlers{store: st}, ctx
}

// TestNoMatrixRefusalPointsAtTheSharedMatrixSpec is task 156 (AC1/AC2)'s
// SURGICAL replacement of the old TestNoMatrixRefusalUsesTheSharedMatrixSpec,
// which required the no-matrix refusal's `next` to CONTAIN matrixRecognizerSpec
// verbatim — task 155's fix for the pre-task-155 world, where task_advance's
// own description did NOT yet carry the spec in full. It does now
// (TestTaskAdvanceDescriptionUsesTheSharedMatrixSpec above, unchanged by this
// task), so repeating all ~772 bytes of it again on every refusal is exactly
// the "static next guidance" waste task 156 measures: the description is
// paid once per session (an MCP client fetches tools/list once), the
// refusal fires potentially many times.
//
// The anti-drift guarantee the old test encoded does NOT weaken: it was
// never really about the REFUSAL restating the spec — it was about there
// being exactly ONE spelling of the spec anywhere a caller can read it. That
// guarantee now lives entirely in the description-pinning tests above
// (TestTaskCreateDescriptionUsesTheSharedMatrixSpec,
// TestTaskAdvanceDescriptionUsesTheSharedMatrixSpec), which are the actual
// single source of truth and are untouched by this change. A refusal that
// merely POINTS at the description cannot drift from it the way a
// restatement could — there is nothing left to restate.
func TestNoMatrixRefusalPointsAtTheSharedMatrixSpec(t *testing.T) {
	h, ctx := classedTaskWithLane(t)
	res, _, err := h.taskAdvance(ctx, nil, taskAdvanceInput{
		TaskID: 1, ToStage: "design", Evidence: "ROOT CAUSE: no matrix section anywhere in this evidence.",
	})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); ok {
		t.Fatalf("advance with no matrix section was accepted: %v", env)
	}
	if env["reason"] != "no-matrix" {
		t.Fatalf("reason = %v, want no-matrix: %v", env["reason"], env)
	}
	next, _ := env["next"].(string)
	if strings.Contains(next, matrixRecognizerSpec) {
		t.Errorf("the no-matrix refusal's `next` still restates matrixRecognizerSpec verbatim (%d bytes) — "+
			"task 156: it should POINT at task_advance's own description (which already carries it in full, "+
			"paid once per session), not pay the spec's bytes again on every refusal\ngot: %s",
			len(matrixRecognizerSpec), next)
	}
	if !strings.Contains(strings.ToLower(next), "description") {
		t.Errorf("the no-matrix refusal's `next` does not point the caller at task_advance's own description "+
			"for the accepted shapes: %q", next)
	}
	if n := len(next); n > MaxNextBytes {
		t.Errorf("the no-matrix refusal's `next` is %d bytes, over the %d-byte next-text budget "+
			"(task 156, AC1): %q", n, MaxNextBytes, next)
	}
}

// TestMatrixRecognizerSpecStatesTheSpaceAfterHashRequirement is round 2's red
// test for round 1's refuter finding (endorsed by the consolidator,
// review_close'd as revise): matrixRecognizerSpec dropped the CommonMark
// "space after the #s is required" clause that the pre-155 hand-written text
// carried at all 3 call sites — CLAUDE.md's risk-class bullet states it in
// full: "the space after the #s is required — CommonMark, so `#State matrix`
// is a paragraph". This is not a style nicety: the gate regex itself
// (internal/store/riskclass.go:231's ATX-heading branch,
// `#{1,6}[ \t]+[^\n]*\bmatrix\b`) requires one-or-more real whitespace after
// the `#`s, so a caller who writes `#State matrix` with no space gets
// refused — but the constant's own prose never says so today, leaving a
// caller who reads the description or the no-matrix refusal with no way to
// know shape (a) needs that space.
//
// This checks matrixRecognizerSpec's OWN content, not cross-site agreement:
// the 3 tests above only prove every call site draws the same string
// verbatim (TestTaskCreateDescriptionUsesTheSharedMatrixSpec et al.) — a
// no-drift-between-sites check that stays true regardless of whether the
// constant's content is itself accurate. This test is the one that can
// fail on the constant's content alone.
//
// RED: matrixRecognizerSpec's current text (internal/tools/matrixspec.go)
// has no mention of the space requirement, so this fails now.
func TestMatrixRecognizerSpecStatesTheSpaceAfterHashRequirement(t *testing.T) {
	if !strings.Contains(matrixRecognizerSpec, "space after the #s is required") {
		t.Errorf("matrixRecognizerSpec does not state the CommonMark space-after-# "+
			"requirement for heading shape (a) — a caller has no way to know "+
			"\"#State matrix\" (no space) is refused\ngot: %s", matrixRecognizerSpec)
	}
}
