package dashboard

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// Task 142, acceptance criterion 5 (Addendum 1 §3, human decision): a lane
// sitting in the post-revise / pre-pre-mortem window renders a distinct chip,
// and the chip clears once the pre-mortem lands at the head.
//
// Why it matters: the red-advance refusal exists only in a tool reply, so
// without a chip a lane BLOCKED on a missing pre-mortem is visually identical
// to a lane mid-work. The chip block already renders in exactly this window
// (progress.go:101 — green, drift passed, not shipped), so this is the cheapest
// possible signal.
//
// Reading of "clears": the pending state clears and the recorded verdict takes
// its place, matching the checker-chip vocabulary (pass | fail | pending |
// stale) the block already speaks. A chip that vanished entirely would satisfy
// the AC's letter but drop the record from the page, which is the opposite of
// what the dashboard is for.

// premortemLaneStore is newStoreWithLane plus the database path, which the raw
// pre-mortem insert below needs. The insert is raw because this package cannot
// reach store's unexported handle, and because a chip test should depend on the
// ROW rather than on whatever writer put it there.
func premortemLaneStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	st, err := store.OpenForTest(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "Premortem me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-premortem-me", "/tmp/wt/task-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	return st, path
}

// revisedLane drives the fixture task to the between-rounds window: green,
// drift passed, a full roster, a consolidation, and a revise close. The head
// does not move — a revise writes no stage_log row — which is what makes the
// window renderable at all.
func revisedLane(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "no findings")
	}
	consolidateStore(t, st, "revise")
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "fix the ordering before the next round", store.RoundMeta{}); err != nil {
		t.Fatalf("close revise: %v", err)
	}
}

// insertPremortemRow writes one pre-mortem at the task's current head over a
// second handle. Column list per migration 0026.
func insertPremortemRow(t *testing.T, path, verdict string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open raw handle: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		INSERT INTO premortems (task_id, round, verdict, sketch, report, stage_log_id)
		VALUES (1,
		        (SELECT COUNT(*) + 1 FROM review_decisions WHERE task_id = 1),
		        ?,
		        '1 lock mu; 2 mark(); 3 if stopped -> unmark, refuse; 4 Add(1)',
		        'attacked the ordering; step 3 above step 2 shadows a live claimed delete',
		        (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = 1))`, verdict); err != nil {
		t.Fatalf("insert premortem row: %v", err)
	}
}

// D1: the chip renders pending while the lane is blocked, then carries the
// verdict once the pre-mortem lands.
func TestPremortemChipPendingThenVerdict(t *testing.T) {
	st, path := premortemLaneStore(t)
	revisedLane(t, st)
	s := New(st)
	noDiff(s)

	body := getBody(t, s)
	if !strings.Contains(body, `<span class="checker pending">premortem</span>`) {
		t.Error("a lane blocked on a missing pre-mortem should render a pending premortem chip")
	}

	insertPremortemRow(t, path, "fail")

	body = getBody(t, s)
	if strings.Contains(body, `<span class="checker pending">premortem</span>`) {
		t.Error("the pending premortem chip should clear once the pre-mortem lands at the head")
	}
	if !strings.Contains(body, `<span class="checker fail">premortem</span>`) {
		t.Error("the premortem chip should carry the recorded verdict once it lands")
	}
}

// D2: the chip is scoped to the window. An ordinary round mid-review has no
// revise pending, so no premortem chip may appear — otherwise every lane grows
// a permanent chip for a step it never owes. GREEN PIN for the negative half.
func TestNoPremortemChipWithoutPendingRevise(t *testing.T) {
	st, _ := premortemLaneStore(t)
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "no findings")
	}
	s := New(st)
	noDiff(s)

	if body := getBody(t, s); strings.Contains(body, ">premortem<") {
		t.Error("a lane with no revise pending must not render a premortem chip")
	}
}

// D3: the chip is rendered state, so a pre-mortem landing must bust the
// no-flicker fingerprint — the precedent every other review event follows
// (TestFragmentETagChangesOnConsolidation). Without this the chip would render
// correctly only after some unrelated change forced a redraw.
func TestFragmentETagChangesOnPremortem(t *testing.T) {
	st, path := premortemLaneStore(t)
	revisedLane(t, st)
	s := New(st)
	noDiff(s)

	etag := getFragmentETag(t, s)
	insertPremortemRow(t, path, "pass")
	if getFragmentETag(t, s) == etag {
		t.Error("fingerprint unchanged after a pre-mortem landed — the chip would not redraw")
	}
}
