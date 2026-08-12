package dashboard

import (
	"net/http"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// tasksData feeds the "tasks" template: every task (newest-first), the total,
// and a per-state count keyed by status string for the filter-button labels.
// Each store.Task exposes ID, Status, Stage, DisplayName(), Subject and
// WorktreePath directly, so the template reuses the lane pills verbatim.
type tasksData struct {
	Tasks  []store.Task
	Total  int
	Counts map[string]int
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
	for _, t := range tasks {
		counts[t.Status]++
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.tmpl.ExecuteTemplate(w, "tasks", tasksData{Tasks: tasks, Total: len(tasks), Counts: counts})
}
