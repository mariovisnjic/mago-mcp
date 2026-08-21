package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// These tests pin the all-tasks overview (task 109): a new /tasks route that
// reuses store.ListTasks(ctx, "") to render EVERY task — including the
// pending/completed/abandoned tasks the lane-only view never shows — with a
// client-side state filter, newest-first, and no per-task git diff. They are
// white-box (package dashboard) like the sibling render tests so they can stub
// the diff func. Written RED before the route exists: today /tasks hits the
// default 404, so getTasksBody's 200 assertion fails.

// Distinct subjects so the list assertions can grep an exact, collision-free
// string per task.
const (
	pendingSubject   = "pending overview target"
	abandonedSubject = "abandoned overview target"
)

// getTasksBody drives GET /tasks and returns the body, failing on any non-200.
// This is the runtime RED boundary: the route does not exist yet, so today the
// request 404s and every /tasks test fails here.
func getTasksBody(t *testing.T, s *Server) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tasks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tasks = %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

// newStoreThreeStates builds a store with one task in each of the three ungated
// states the overview must surface: in_progress (task 1, a real lane, via
// newStoreWithLane), pending (task 2, CreateTask only), and abandoned (task 3,
// CreateTask then UpdateTask). completed is intentionally omitted — it is
// heavily gated (CHECK stage='green' + review/verify/drift triggers) and the
// criteria only need the filter MARKUP to cover it, not a real completed row.
func newStoreThreeStates(t *testing.T) *store.Store {
	t.Helper()
	st := newStoreWithLane(t) // task 1: "Dashboard me", in_progress lane
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, pendingSubject, "", "", "", ""); err != nil { // task 2, pending
		t.Fatalf("create pending task: %v", err)
	}
	if _, err := st.CreateTask(ctx, abandonedSubject, "", "", "", ""); err != nil { // task 3
		t.Fatalf("create abandoned task: %v", err)
	}
	abandoned := "abandoned"
	if _, err := st.UpdateTask(ctx, 3, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task 3: %v", err)
	}
	return st
}

// C1: the overview lists every task, including the pending and abandoned ones
// the lanes view filters out (ListLanes keeps only in_progress lanes).
func TestTasksOverviewListsAllStates(t *testing.T) {
	s := New(newStoreThreeStates(t))
	noDiff(s)
	body := getTasksBody(t, s)
	for _, want := range []string{
		"Dashboard me",       // task 1, in_progress (the lanes view shows this one)
		pendingSubject, "#2", // task 2, pending — invisible to the lanes view
		abandonedSubject, "#3", // task 3, abandoned — invisible to the lanes view
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview missing %q", want)
		}
	}
}

// C2: the markup the client-side filter needs — a control per state plus "all",
// and each rendered row tagged with its status as data-state. httptest runs no
// JS, so we assert the markup that makes filtering work, not the behavior.
func TestTasksOverviewFilterControls(t *testing.T) {
	s := New(newStoreThreeStates(t))
	noDiff(s)
	body := getTasksBody(t, s)
	for _, want := range []string{
		`data-filter="all"`,
		`data-filter="pending"`,
		`data-filter="in_progress"`,
		`data-filter="completed"`,
		`data-filter="abandoned"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("filter controls missing %q", want)
		}
	}
	// The three rows present in the fixture each carry their status; completed
	// has a control but no row here.
	for _, want := range []string{
		`data-state="in_progress"`,
		`data-state="pending"`,
		`data-state="abandoned"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("row markup missing %q", want)
		}
	}
}

