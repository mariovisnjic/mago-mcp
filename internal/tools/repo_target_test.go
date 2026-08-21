package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task 113 tool surface: task_create and task_update accept an optional `repo`,
// validated like task_start's repo_path (absolute; canonicalised with
// filepath.Clean; a relative path refused) and stored in repo_path, so a pending
// task shows its project on /tasks. Setting it must not leak lane fields into
// task_list{lane:true} — LaneOpen still requires in_progress.

func newRepoHandlers(t *testing.T) (*handlers, context.Context) {
	t.Helper()
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return &handlers{store: st}, context.Background()
}

// decodeEnv pulls the JSON envelope out of a tool result (reply.Emit serializes
// it as the single TextContent).
func decodeEnv(t *testing.T, res *mcp.CallToolResult, err error) map[string]any {
	t.Helper()
	if err != nil {
		t.Fatalf("tool returned a transport error: %v", err)
	}
	if res == nil || len(res.Content) == 0 {
		t.Fatalf("tool returned no content: %+v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	var env map[string]any
	if e := json.Unmarshal([]byte(tc.Text), &env); e != nil {
		t.Fatalf("unmarshal envelope: %v\n%s", e, tc.Text)
	}
	return env
}

// task_create with a repo canonicalises it (filepath.Clean) and stores it as
// repo_path (criterion 1). The trailing "/." proves the value is Clean'd, not
// stored verbatim, so it matches the key task_start writes (which finding_list
// scopes on by exact equality).
func TestTaskCreateCanonicalisesAndStoresRepo(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	res, _, err := h.taskCreate(ctx, nil, taskCreateInput{Subject: "created with a repo", Repo: "/home/mario/Code/Projects/go-torrent/."})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); !ok {
		t.Fatalf("task_create with a valid repo was refused: %v", env)
	}
	id := int64(env["task_id"].(float64))
	task, err := h.store.GetTask(ctx, id)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	const want = "/home/mario/Code/Projects/go-torrent"
	if task.RepoPath != want {
		t.Errorf("stored repo_path = %q, want the Clean'd absolute path %q", task.RepoPath, want)
	}
}

// A relative repo is refused with invalid-argument, mirroring task_start's
// absolute-path check (criterion: relative-path rejection).
func TestTaskCreateRejectsRelativeRepo(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	res, _, err := h.taskCreate(ctx, nil, taskCreateInput{Subject: "bad repo", Repo: "relative/path"})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); ok {
		t.Errorf("task_create accepted a relative repo; it must be refused: %v", env)
	}
	if reason, _ := env["reason"].(string); reason != "invalid-argument" {
		t.Errorf("reason = %q, want invalid-argument", reason)
	}
}

// task_update sets repo on an existing pending task even when NO subject/status
// is given — the backfill path (criterion 1). A repo-only update must be allowed
// (the old "nothing to update" guard only knew subject/status).
func TestTaskUpdateSetsRepoOnly(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	if _, err := h.store.CreateTask(ctx, "tag me", "", "", "", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	res, _, err := h.taskUpdate(ctx, nil, taskUpdateInput{TaskID: 1, Repo: "/home/mario/Code/Projects/mago-mcp/."})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); !ok {
		t.Fatalf("repo-only task_update was refused: %v", env)
	}
	task, err := h.store.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	const want = "/home/mario/Code/Projects/mago-mcp"
	if task.RepoPath != want {
		t.Errorf("repo_path = %q after repo-only update, want the Clean'd %q", task.RepoPath, want)
	}
	// A repo-only update must not disturb the status: the task stays pending.
	if task.Status != "pending" {
		t.Errorf("status = %q after a repo-only update, want pending unchanged", task.Status)
	}
}

// task_update refuses a relative repo (criterion: relative-path rejection).
func TestTaskUpdateRejectsRelativeRepo(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	if _, err := h.store.CreateTask(ctx, "tag me", "", "", "", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	res, _, err := h.taskUpdate(ctx, nil, taskUpdateInput{TaskID: 1, Repo: "relative/path"})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); ok {
		t.Errorf("task_update accepted a relative repo; it must be refused: %v", env)
	}
	if reason, _ := env["reason"].(string); reason != "invalid-argument" {
		t.Errorf("reason = %q, want invalid-argument", reason)
	}
}

// task_list{lane:true} must NOT expose lane fields for a PENDING task that has a
// repo set — LaneOpen still requires in_progress (criterion 2). Fixture-validity
// guard: the repo must actually be stored for this to be the intended case.
func TestTaskListNoLaneFieldsForPendingWithRepo(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	if _, err := h.store.CreateTask(ctx, "pending with repo", "", "", "/home/mario/Code/Projects/go-torrent", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	task, err := h.store.GetTask(ctx, 1)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.RepoPath == "" {
		t.Fatalf("fixture invalid: repo_path not stored, so this is not the pending-WITH-repo case")
	}
	res, _, err := h.taskList(ctx, nil, taskListInput{Lane: true})
	env := decodeEnv(t, res, err)
	tasks, _ := env["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("want 1 task, got %d: %v", len(tasks), env)
	}
	row := tasks[0].(map[string]any)
	for _, f := range []string{"branch", "worktree_path", "watch_command", "dashboard_url"} {
		if _, present := row[f]; present {
			t.Errorf("pending task exposed lane field %q in task_list{lane:true} — a repo must not make it look like an open lane", f)
		}
	}
}
