package dashboard

import (
	"context"
	"path/filepath"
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

// laneServer builds a one-lane dashboard with an explicit task name, subject,
// and a stubbed diff — so a test can compose two states whose fingerprint
// inputs would alias under an unescaped delimiter.
func laneServer(t *testing.T, name, subject, diff string) *Server {
	t.Helper()
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, subject, "", name, "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-"+name, "/tmp/wt/1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	s := New(st)
	s.diff = func(string) ([]fileDiff, []fileErr, error) { return parseUnifiedDiff(diff), nil, nil }
	return s
}

// TestFingerprintNoDelimiterAliasing (task 8, finding 2): free-text fields in
// the ETag hash input must be escaped, so no value carrying the pipe/newline
// delimiter can alias a field boundary. These two states differ only in where
// the "b" sits — subject vs diff — yet without escaping both hash to
// "…|same|a|b|c", colliding to the same fingerprint.
func TestFingerprintNoDelimiterAliasing(t *testing.T) {
	a := laneServer(t, "same", "a", "b|c")
	b := laneServer(t, "same", "a|b", "c")

	fpA, err := a.snapshot()
	if err != nil {
		t.Fatalf("snapshot a: %v", err)
	}
	fpB, err := b.snapshot()
	if err != nil {
		t.Fatalf("snapshot b: %v", err)
	}
	if fpA.FP == fpB.FP {
		t.Error("distinct lane states aliased to the same fingerprint — a delimiter in a free-text field is not escaped")
	}
}
