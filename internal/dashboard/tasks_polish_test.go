package dashboard

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// These tests pin task 110 (dashboard /tasks polish), which layers three
// affordances onto the 109 overview, all on the same surface (dashboard.go
// templates + tasks.go):
//   - Item A: a reciprocal "all tasks →" link in the / (lanes) page header.
//   - Item B: a per-row project column + a <details> checkbox filter, the
//     project derived as filepath.Base(RepoPath) (empty → "unassigned").
//   - Item C: actionable-first ordering — Active {pending,in_progress} rows,
//     a separator, then Done {completed,abandoned}; the separator only when
//     BOTH groups are non-empty.
//
// They are white-box (package dashboard) like the sibling render tests so they
// reuse the noDiff stub and the getBody/getTasksBody helpers. Written RED before
// the implementation: today / has no /tasks link, /tasks has no project column,
// no <details> filter, no data-project on rows, and no separator.

// newStoreMultiRepo builds a store spanning three projects so the project column
// and the project filter (item B) have distinct keys to render: task 1 in the
// mago-mcp repo and task 2 in the go-torrent repo (both real in_progress lanes
// via StartLane), and task 3 with no repo at all (a pending, CreateTask-only
// task — the "unassigned" bucket). StartLane writes repo_path verbatim (only the
// branch is regex-checked), so the derived project is filepath.Base of each:
// "mago-mcp", "go-torrent", and "unassigned".
func newStoreMultiRepo(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "multi-repo task A", "", "", "", ""); err != nil { // task 1
		t.Fatalf("create task A: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-a", "/tmp/wt/1", "/home/mario/Code/Projects/mago-mcp"); err != nil {
		t.Fatalf("start lane A: %v", err)
	}
	if _, err := st.CreateTask(ctx, "multi-repo task B", "", "", "", ""); err != nil { // task 2
		t.Fatalf("create task B: %v", err)
	}
	if _, err := st.StartLane(ctx, 2, "mago/2-b", "/tmp/wt/2", "/home/mario/Code/Projects/go-torrent"); err != nil {
		t.Fatalf("start lane B: %v", err)
	}
	if _, err := st.CreateTask(ctx, "multi-repo task C", "", "", "", ""); err != nil { // task 3, pending, no repo
		t.Fatalf("create task C: %v", err)
	}
	return st
}

// TestLanesPageLinksToTasks (criterion 1 + 4): the / header renders the
// reciprocal "all tasks →" link to /tasks (RED today — the page header has no
// such link), and the page stays self-contained (no external asset URL).
func TestLanesPageLinksToTasks(t *testing.T) {
	s := New(newStoreWithLane(t))
	noDiff(s)
	body := getBody(t, s) // GET /
	if !strings.Contains(body, `href="/tasks"`) {
		t.Error(`lanes page (/) missing the reciprocal href="/tasks" link`)
	}
	if !strings.Contains(body, "all tasks") {
		t.Error(`lanes page (/) missing the "all tasks" link text`)
	}
	// Self-contained (criterion 4): the embedded page has no external asset
	// pipeline, so no absolute http(s) URL may appear — only relative links.
	if strings.Contains(body, "http://") || strings.Contains(body, "https://") {
		t.Error("lanes page references an external asset URL; it must be self-contained")
	}
}

// TestTasksStillLinksToLanes (criterion 2, preserved-behavior guard): 109's
// direction — the /tasks header links back to the lanes page (href="/#"). This
// PASSES today; it guards that the item-A/B/C rewrite of the tasks template does
// not drop the back-link.
func TestTasksStillLinksToLanes(t *testing.T) {
	s := New(newStoreThreeStates(t))
	noDiff(s)
	body := getTasksBody(t, s)
	if !strings.Contains(body, `href="/#"`) {
		t.Error(`/tasks page dropped the reciprocal href="/#" lanes link`)
	}
}

// TestTasksShowProjectColumn (criterion 5): each row shows its project derived
// from repo_path via filepath.Base, and a repo-less task shows "unassigned". RED
// today — the overview renders no project at all.
func TestTasksShowProjectColumn(t *testing.T) {
	s := New(newStoreMultiRepo(t))
	noDiff(s)
	body := getTasksBody(t, s)
	for _, want := range []string{"mago-mcp", "go-torrent", "unassigned"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview missing project label %q", want)
		}
	}
}

// TestTasksProjectFilterControls (criterion 6, task 115): the project filter is a
// native <select> listing the distinct projects as <option>s — each option's
// value is the project key the JS reads. RED against the pre-115 accordion, which
// rendered a <details>/checkbox control and no <select>.
func TestTasksProjectFilterControls(t *testing.T) {
	s := New(newStoreMultiRepo(t))
	noDiff(s)
	body := getTasksBody(t, s)
	if !strings.Contains(body, "<select") {
		t.Error("project filter <select> missing")
	}
	for _, name := range []string{"mago-mcp", "go-torrent", "unassigned"} {
		if !strings.Contains(body, `<option value="`+name+`"`) {
			t.Errorf(`project select missing <option value=%q>`, name)
		}
	}
}

// TestTasksProjectSelectNotAccordion (task 115): the select REPLACES the accordion
// — the /tasks page must no longer render the old <details> checkbox dropdown. A
// native <select multiple> is an always-visible listbox (not an accordion the user
// must expand), which is what the user asked for. RED against the pre-115 markup,
// which is a <details> full of checkboxes.
func TestTasksProjectSelectNotAccordion(t *testing.T) {
	s := New(newStoreMultiRepo(t))
	noDiff(s)
	body := getTasksBody(t, s)
	if !strings.Contains(body, "<select") {
		t.Error("project filter <select> missing")
	}
	if strings.Contains(body, "<details") {
		t.Error("/tasks still renders a <details> accordion; task 115 replaces the project filter with a <select>")
	}
	if strings.Contains(body, "checkbox") {
		t.Error("/tasks still renders project checkboxes; task 115 replaces them with <option>s")
	}
}

