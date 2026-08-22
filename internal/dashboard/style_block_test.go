package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestStyleBlockPinnedShape is the RED test for task 161 round 2: round 1's
// review found a real, unpinned byte diff in the rendered <style> block on
// both / and /tasks — an extra blank line right after <style> and another
// right before .empty's neighboring rule — introduced when the CSS moved from
// two per-page inline blocks (main) into the shared templates/css.html +
// templates/layout.html composition (task 161 round 1).
//
// Two template seams compose the extra blank lines:
//  1. templates/layout.html's "<style>\n" immediately before
//     {{template "css"}} composes with templates/css.html's own leading
//     "\n" right after {{define "css"}} -> a blank line right after
//     <style>.
//  2. templates/css.html's trailing "\n" before {{end}} composes with
//     templates/page.html's/templates/tasks.html's own leading "\n" after
//     {{template "layout" ...}} -> a blank line between .empty and the
//     first page-specific rule (.branch on /, the page-specific rules on
//     /tasks).
//
// Every existing assertion (including TestEmbeddedTemplatesByteCompatible)
// uses strings.Contains, which is blind to a neighboring blank line, so none
// of them caught this. This test extracts the full <style>...</style> block
// and asserts EXACT equality against the correct (no-blank-line) shape —
// matching main's original spacing (see git show
// main:internal/dashboard/dashboard.go, where <style> is immediately
// followed by ":root {...}" with no blank line, and the last rule is
// immediately followed by "</style>" with no blank line) — so it fails today
// against the still-buggy composed template and will pass once the two
// seam newlines (layout.html's "<style>\n" before {{template "css"}}, and
// css.html's trailing "\n" before {{end}}) are trimmed.
func TestStyleBlockPinnedShape(t *testing.T) {
	s := New(newStoreWithLane(t))
	noDiff(s)

	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
		return rec.Body.String()
	}

	// extractStyle pulls the literal <style>...</style> block out of a
	// rendered page by string index — good enough for a single well-formed
	// block, no need for an HTML parser here.
	extractStyle := func(t *testing.T, body string) string {
		t.Helper()
		start := strings.Index(body, "<style>")
		end := strings.Index(body, "</style>")
		if start == -1 || end == -1 {
			t.Fatalf("no <style>...</style> block found in body=%.200s", body)
		}
		return body[start : end+len("</style>")]
	}

	const wantPageStyle = `<style>
  :root { --bg:#0f1115; --fg:#e6e9ef; --muted:#8b93a1; --border:#2a2f3a; --panel:#161a22; }
  body { font: 14px/1.5 ui-monospace, SFMono-Regular, Menlo, monospace; margin: 1rem; background: var(--bg); color: var(--fg); }
  h1 { font-size: 1.15rem; }
  a { color: #8fbcff; }
  .muted { color: var(--muted); }
  .stage { font-size: .8rem; padding: .05rem .55rem; border: 1px solid var(--border); border-radius: 999px; color: var(--muted); }
  .stage.red { color: #ff7b72; border-color: #ff7b72; }
  .stage.green { color: #7ee787; border-color: #7ee787; }
  .empty { color: var(--muted); }
  .branch { color: #8fbcff; }
  .lane { border: 1px solid var(--border); border-radius: 8px; padding: 1rem; margin: 1rem 0; }
  .lane:target { border-color: #8fbcff; }
  .steps { display: flex; gap: .3rem; align-items: center; flex-wrap: wrap; margin: .55rem 0 .2rem; font-size: .8rem; }
  .step { padding: .02rem .55rem; border: 1px solid var(--border); border-radius: 999px; color: var(--muted); }
  .step.done { color: #7ee787; border-color: #3f5a46; }
  .step.current { color: #8fbcff; border-color: #8fbcff; }
  .arrow { color: var(--muted); }
  .chips { display: flex; gap: .35rem; flex-wrap: wrap; margin: .2rem 0 .4rem; font-size: .8rem; }
  .checker { padding: .02rem .55rem; border: 1px solid var(--border); border-radius: 999px; color: var(--muted); }
  .checker.pass, .checker.ship { color: #7ee787; border-color: #7ee787; }
  .checker.fail, .checker.revise { color: #ff7b72; border-color: #ff7b72; }
  .checker.stale { color: #d29922; border-color: #d29922; }
  .running { padding: .02rem .55rem; border: 1px solid #d29922; border-radius: 999px; color: #d29922; }
  .parked { padding: .02rem .55rem; border: 1px solid var(--muted); border-radius: 999px; color: var(--muted); }
  .revise { border: 1px solid #ff7b72; border-radius: 6px; padding: .5rem .75rem; margin: .4rem 0; background: rgba(255,123,114,.08); font-size: .85rem; }
  .revise details { margin: .3rem 0 0; }
  .revise summary { cursor: pointer; color: #ff7b72; }
  .revise pre { white-space: pre-wrap; overflow-wrap: anywhere; color: var(--muted); margin: .3rem 0 0; }
  .lane > h2 { font-size: 1rem; margin: 0 0 .5rem; }
  details.file { border: 1px solid var(--border); border-radius: 6px; margin: .6rem 0; overflow: hidden; }
  details.file > summary { cursor: pointer; padding: .5rem .75rem; background: var(--panel); user-select: none; }
  .stat-add { color: #7ee787; }
  .stat-del { color: #ff7b72; }
  table.diff { width: 100%; border-collapse: collapse; table-layout: fixed; }
  td.side { width: 50%; vertical-align: top; padding: 0; }
  td.side.old { border-right: 1px solid var(--border); }
  .cell { display: flex; }
  .ln { flex: 0 0 2.75rem; text-align: right; padding: 0 .6rem; color: var(--muted); user-select: none; }
  .code { flex: 1 1 auto; white-space: pre-wrap; overflow-wrap: anywhere; padding-right: .5rem; }
  tr.del td.side.old, tr.change td.side.old { background: rgba(255,123,114,.14); }
  tr.add td.side.new, tr.change td.side.new { background: rgba(126,231,135,.14); }
  tr.hunk td { background: var(--panel); color: #8fbcff; padding: .1rem .6rem; }
  .err { color: #ff8f8f; }
</style>`

	const wantTasksStyle = `<style>
  :root { --bg:#0f1115; --fg:#e6e9ef; --muted:#8b93a1; --border:#2a2f3a; --panel:#161a22; }
  body { font: 14px/1.5 ui-monospace, SFMono-Regular, Menlo, monospace; margin: 1rem; background: var(--bg); color: var(--fg); }
  h1 { font-size: 1.15rem; }
  a { color: #8fbcff; }
  .muted { color: var(--muted); }
  .stage { font-size: .8rem; padding: .05rem .55rem; border: 1px solid var(--border); border-radius: 999px; color: var(--muted); }
  .stage.red { color: #ff7b72; border-color: #ff7b72; }
  .stage.green { color: #7ee787; border-color: #7ee787; }
  .empty { color: var(--muted); }
  .filters { display: flex; gap: .35rem; flex-wrap: wrap; margin: .6rem 0 1rem; }
  .filter { font: inherit; font-size: .8rem; padding: .15rem .6rem; border: 1px solid var(--border); border-radius: 999px; background: var(--panel); color: var(--muted); cursor: pointer; }
  .filter.active { color: var(--fg); border-color: #8fbcff; }
  .projects { margin: 0 0 1rem; font-size: .8rem; color: var(--muted); display: flex; align-items: flex-start; gap: .5rem; flex-wrap: wrap; }
  .projects label { user-select: none; }
  .projects select { font: inherit; font-size: .8rem; padding: .15rem .3rem; border: 1px solid var(--border); border-radius: 6px; background: var(--panel); color: var(--fg); min-width: 11rem; }
  .projects option { padding: .05rem .3rem; }
  .projects option:checked { background: #8fbcff; color: var(--bg); }
  .task-row { display: flex; gap: .5rem; align-items: baseline; padding: .3rem 0; border-bottom: 1px solid var(--border); flex-wrap: wrap; }
  .task-row .subject { flex: 1 1 12rem; }
  .task-row .project { font-size: .8rem; }
  .task-row .status { font-size: .8rem; }
  .separator { color: var(--muted); font-size: .8rem; margin: .8rem 0 .4rem; }
</style>`

	if got := extractStyle(t, get("/")); got != wantPageStyle {
		t.Errorf("GET / <style> block does not match the pinned shape (want zero blank lines, .empty still in the shared css.html block):\ngot:\n%q\nwant:\n%q", got, wantPageStyle)
	}

	if got := extractStyle(t, get("/tasks")); got != wantTasksStyle {
		t.Errorf("GET /tasks <style> block does not match the pinned shape (want zero blank lines, .empty still in the shared css.html block):\ngot:\n%q\nwant:\n%q", got, wantTasksStyle)
	}
}
