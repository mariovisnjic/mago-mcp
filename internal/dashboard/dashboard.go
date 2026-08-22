// Package dashboard is a loopback HTTP view of the harness's open lanes and
// their live worktree diffs, rendered GitHub-style side-by-side. It reads the
// same store the MCP server writes, and (unlike the git-blind MCP server) runs
// read-only git to compute each diff.
//
// The page refreshes without flicker: instead of a meta-refresh full reload, a
// small script polls /fragment with an ETag (a fingerprint of the diffs). When
// nothing changed the server returns 304 and the DOM is left untouched.
package dashboard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/http"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// Server renders the dashboard. diff is injectable so tests can stub git.
type Server struct {
	store *store.Store
	diff  diffFunc
	tmpl  *template.Template
	shell string // sha256(templates), unquoted hex — see shellVersion
}

// New builds a dashboard server backed by st, using real git for diffs.
func New(st *store.Store) *Server {
	return &Server{
		store: st,
		diff:  gitFullDiff,
		tmpl:  template.Must(template.New("dash").Parse(templates)),
		shell: shellVersion(),
	}
}

// shellVersion fingerprints the compiled-in template constant — the page's
// CSS/markup/JS shell, as opposed to the per-lane DATA the "lanes" fragment
// renders. templates is a Go string constant, so this value is fixed for the
// entire life of one running process: it can only change across a rebuild
// and restart. That is exactly the signal the poller's reload check (in the
// embedded <script> below) needs, and computing it once here — rather than
// per request — costs nothing thereafter. Left unquoted (unlike the ETag):
// it travels in its own header (X-Mago-Shell), not an ETag/If-None-Match
// pair, so RFC 7232's quoting rule does not apply to it.
func shellVersion() string {
	sum := sha256.Sum256([]byte(templates))
	return hex.EncodeToString(sum[:])
}

type laneView struct {
	Task       store.Task
	Steps      []stepView     // the per-lane step tracker, rendered above the diff
	Chips      []checkerChip  // checker states while the lane sits at review
	Dispatches []dispatchChip // running build subagents ('agent running' chips), at any stage
	Revise     *reviseView    // why the lane looped back, when the last round said revise
	Files      []fileDiff
	FileErrs   []fileErr // per-file diff failures, shown alongside Files (never a silent drop)
	Err        string    // non-empty if git failed for this worktree as a whole
}

type pageData struct {
	Lanes []laneView
	FP    string // the fragment's ETag (quoted per RFC 7232) — seeds the poller's fp
	Shell string // this process's shell version — seeds the poller's reload check
}