// TestTasksRowsCarryBothDataAttrs (criterion 7): every rendered row carries BOTH
// data-state and data-project (the AND-composition markup contract, since
// httptest runs no JS), and the two filter surfaces coexist — the state buttons
// AND the project <select> (task 115; pre-115 this was a checkbox dropdown).
func TestTasksRowsCarryBothDataAttrs(t *testing.T) {
	s := New(newStoreMultiRepo(t))
	noDiff(s)
	body := getTasksBody(t, s)

	// Scan every task-row opening tag (order-agnostic: assert both attrs are
	// present on each, not their order). The multi-repo fixture has three tasks.
	rowOpen := regexp.MustCompile(`<div class="task-row"[^>]*>`)
	rows := rowOpen.FindAllString(body, -1)
	if len(rows) != 3 {
		t.Fatalf("found %d task-row(s), want 3 (one per fixture task)", len(rows))
	}
	for _, row := range rows {
		if !strings.Contains(row, "data-state=") {
			t.Errorf("row %q missing data-state", row)
		}
		if !strings.Contains(row, "data-project=") {
			t.Errorf("row %q missing data-project", row)
		}
	}

	// Both filter surfaces are present so the script can AND them.
	if !strings.Contains(body, `data-filter="all"`) {
		t.Error("state filter buttons missing")
	}
	if !strings.Contains(body, "<select") {
		t.Error("project <select> filter missing")
	}
}

// TestTasksEscapesProject (criterion 8): the project name flows through
// html/template auto-escaping (no template.HTML) in BOTH the data-project
// attribute and the checkbox/label text.
//
// The payload is "/x/<script>alert(2)" — filepath.Base yields the slash-free
// basename "<script>alert(2)". (A path ending in a full "</script>" cannot be
// used: filepath.Base splits on the "/" inside the closing tag and returns just
// "script>", so the payload deliberately carries no closing tag.) StartLane
// writes repo_path verbatim, so the metacharacter basename reaches the template
// unfiltered; a correct handler renders it escaped as "&lt;script&gt;alert(2)".
func TestTasksEscapesProject(t *testing.T) {
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "escape target", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-esc", "/tmp/wt/esc", `/x/<script>alert(2)`); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getTasksBody(t, s)

	if strings.Contains(body, `<script>alert(2)`) {
		t.Error("raw <script>alert(2) present — the project name was not auto-escaped")
	}
	if !strings.Contains(body, `&lt;script&gt;alert(2)`) {
		t.Error("escaped project missing — expected html/template auto-escaping in the data-project attr and label")
	}
}

// TestTasksActionableFirstOrdering (criterion 9): on the default render, the
// actionable rows (pending + in_progress) precede the separator, and the
// done/abandoned group follows it. Asserted by body byte offsets. newStoreThree-
// States gives both groups non-empty (pending #2, in_progress #1, abandoned #3),
// so the separator is emitted. RED today — there is no separator element.
func TestTasksActionableFirstOrdering(t *testing.T) {
	s := New(newStoreThreeStates(t))
	noDiff(s)
	body := getTasksBody(t, s)

	sep := strings.Index(body, `class="separator"`)
	pending := strings.Index(body, pendingSubject) // task 2, pending — actionable
	active := strings.Index(body, "Dashboard me")  // task 1, in_progress — actionable
	done := strings.Index(body, abandonedSubject)  // task 3, abandoned — not actionable

	if sep < 0 {
		t.Fatalf(`no class="separator" element rendered; want the two-group divider`)
	}
	for name, idx := range map[string]int{"pending row": pending, "in_progress row": active, "abandoned row": done} {
		if idx < 0 {
			t.Fatalf("%s marker not found in body", name)
		}
	}
	// Actionable rows render BEFORE the separator…
	if pending >= sep {
		t.Errorf("pending row (%d) should precede the separator (%d)", pending, sep)
	}
	if active >= sep {
		t.Errorf("in_progress row (%d) should precede the separator (%d)", active, sep)
	}
	// …and the done/abandoned group renders AFTER it.
	if sep >= done {
		t.Errorf("separator (%d) should precede the abandoned row (%d)", sep, done)
	}
}

// TestTasksNoSeparatorWhenOneGroupEmpty (criterion 10, soon-to-be-meaningful
// guard): the separator is emitted ONLY when both groups are non-empty. Passes
// today (no separator exists at all); becomes meaningful at green (the divider
// must not dangle when one group is empty).
func TestTasksNoSeparatorWhenOneGroupEmpty(t *testing.T) {
	// (a) active-only: one in_progress lane, no done tasks → no divider.
	active := New(newStoreWithLane(t))
	noDiff(active)
	if body := getTasksBody(t, active); strings.Contains(body, `class="separator"`) {
		t.Error("active-only overview emitted a separator; the divider needs both groups non-empty")
	}

	// (b) done-only: one abandoned task, no active tasks → no divider.
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "done only target", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	abandoned := "abandoned"
	if _, err := st.UpdateTask(ctx, 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task: %v", err)
	}
	done := New(st)
	noDiff(done)
	if body := getTasksBody(t, done); strings.Contains(body, `class="separator"`) {
		t.Error("done-only overview emitted a separator; the divider needs both groups non-empty")
	}
}
