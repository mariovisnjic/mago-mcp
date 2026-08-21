package tests

import (
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests pin the green-stage `next` hint to the close protocol (task 33):
// after green the next move is the review round — review_scope, drift_check,
// the checker reports, review_consolidate, review_close — with back-to-'red'
// as the alternative, never a claim that completion is unlocked. That wording
// belongs to the reply of the ship decision (review_close), and the
// review-gate refusal on task_update names the full protocol, not the stale
// short list. Written before the implementation, per the workflow.

// toGreenEnv is toGreen returning the green-advance envelope, so tests can
// assert on the hint the caller actually sees at green.
func toGreenEnv(t *testing.T, cs *mcp.ClientSession, id float64) map[string]any {
	t.Helper()
	startLane(t, cs, id)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "red", "evidence": "failing"})
	return callEnvelope(t, cs, "task_advance", map[string]any{"task_id": id, "to_stage": "green", "evidence": "passing"})
}

// assertNextWalksProtocol asserts a green-advance next names every step of
// the close protocol plus the back-to-'red' alternative, and does not claim
// completion is unlocked (no ship exists at the current head).
func assertNextWalksProtocol(t *testing.T, env map[string]any) {
	t.Helper()
	next, _ := env["next"].(string)
	for _, want := range []string{"review_scope", "drift_check", "review_report", "review_consolidate", "review_close", "'red'"} {
		if !strings.Contains(next, want) {
			t.Errorf("green next should name %q, got %q", want, next)
		}
	}
	if strings.Contains(next, "completion is unlocked") {
		t.Errorf("green next must not claim completion is unlocked, got %q", next)
	}
}

func TestGreenNextWalksCloseProtocol(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	green := toGreenEnv(t, cs, 1)
	assertNextWalksProtocol(t, green)
}

// TestGreenNextIgnoresStaleShip: a ship made at an old head is void after the
// next stage move, so the second green's hint must walk the protocol again —
// not flip to completion-unlocked on the strength of a stale ship.
func TestGreenNextIgnoresStaleShip(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	reviewAndShip(t, cs, 1)

	// New work lands after the ship: another red→green cycle.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fail 2"})
	green := callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "pass 2"})
	assertNextWalksProtocol(t, green)
}

// TestReviewCloseShipSaysCompletionUnlocked: the completion-unlocked wording
// moves to the one reply where it is true — the ship decision. Inlines the
// close protocol because reviewAndShip doesn't return the close envelope.
func TestReviewCloseShipSaysCompletionUnlocked(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	driftPass(t, cs, 1)
	for _, checker := range store.ValidCheckers {
		env := callEnvelope(t, cs, "review_report", map[string]any{
			"task_id": 1, "checker": checker, "verdict": "pass", "report": "no findings"})
		if env["ok"] != true {
			t.Fatalf("review_report %s not ok: %v", checker, env)
		}
	}
	env := callEnvelope(t, cs, "review_consolidate", map[string]any{
		"task_id": 1, "proposal": "ship", "report": "no findings across the roster; nothing to screen"})
	if env["ok"] != true {
		t.Fatalf("review_consolidate not ok: %v", env)
	}
	verifyPass(t, cs, 1)
	closed := callEnvelope(t, cs, "review_close", map[string]any{
		"task_id": 1, "decision": "ship", "notes": "all three checkers pass"})
	if closed["ok"] != true {
		t.Fatalf("review_close not ok: %v", closed)
	}
	next, _ := closed["next"].(string)
	for _, want := range []string{"completion", "task_update status=completed", "unlocked"} {
		if !strings.Contains(next, want) {
			t.Errorf("close-ship next should say %q, got %q", want, next)
		}
	}
}

// TestTaskUpdateReviewGateNamesFullProtocol: the review-gate refusal steers
// the caller through the whole close protocol — scope declaration, drift
// check, consolidation — not just reports-then-close.
func TestTaskUpdateReviewGateNamesFullProtocol(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	toGreen(t, cs, 1)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if env["ok"] != false || env["reason"] != "review-gate" {
		t.Fatalf("complete without review: want review-gate, got: %v", env)
	}
	next, _ := env["next"].(string)
	for _, want := range []string{"review_scope", "drift_check", "review_consolidate"} {
		if !strings.Contains(next, want) {
			t.Errorf("review-gate next should name %q, got %q", want, next)
		}
	}
}
