package dashboard

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// Task 113: a PENDING task that carries a target repo (repo_path set at create /
// via update) must render its real project on /tasks — the basename of
// repo_path — instead of "unassigned", and must still NOT render a /#lane-N
// deep-link (LaneOpen requires in_progress). projectLabel + the taskrow template
// already read repo_path and gate the deep-link on .Task.LaneOpen, so the only
// missing piece is the store writing repo_path for a pending task.
//
// The subject deliberately avoids the string "go-torrent" so the project-label
// assertion cannot be satisfied by the subject text — only by repo_path flowing
// through projectLabel.
func TestTasksPendingWithRepoShowsProject(t *testing.T) {
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	// A single PENDING task carrying its target repo — never started, so no lane.
	if _, err := st.CreateTask(context.Background(), "phase zero residue cleanup", "", "", "/home/mario/Code/Projects/go-torrent", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	s := New(st)
	noDiff(s)
	body := getTasksBody(t, s)

	if !strings.Contains(body, `data-project="go-torrent"`) {
		t.Error(`/tasks does not tag the row data-project="go-torrent" for a pending task with a repo — repo_path did not reach projectLabel`)
	}
	if strings.Contains(body, "unassigned") {
		t.Error(`/tasks still renders "unassigned" for a pending task that carries a repo`)
	}
	// LaneOpen requires in_progress: a pending task, even with a repo, has no
	// lane, so no /#lane-N deep-link (criterion 2).
	if strings.Contains(body, "/#lane-1") {
		t.Error("pending task with a repo rendered a /#lane-1 deep-link — it has no open lane (LaneOpen requires in_progress)")
	}
}
