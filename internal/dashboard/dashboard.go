// Package dashboard is a loopback HTTP view of the harness's open lanes and
// their live worktree diffs. It reads the same store the MCP server writes, and
// (unlike the git-blind MCP server) runs read-only git to show each diff.
package dashboard

import (
	"context"
	"html/template"
	"net/http"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// Server renders the dashboard. diff is injectable so tests can stub git.
type Server struct {
	store *store.Store
	diff  diffFunc
	tmpl  *template.Template
}

// New builds a dashboard server backed by st, using real git for diffs.
func New(st *store.Store) *Server {
	return &Server{
		store: st,
		diff:  gitDiff,
		tmpl:  template.Must(template.New("page").Parse(pageTemplate)),
	}
}

// laneView is one lane as shown on the page: the task plus its computed diff.
type laneView struct {
	Task   store.Task
	Stat   string
	Status string
	Err    string // non-empty if git failed for this worktree
}

// pageData is the whole page's template input.
type pageData struct {
	Lanes []laneView
}

// ServeHTTP renders the single dashboard page.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	lanes, err := s.store.ListLanes(context.Background())
	if err != nil {
		http.Error(w, "read lanes: "+err.Error(), http.StatusInternalServerError)
		return
	}

	views := make([]laneView, 0, len(lanes))
	for _, t := range lanes {
		v := laneView{Task: t}
		if d, err := s.diff(t.WorktreePath); err != nil {
			v.Err = err.Error()
		} else {
			v.Stat, v.Status = d.Stat, d.Status
		}
		views = append(views, v)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Ignore render errors after headers are sent; nothing useful to do.
	_ = s.tmpl.Execute(w, pageData{Lanes: views})
}

// pageTemplate is the whole UI. It auto-refreshes every 3s via a meta tag —
// dependency-free and good enough for a first version (SSE can come later).
// html/template auto-escapes all interpolated values.
const pageTemplate = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<meta http-equiv="refresh" content="3">
<title>mago dashboard</title>
<style>
  body { font: 14px/1.5 ui-monospace, monospace; margin: 2rem; background: #0f1115; color: #d7dae0; }
  h1 { font-size: 1.2rem; }
  .muted { color: #7a828e; }
  .lane { border: 1px solid #2a2f3a; border-radius: 8px; padding: 1rem; margin: 1rem 0; }
  .lane h2 { font-size: 1rem; margin: 0 0 .25rem; }
  .branch { color: #8fbcff; }
  pre { background: #161a22; padding: .75rem; border-radius: 6px; overflow-x: auto; white-space: pre-wrap; }
  .empty { color: #7a828e; }
  .err { color: #ff8f8f; }
</style>
</head>
<body>
<h1>mago dashboard <span class="muted">· {{len .Lanes}} open lane(s) · refreshing every 3s</span></h1>
{{if not .Lanes}}<p class="empty">No open lanes. Start one with task_start.</p>{{end}}
{{range .Lanes}}
<section class="lane">
  <h2>#{{.Task.ID}} — {{.Task.Subject}} <span class="muted">({{.Task.Status}})</span></h2>
  <div class="muted"><span class="branch">{{.Task.Branch}}</span> · {{.Task.WorktreePath}}</div>
  {{if .Err}}
    <pre class="err">{{.Err}}</pre>
  {{else if and (not .Stat) (not .Status)}}
    <pre class="empty">no changes</pre>
  {{else}}
    {{if .Stat}}<pre>{{.Stat}}</pre>{{end}}
    {{if .Status}}<pre>{{.Status}}</pre>{{end}}
  {{end}}
</section>
{{end}}
</body>
</html>
`