// C3 (preserved-behavior guard): adding the /tasks route must not alter the
// lanes view. GET / still renders the lane anchor and the side-by-side columns.
// This PASSES today; the existing suite (TestDashboardRendersSideBySide,
// TestFragmentETag, statusline_test.go, …) is the real regression guard.
func TestTasksRouteDoesNotAlterLanes(t *testing.T) {
	s := New(newStoreWithLane(t))
	s.diff = func(string) ([]fileDiff, []fileErr, error) {
		return parseUnifiedDiff("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n"), nil, nil
	}
	body := getBody(t, s) // GET /
	for _, want := range []string{
		`id="lane-1"`,      // the anchor dashboard_url deep links point at
		`class="side old"`, // side-by-side columns still rendered
		`class="side new"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lanes view (/) missing %q — the overview route must not alter it", want)
		}
	}
}

// C4: the overview is a summary list, not a lane detail — it must never go
// through snapshot()/the per-task git diff. Install a counting diff stub and
// assert it is never called.
func TestTasksOverviewCarriesNoDiff(t *testing.T) {
	s := New(newStoreWithLane(t))
	calls := 0
	s.diff = func(string) ([]fileDiff, []fileErr, error) {
		calls++
		return nil, nil, nil
	}
	_ = getTasksBody(t, s)
	if calls != 0 {
		t.Errorf("overview invoked the per-task diff %d time(s); it must carry no diff", calls)
	}
}

// C5: the subject flows through html/template auto-escaping (no template.HTML),
// so an injected <script> renders inert; and the page is self-contained (no
// external asset URLs — only relative /#lane-N deep links).
func TestTasksOverviewEscapesSubject(t *testing.T) {
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.CreateTask(context.Background(), `<script>alert(1)</script>`, "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getTasksBody(t, s)

	if strings.Contains(body, `<script>alert(1)</script>`) {
		t.Error("raw <script>alert(1)</script> present — the subject was not auto-escaped")
	}
	if !strings.Contains(body, `&lt;script&gt;alert(1)&lt;/script&gt;`) {
		t.Error("escaped subject missing — expected html/template auto-escaping")
	}
	// Self-contained: the embedded page has no external asset pipeline, so no
	// http(s) src/href may appear — only relative /#lane-N links.
	if strings.Contains(body, "http://") || strings.Contains(body, "https://") {
		t.Error("overview references an external asset URL; it must be self-contained")
	}
}

// TestTasksLinkThrough (Q6): only a lane row (worktree_path != "") deep-links to
// its lane view; pending/abandoned rows have no lane and link nowhere.
func TestTasksLinkThrough(t *testing.T) {
	s := New(newStoreThreeStates(t))
	noDiff(s)
	body := getTasksBody(t, s)
	if !strings.Contains(body, `/#lane-1`) {
		t.Error("in_progress lane row should deep-link to /#lane-1")
	}
	if strings.Contains(body, `/#lane-2`) {
		t.Error("pending row (no lane) must not link to a lane anchor")
	}
	if strings.Contains(body, `/#lane-3`) {
		t.Error("abandoned row (no lane) must not link to a lane anchor")
	}
}

// TestTasksNoDeepLinkForClosedLane pins task 87 (item 10) on the dashboard side.
// TestTasksLinkThrough above only covers rows that NEVER had a lane. This covers
// the defect's actual shape: a task that HAD a lane (worktree_path set at
// StartLane, never cleared) and then left in_progress. The taskrow template
// (dashboard.go:437) gates the /#lane-N deep-link on .Task.WorktreePath alone,
// so such a task renders an anchor pointing at a lane the lanes page (/) does
// not show — ListLanes filters in_progress — a DANGLING link. RED until the
// template switches to .Task.LaneOpen (worktree_path AND in_progress).
func TestTasksNoDeepLinkForClosedLane(t *testing.T) {
	st := newStoreWithLane(t) // task 1: "Dashboard me", lane started, in_progress
	abandoned := "abandoned"
	if _, err := st.UpdateTask(context.Background(), 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task 1: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getTasksBody(t, s)
	if strings.Contains(body, `/#lane-1`) {
		t.Error("abandoned task (closed lane) rendered a /#lane-1 deep-link — the anchor does not exist on the lanes page (ListLanes filters in_progress), so the link dangles")
	}
}
