package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// The chips row follows the round's REQUIRED roster: a small-diff scope needs
// security + validity + refuter, so no coverage chip renders — the timeline
// shows exactly the seats the round is waiting on.
func TestChipsRenderRequiredRosterOnly(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	if _, err := st.RecordScope(context.Background(), 1, "3\t1\tmain.go", "", "", "", store.ScopeOptions{}); err != nil {
		t.Fatalf("record small scope: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="checker pending">security</span>`,
		`<span class="checker pending">validity</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("small-scope chips missing %q", want)
		}
	}
	if strings.Contains(body, `<span class="checker pending">coverage</span>`) {
		t.Error("coverage is not in the small roster — its chip should not render")
	}
}

// A leaf scope (roadmap step 34: additions-only, proven by a name_status
// declaration cross-checked against the numstat) needs validity + coverage +
// refuter — no security chip renders.
func TestChipsRenderLeafRoster(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	if _, err := st.RecordScope(context.Background(), 1, "112\t0\tpuzzles/day7.go", "A\tpuzzles/day7.go", "", "", store.ScopeOptions{}); err != nil {
		t.Fatalf("record leaf scope: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	for _, want := range []string{
		`<span class="checker pending">validity</span>`,
		`<span class="checker pending">coverage</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("leaf-scope chips missing %q", want)
		}
	}
	if strings.Contains(body, `<span class="checker pending">security</span>`) {
		t.Error("security is not in the leaf roster — its chip should not render")
	}
}
