package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// TestReviseBannerExcludesSupersededFail (task 8, finding 1): the revise
// banner must show only the fail reports the decision actually rested on —
// those at the decision's stage head. A fail recorded at an earlier head and
// then superseded by a same-round re-report after the code moved is stale and
// must not render as a denial.
func TestReviseBannerExcludesSupersededFail(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	// Round 1 at the first head: security fails.
	report(t, st, "security", "fail", "superseded security fail")
	report(t, st, "validity", "pass", "ok")
	report(t, st, "coverage", "pass", "ok")

	// The code moves within the same round (no decision yet), then the round
	// is re-reported at the new head — security is fixed, coverage now fails.
	advance(t, st, "red", "green")
	driftPass(t, st)
	report(t, st, "security", "pass", "fixed on the new code")
	report(t, st, "validity", "pass", "ok")
	report(t, st, "coverage", "fail", "operative coverage fail")
	report(t, st, "refuter", "pass", "tried and could not")
	consolidateStore(t, st, "revise")
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix coverage", store.RoundMeta{}); err != nil {
		t.Fatalf("close revise: %v", err)
	}
	premortem(t, st, "pass") // task 142's gate: the loop-back needs one first
	advance(t, st, "red")    // the loop-back the banner explains

	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if !strings.Contains(body, "operative coverage fail") {
		t.Error("banner should show the fail the decision rested on")
	}
	if strings.Contains(body, "superseded security fail") {
		t.Error("banner must not show a fail superseded by a same-round re-report at a later head")
	}
}
