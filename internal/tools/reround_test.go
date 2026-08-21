package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 108 (reround-cap), tool surface: review_close must map store's
// ErrReroundCap to a `reround-cap` refusal whose `next` NAMES THE COUNT and
// demands the human decision, and whose `issues` carries the machine-readable
// line. Empty notes are refused at the cap; non-empty notes unblock it.
//
// This is a runtime boundary, not a compile one: today (no cap) the third
// revise close SUCCEEDS through the existing tool surface, so the ok==false /
// reround-cap assertions fail at runtime — that is the RED evidence. The tool
// test drives setup through the store's exported writers (there is no shared
// tools-package harness; it is built the way the siblings build one) and
// exercises only review_close.

// twoPriorRevises builds a green task (id 1) with a lane and a passing drift
// check, closes two review rounds 'revise' through the store, and leaves round
// 3 fully closeable (roster reports + a consolidation) — the exact state the
// cap gates. Returns the handlers to drive review_close against.
func twoPriorRevises(t *testing.T) (*handlers, context.Context) {
	t.Helper()
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "cap me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-lane", "/tmp/lane-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	for _, s := range []string{"design", "red", "green"} {
		if _, err := st.AdvanceStage(ctx, 1, s, "evidence: "+s); err != nil {
			t.Fatalf("advance %s: %v", s, err)
		}
	}
	if _, err := st.RecordDrift(ctx, 1, "pass", "no drift"); err != nil {
		t.Fatalf("record drift: %v", err)
	}

	// Rounds 1 and 2 close revise; round 3 is set up but left open so the tool
	// call under test is the gated close.
	for i := 0; i < 3; i++ {
		for _, c := range store.ValidCheckers {
			if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
				t.Fatalf("round %d record %s: %v", i+1, c, err)
			}
		}
		if _, _, err := st.RecordConsolidation(ctx, 1, "revise", "one finding survives"); err != nil {
			t.Fatalf("round %d consolidation: %v", i+1, err)
		}
		if i < 2 {
			if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix it", store.RoundMeta{}); err != nil {
				t.Fatalf("revise close %d: %v", i+1, err)
			}
		}
	}
	return &handlers{store: st}, ctx
}

// decodeCloseReply pulls the JSON envelope out of a tool result — reviewClose
// returns the envelope serialized as the single TextContent (reply.Emit).
func decodeCloseReply(t *testing.T, res *mcp.CallToolResult, err error) map[string]any {
	t.Helper()
	if err != nil {
		t.Fatalf("reviewClose returned a transport error: %v", err)
	}
	if res == nil || len(res.Content) == 0 {
		t.Fatalf("reviewClose returned no content: %+v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	var env map[string]any
	if e := json.Unmarshal([]byte(tc.Text), &env); e != nil {
		t.Fatalf("unmarshal envelope: %v\n%s", e, tc.Text)
	}
	return env
}

// C2 (tool surface): the cap surfaces as `reround-cap`, and non-empty notes
// unblock it.
func TestReviewCloseRerroundCapSurfacing(t *testing.T) {
	t.Run("refused without notes names the count and demands the human decision", func(t *testing.T) {
		h, ctx := twoPriorRevises(t)

		res, _, err := h.reviewClose(ctx, nil, reviewCloseInput{TaskID: 1, Decision: "revise", Notes: ""})
		env := decodeCloseReply(t, res, err)

		if ok, _ := env["ok"].(bool); ok {
			t.Errorf("ok = true, want false — the third revise with empty notes must be refused: %v", env)
		}
		if reason, _ := env["reason"].(string); reason != "reround-cap" {
			t.Errorf("reason = %q, want \"reround-cap\"", reason)
		}
		next, _ := env["next"].(string)
		if !strings.Contains(next, "2") {
			t.Errorf("next does not name the count (2): %q", next)
		}
		if !strings.Contains(strings.ToLower(next), "human") {
			t.Errorf("next does not demand the human decision: %q", next)
		}
		// The ordinal is grammatical: n+1 == 3 must render "3rd", not "3th".
		if strings.Contains(next, "3th") || !strings.Contains(next, "3rd") {
			t.Errorf("next uses a malformed ordinal (want \"3rd\", not \"3th\"): %q", next)
		}
		if issues, _ := env["issues"].([]any); len(issues) == 0 {
			t.Errorf("issues is empty; the refusal must carry the machine-readable detail: %v", env)
		}
	})

	t.Run("allowed once notes record the human decision", func(t *testing.T) {
		h, ctx := twoPriorRevises(t)

		res, _, err := h.reviewClose(ctx, nil, reviewCloseInput{TaskID: 1, Decision: "revise", Notes: "human approved round 4"})
		env := decodeCloseReply(t, res, err)

		if ok, _ := env["ok"].(bool); !ok {
			t.Errorf("ok = false, want true — non-empty notes unblock the third revise: %v", env)
		}
	})
}
