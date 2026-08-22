package dashboard

import (
	"net/http"
	"path/filepath"
	"sort"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// taskRow pairs a task with its handler-derived project label so the template
// renders the project without recomputing filepath.Base per row.
type taskRow struct {
	Task    store.Task
	Project string
}

// projectFacet is one entry in the project-filter select: a distinct project
// name and how many tasks carry it.
type projectFacet struct {
	Name  string
	Count int
}

// tasksData feeds the "tasks" template: the actionable tasks (pending +
// in_progress) first, then the done ones (completed + abandoned), each split so
// the template can render a divider only when both groups are non-empty. Total
// is the task count; Counts is a per-state count keyed by status for the filter
// buttons; Projects is the distinct project set for the project-filter select.
type tasksData struct {
	Active   []taskRow
	Done     []taskRow
	Total    int
	Counts   map[string]int
	Projects []projectFacet
}

// projectLabel derives the human project name from a task's repo_path — the last
// path element (filepath.Base), or the literal "unassigned" when the task has no
// repo yet (an empty RepoPath, never Base("") == ".").
func projectLabel(repoPath string) string {
	if repoPath == "" {
		return "unassigned"
	}
	return filepath.Base(repoPath)
}

// renderTasks serves /tasks: the all-tasks overview. Unlike the lanes view it
// reads EVERY task (not just open lanes) and carries NO per-task git diff — one
// ListTasks read, one render, mirroring serveStatusline's "one read, one
// render". It never calls s.diff/snapshot(); it writes only via w (and log for
// errors) — never stdout.
func (s *Server) renderTasks(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.store.ListTasks(r.Context(), "") // reused read, no new query
	if err != nil {
		http.Error(w, "read tasks: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// ListTasks returns ascending id; reverse in place to newest-first (chat
	// references skew recent — "108 is next"). Reversing here keeps the store
	// read reused rather than adding a descending query.
	for i, j := 0, len(tasks)-1; i < j; i, j = i+1, j-1 {
		tasks[i], tasks[j] = tasks[j], tasks[i]
	}

	// Per-state counts for the filter-button labels. Seed every valid status at
	// zero so a state with no rows still shows "(0)" (and so index never misses).
	counts := make(map[string]int, len(store.ValidStatuses))
	for _, st := range store.ValidStatuses {
		counts[st] = 0
	}

	// One pass over the already-reversed slice: tally state counts, tally the
	// per-project counts, and partition into Active {pending,in_progress} vs Done
	// {completed,abandoned} — a stable split that preserves newest-id-first
	// within each group.
	var active, done []taskRow
	projCount := make(map[string]int)
	for _, t := range tasks {
		counts[t.Status]++
		proj := projectLabel(t.RepoPath)
		projCount[proj]++
		row := taskRow{Task: t, Project: proj}
		switch t.Status {
		case "pending", "in_progress":
			active = append(active, row)
		default: // completed, abandoned
			done = append(done, row)
		}
	}

	// Build the project facets: distinct real project names sorted
	// alphabetically, with "unassigned" appended LAST when present.
	names := make([]string, 0, len(projCount))
	hasUnassigned := false
	for name := range projCount {
		if name == "unassigned" {
			hasUnassigned = true
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	projects := make([]projectFacet, 0, len(projCount))
	for _, name := range names {
		projects = append(projects, projectFacet{Name: name, Count: projCount[name]})
	}
	if hasUnassigned {
		projects = append(projects, projectFacet{Name: "unassigned", Count: projCount["unassigned"]})
	}

	tmpl, _, err := s.template()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = tmpl.ExecuteTemplate(w, "tasks", tasksData{
		Active:   active,
		Done:     done,
		Total:    len(tasks),
		Counts:   counts,
		Projects: projects,
	})
}
