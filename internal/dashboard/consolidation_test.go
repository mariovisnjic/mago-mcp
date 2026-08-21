package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// These tests define the consolidator's chip on the lane timeline: the
// fourth seat renders alongside the checker chips — pending until its
// proposal lands, then the proposal itself (ship | revise), and stale when
// the code moved since. Written before the implementation, per the workflow.

// consolidateStore records a consolidation for task 1 via the store API.
func consolidateStore(t *testing.T, st *store.Store, proposal string) {
	t.Helper()
	if _, _, err := st.RecordConsolidation(context.Background(), 1, proposal, "FP screen applied"); err != nil {
		t.Fatalf("record consolidation: %v", err)
	}
}

func TestConsolidatorChipPendingUntilProposal(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "no findings")
	}
	s := New(st)
	noDiff(s)

	body := getBody(t, s)
	if !strings.Contains(body, `<span class="checker pending">consolidator</span>`) {
		t.Error("consolidator chip should render pending before a proposal lands")
	}

	consolidateStore(t, st, "ship")
	body = getBody(t, s)
	if !strings.Contains(body, `<span class="checker ship">consolidator</span>`) {
		t.Error("consolidator chip should carry the recorded proposal (ship)")
	}
}

func TestConsolidatorChipStaleAfterCodeMoved(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "no findings")
	}
	consolidateStore(t, st, "ship")
	advance(t, st, "red", "green") // the code moved: proposal now stale
	driftPass(t, st)
	s := New(st)
	noDiff(s)

	body := getBody(t, s)
	if !strings.Contains(body, `<span class="checker stale">consolidator</span>`) {
		t.Error("consolidator chip should show stale after the code moved")
	}
}

// TestConsolidatorChipStaleAfterLateReport: a report landing after the
// consolidation (same head, via a reduced roster plus an extra report)
// supersedes it — the chip must drop back from the proposal to stale, not
// keep advertising a synthesis that never read the late report.
func TestConsolidatorChipStaleAfterLateReport(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	if _, err := st.RecordScope(ctx, 1, "3\t1\tinternal/store/store.go", "", "", "", store.ScopeOptions{}); err != nil {
		t.Fatalf("record small scope: %v", err)
	}
	report(t, st, "security", "pass", "no findings")
	report(t, st, "validity", "pass", "no findings")
	report(t, st, "refuter", "pass", "tried and could not")
	consolidateStore(t, st, "ship")
	report(t, st, "coverage", "fail", "case X uncovered") // the straggler
	s := New(st)
	noDiff(s)

	body := getBody(t, s)
	if !strings.Contains(body, `<span class="checker stale">consolidator</span>`) {
		t.Error("consolidator chip should show stale after a late report superseded it")
	}
	if strings.Contains(body, `<span class="checker ship">consolidator</span>`) {
		t.Error("consolidator chip must not keep the superseded proposal")
	}
}

// TestFragmentETagChangesOnConsolidation: the consolidation is rendered
// state, so it must bust the no-flicker fingerprint like any review event.
func TestFragmentETagChangesOnConsolidation(t *testing.T) {
	st := newStoreWithLane(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "no findings")
	}
	s := New(st)
	noDiff(s)

	etag := getFragmentETag(t, s)
	consolidateStore(t, st, "ship")
	if getFragmentETag(t, s) == etag {
		t.Error("fingerprint unchanged after a consolidation landed")
	}
}