// laneViews reads every open lane and computes its diff — the data the
// "lanes" template renders. It computes no fingerprint itself: task 160
// found the old hand-picked hash of these same reads had drifted from what
// actually renders, three separate ways (a field rendered but never hashed,
// a field hashed on one branch and not the other, and a derived render
// value — the consolidator chip's staleness — driven by state the hash never
// captured at all). render below hashes the TEMPLATE'S OUTPUT instead of a
// hand-picked field list, which makes that whole class of drift structurally
// impossible: whatever changes in the rendered bytes changes the hash, full
// stop, with nothing left to remember to keep in sync.
func (s *Server) laneViews() ([]laneView, error) {
	lanes, err := s.store.ListLanes(context.Background())
	if err != nil {
		return nil, err
	}
	views := make([]laneView, 0, len(lanes))
	for _, t := range lanes {
		v := laneView{Task: t}

		// Review/timeline state renders on the page (steps, chips, the
		// revise banner).
		head, err := s.store.StageHead(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		reports, decisions, err := s.store.ReviewLog(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		consolidations, err := s.store.ConsolidationStates(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		driftPassed, err := s.store.DriftPassCurrent(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		roster, err := s.store.RequiredRosterCurrent(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		// Dispatches render as chips at any stage. Running rows are 'agent
		// running' chips; parked rows (closed but a handle survived) are a
		// distinct resumable chip. running and parked are disjoint by
		// ended_at, so a live agent is never shown as parked.
		active, err := s.store.ActiveDispatches(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		parked, err := s.store.ListDispatches(context.Background(), store.DispatchFilter{TaskID: t.ID, State: store.DispatchParked})
		if err != nil {
			return nil, err
		}
		v.Dispatches = make([]dispatchChip, 0, len(active)+len(parked))
		for _, d := range active {
			v.Dispatches = append(v.Dispatches, dispatchChip{Label: d.Label})
		}
		for _, d := range parked {
			v.Dispatches = append(v.Dispatches, dispatchChip{Label: d.Label, Parked: true})
		}
		// The pre-mortem chip's state. Read through the MANIFEST projection, not a
		// third reader: the chip renders only round/verdict/head, so the per-poll
		// query never carries a sketch (ConsolidationStates' reason, met here by the
		// twin that already exists).
		premortems, err := s.store.PremortemLogManifest(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		v.Steps, v.Chips, v.Revise = laneProgress(t, head, driftPassed, roster, reports, consolidations, decisions, premortems)

		if files, ferrs, derr := s.diff(t.WorktreePath); derr != nil {
			v.Err = derr.Error()
		} else {
			v.Files = files
			v.FileErrs = ferrs
		}
		views = append(views, v)
	}
	return views, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/":
		s.render(w, "page", "")
	case "/fragment":
		s.render(w, "lanes", r.Header.Get("If-None-Match"))
	case "/statusline":
		// One plain-text line for the Claude Code status line — see
		// statusline.go and scripts/mago-statusline.sh.
		s.serveStatusline(w, r)
	case "/tasks":
		// The all-tasks overview — every task (not just open lanes),
		// filterable by state. A cheap on-demand render, no diff/ETag/poll;
		// see tasks.go.
		s.renderTasks(w, r)
	case healthPath:
		// Prove possession of the claimed nonce WITHOUT disclosing it: answer
		// the caller's challenge with HMAC(nonce, challenge). A poller can't
		// learn the nonce, so it can't replay us after a port-swap.
		nonce, _ := s.store.DashboardNonce(r.Context())
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if nonce != "" {
			fmt.Fprintln(w, healthResponse(nonce, r.URL.Query().Get("c")))
		}
	default:
		http.NotFound(w, r)
	}
}

// render writes the named template. X-Mago-Shell is set FIRST and
// unconditionally — it is a per-process constant, so it costs nothing to
// send even on the error path below, and the poller needs it on every
// response (a 500 included) to notice a rebuild+restart as early as
// possible. The "lanes" fragment is then rendered into a buffer so the ETag
// is a hash of the exact bytes a client would receive; for the fragment
// path, if the caller's ETag still matches, this returns 304 (nothing to
// redraw) WITHOUT ever writing the buffer. Only after that header dance
// succeeds does the buffered bytes become the response body, so what got
// hashed is byte-for-byte what gets served — no hand-picked field list left
// to drift from either.
func (s *Server) render(w http.ResponseWriter, name, ifNoneMatch string) {
	w.Header().Set("X-Mago-Shell", s.shell)

	views, err := s.laneViews()
	if err != nil {
		http.Error(w, "read lanes: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, "lanes", pageData{Lanes: views}); err != nil {
		http.Error(w, "render lanes: "+err.Error(), http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256(buf.Bytes())
	etag := fmt.Sprintf("%q", hex.EncodeToString(sum[:])) // RFC 7232 opaque-tag: DQUOTE ... DQUOTE

	w.Header().Set("ETag", etag)
	if name == "lanes" && ifNoneMatch == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if name == "lanes" {
		w.Write(buf.Bytes())
		return
	}
	// "page": the buffer above only existed to derive the ETag/data-fp seed.
	// Render the full document with "lanes" nested inside it in the usual
	// way ({{template "lanes" .}}, unchanged in the template below) using
	// the SAME views already read — a second, cheap template execution of a
	// small fragment, not a second store/git read, and (deliberately) not a
	// template.HTML re-injection of the buffer either, matching the same
	// avoidance renderTasks already documents for /tasks.
	_ = s.tmpl.ExecuteTemplate(w, name, pageData{Lanes: views, FP: etag, Shell: s.shell})
}

// templates defines two named templates: "page" (the full document) and "lanes"
// (just the lanes, returned by /fragment for in-place updates). html/template
// auto-escapes every interpolated value.
const templates = `
{{define "page"}}<!doctype html>
<html>
<head>
<meta charset="utf-8">
<title>mago dashboard</title>
<style>
  :root { --bg:#0f1115; --fg:#e6e9ef; --muted:#8b93a1; --border:#2a2f3a; --panel:#161a22; }
  body { font: 14px/1.5 ui-monospace, SFMono-Regular, Menlo, monospace; margin: 1rem; background: var(--bg); color: var(--fg); }
  h1 { font-size: 1.15rem; }
  a { color: #8fbcff; }
  .muted { color: var(--muted); }
  .branch { color: #8fbcff; }
  .lane { border: 1px solid var(--border); border-radius: 8px; padding: 1rem; margin: 1rem 0; }
  .lane:target { border-color: #8fbcff; }
  .stage { font-size: .8rem; padding: .05rem .55rem; border: 1px solid var(--border); border-radius: 999px; color: var(--muted); }
  .stage.red { color: #ff7b72; border-color: #ff7b72; }
  .stage.green { color: #7ee787; border-color: #7ee787; }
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
  .empty { color: var(--muted); }
  .err { color: #ff8f8f; }
</style>
</head>
<body>
<h1>mago dashboard <span class="muted">· {{len .Lanes}} open lane(s)</span> · <a href="/tasks">all tasks →</a></h1>
<div id="lanes" data-fp="{{.FP}}" data-shell="{{.Shell}}">{{template "lanes" .}}</div>
<script>
// No-flicker refresh: poll /fragment with the current fingerprint as an
// ETag. 304 means nothing changed, so we leave the DOM (and your
// scroll/collapse) be. X-Mago-Shell fingerprints the page's own
// CSS/markup/JS shell (not the lane data) — it only moves across a
// rebuild+restart, so a mismatch means the code under us changed and a full
// reload is the only way to pick up new script/styles; an in-place swap of
// just the lanes fragment cannot.
(function () {
  var box = document.getElementById('lanes');
  var fp = box.dataset.fp;
  var shell = box.dataset.shell;
  function wireCollapse() {
    box.querySelectorAll('details.file').forEach(function (d) {
      var key = 'mago:open:' + d.dataset.path;
      var saved = localStorage.getItem(key);
      if (saved !== null) d.open = saved === '1';
      d.addEventListener('toggle', function () { localStorage.setItem(key, d.open ? '1' : '0'); });
    });
  }
  wireCollapse();
  async function poll() {
    try {
      var res = await fetch('/fragment', { headers: { 'If-None-Match': fp } });
      var shellNow = res.headers.get('X-Mago-Shell');
      if (shellNow && shellNow !== shell) { location.reload(); return; }
      if (res.status !== 200) return; // 304 (unchanged) or an error — nothing to redraw, fp untouched
      fp = res.headers.get('ETag') || fp;
      box.innerHTML = await res.text();
      wireCollapse();
    } catch (e) { /* transient; try again next tick */ }
  }
  setInterval(poll, 2000);
})();
</script>
</body>
</html>{{end}}

{{define "lanes"}}
{{if not .Lanes}}<p class="empty">No open lanes. Start one with task_start.</p>{{end}}
{{range .Lanes}}
<div class="lane" id="lane-{{.Task.ID}}">
  <h2>{{.Task.DisplayName}} <span class="muted">#{{.Task.ID}}</span> — {{.Task.Subject}} <span class="muted">({{.Task.Status}})</span> <span class="stage {{.Task.Stage}}">{{.Task.Stage}}</span></h2>
  <div class="muted"><span class="branch">{{.Task.Branch}}</span> · {{.Task.WorktreePath}}</div>
  <div class="steps">{{range $i, $s := .Steps}}{{if $i}}<span class="arrow">→</span>{{end}}<span class="step {{$s.Class}}">{{$s.Name}}</span>{{end}}</div>
  {{if .Dispatches}}<div class="chips">{{range .Dispatches}}{{if .Parked}}<span class="parked">⏸ {{.Label}}</span>{{else}}<span class="running">▶ {{.Label}}</span>{{end}}{{end}}</div>{{end}}
  {{if .Chips}}<div class="chips">{{range .Chips}}<span class="checker {{.State}}">{{.Name}}</span>{{end}}</div>{{end}}
  {{if .Revise}}
  <div class="revise">
    <div>round {{.Revise.Round}}: revise — {{.Revise.Notes}}</div>
    {{range .Revise.Fails}}
    <details><summary>{{.Checker}} denied</summary><pre>{{.Report}}</pre></details>
    {{end}}
  </div>
  {{end}}
  {{if .Err}}
    <pre class="err">{{.Err}}</pre>
  {{else}}
    {{if .FileErrs}}
    <div class="file-errs">{{range .FileErrs}}<p class="err">{{.Path}}: {{.Msg}}</p>{{end}}</div>
    {{end}}
    {{if and (not .Files) (not .FileErrs)}}<p class="empty">no changes</p>{{end}}
    {{range .Files}}
    <details class="file" open data-path="{{.Path}}">
      <summary>{{.Path}} <span class="muted"><span class="stat-add">+{{.Added}}</span> <span class="stat-del">&minus;{{.Removed}}</span></span></summary>
      {{if .Binary}}
        <p class="empty" style="padding:.5rem .75rem">binary file</p>
      {{else}}
      <table class="diff">
        {{range .Rows}}
          {{if .IsHunk}}
          <tr class="hunk"><td class="side" colspan="2">{{.HunkTxt}}</td></tr>
          {{else}}
          <tr class="{{.Class}}">
            <td class="side old">{{if .ShowOld}}<div class="cell"><span class="ln">{{if .OldNum}}{{.OldNum}}{{end}}</span><span class="code">{{.OldText}}</span></div>{{end}}</td>
            <td class="side new">{{if .ShowNew}}<div class="cell"><span class="ln">{{if .NewNum}}{{.NewNum}}{{end}}</span><span class="code">{{.NewText}}</span></div>{{end}}</td>
          </tr>
          {{end}}
        {{end}}
      </table>
      {{end}}
    </details>
    {{end}}
  {{end}}
</div>
{{end}}
{{end}}

{{define "tasks"}}<!doctype html>
<html>
<head>
<meta charset="utf-8">
<title>mago tasks</title>
<style>
  :root { --bg:#0f1115; --fg:#e6e9ef; --muted:#8b93a1; --border:#2a2f3a; --panel:#161a22; }
  body { font: 14px/1.5 ui-monospace, SFMono-Regular, Menlo, monospace; margin: 1rem; background: var(--bg); color: var(--fg); }
  h1 { font-size: 1.15rem; }
  a { color: #8fbcff; }
  .muted { color: var(--muted); }
  .stage { font-size: .8rem; padding: .05rem .55rem; border: 1px solid var(--border); border-radius: 999px; color: var(--muted); }
  .stage.red { color: #ff7b72; border-color: #ff7b72; }
  .stage.green { color: #7ee787; border-color: #7ee787; }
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
  .empty { color: var(--muted); }
</style>
</head>
<body>
<h1>mago tasks <span class="muted">· {{.Total}} task(s)</span> · <a href="/#">lanes →</a></h1>
<div class="filters">
  <button class="filter active" data-filter="all">all ({{.Total}})</button>
  <button class="filter" data-filter="pending">pending ({{index .Counts "pending"}})</button>
  <button class="filter" data-filter="in_progress">in_progress ({{index .Counts "in_progress"}})</button>
  <button class="filter" data-filter="completed">completed ({{index .Counts "completed"}})</button>
  <button class="filter" data-filter="abandoned">abandoned ({{index .Counts "abandoned"}})</button>
</div>
{{if .Projects}}
<div class="projects">
  <label for="project-filter">projects <span class="muted">(none = all)</span></label>
  <select id="project-filter" multiple size="{{len .Projects}}">
    {{range .Projects}}<option value="{{.Name}}">{{.Name}} ({{.Count}})</option>{{end}}
  </select>
</div>
{{end}}
{{if not (or .Active .Done)}}<p class="empty">No tasks yet. Create one with task_create.</p>{{end}}
{{range .Active}}{{template "taskrow" .}}{{end}}
{{if and .Active .Done}}<div class="separator" id="task-separator">done / abandoned</div>{{end}}
{{range .Done}}{{template "taskrow" .}}{{end}}
<script>
// Client-side filters: one render, no round-trip. A row is visible iff its state
// matches the active state button ("all" matches every state) AND it passes the
// project filter — where NOTHING selected in the project <select> means "show all"
// (the unfiltered default) and one or more selected means "only those projects".
// Both surfaces re-run apply().
(function () {
  var rows = document.querySelectorAll('.task-row');
  var btns = document.querySelectorAll('.filter');
  var sel = document.getElementById('project-filter');
  var sep = document.getElementById('task-separator');
  var stateFilter = 'all';
  function apply() {
    // Read the selected options fresh each pass; an empty selection is the
    // unfiltered default (every project shown).
    var projectSet = new Set(sel ? [...sel.selectedOptions].map(function (o) { return o.value; }) : []);
    rows.forEach(function (row) {
      var stateOk = (stateFilter === 'all' || row.dataset.state === stateFilter);
      var projectOk = (projectSet.size === 0) || projectSet.has(row.dataset.project);
      row.style.display = (stateOk && projectOk) ? '' : 'none';
    });
    btns.forEach(function (b) { b.classList.toggle('active', b.dataset.filter === stateFilter); });
    // The two-group split is only meaningful under "all"; hide the divider when a
    // specific state is selected (one of the two groups is then fully filtered).
    if (sep) sep.style.display = (stateFilter === 'all') ? '' : 'none';
  }
  btns.forEach(function (b) {
    b.addEventListener('click', function () { stateFilter = b.dataset.filter; apply(); });
  });
  if (sel) sel.addEventListener('change', apply);
  apply();
})();
</script>
</body>
</html>{{end}}

{{define "taskrow"}}
<div class="task-row" data-state="{{.Task.Status}}" data-project="{{.Project}}">
  <span class="stage {{.Task.Stage}}">{{.Task.Stage}}</span>
  <span class="muted">#{{.Task.ID}}</span>
  {{if .Task.LaneOpen}}<a href="/#lane-{{.Task.ID}}">{{.Task.DisplayName}}</a>{{else}}<span>{{.Task.DisplayName}}</span>{{end}}
  <span class="subject">{{.Task.Subject}}</span>
  <span class="project muted">{{.Project}}</span>
  <span class="status muted">{{.Task.Status}}</span>
</div>
{{end}}
`
