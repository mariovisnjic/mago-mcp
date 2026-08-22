package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskStartInput is the argument schema for task_start.
type taskStartInput struct {
	TaskID   int64  `json:"task_id" jsonschema:"id of the task to open a lane for"`
	RepoPath string `json:"repo_path" jsonschema:"absolute path to the git repository this task works in"`
	BaseRef  string `json:"base_ref,omitempty" jsonschema:"branch to base the worktree on (default: main)"`
}

// taskStart opens a lane for a task: it composes a branch + worktree path,
// records them (flipping the task to in_progress), and returns the git command
// to create the worktree plus a watch command to track its diff. The server
// never runs git — it hands you the commands to run.
func (h *handlers) taskStart(ctx context.Context, _ *mcp.CallToolRequest, in taskStartInput) (*mcp.CallToolResult, any, error) {
	// Validate repo_path: absolute and an existing directory — and CANONICALISE it
	// first. This is the only writer of tasks.repo_path, and finding_list scopes on
	// `t.repo_path = ?`, so "/repo" and "/repo/." stored as two strings are two
	// repos to that query and one directory to everything else. Cleaned only when
	// non-empty: filepath.Clean("") is ".", and the same guard has to hold at the
	// reader (finding_list.go), where "" means no repo scope at all.
	repo := strings.TrimSpace(in.RepoPath)
	if repo != "" {
		repo = filepath.Clean(repo)
	}
	if repo == "" || !filepath.IsAbs(repo) {
		return reply.Emit(reply.Fail("invalid-argument", "pass repo_path as an absolute path to the git repo", "repo_path must be an absolute path"))
	}
	if fi, err := os.Stat(repo); err != nil || !fi.IsDir() {
		return reply.Emit(reply.Fail("invalid-argument", "check the repo_path exists", "repo_path is not an existing directory: "+truncEcho(repo)))
	}

	// Validate base_ref (default main); it reaches a shell, so gate it.
	base := strings.TrimSpace(in.BaseRef)
	if base == "" {
		base = "main"
	}
	if !safeRef.MatchString(base) {
		return reply.Emit(reply.Fail("invalid-argument", "base_ref may contain only letters, digits, . _ / -", "invalid base_ref: "+truncEcho(base)))
	}

	// The task must exist.
	task, err := h.store.GetTask(ctx, in.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return reply.Emit(reply.NotFound(in.TaskID))
	}
	if err != nil {
		return reply.Emit(dbFail(err))
	}

	// Idempotent: if a lane is already open, return it instead of clobbering.
	// It returns the SAME lane contract the fresh path does — worktree_add_command
	// and base_ref included — because mago is git-blind: if the worktree
	// directory was deleted, the composed command is the only route back, and a
	// lead re-calling task_start on an already-open lane must not be left
	// without it (task 158). base_ref is never persisted (there is no column for
	// it — StartLane takes no base parameter), so there is nothing stored to
	// compare THIS call's base against; it is simply used, exactly as the fresh
	// path already does every time. repo_path IS stored (task.RepoPath), so a
	// caller passing a DIFFERENT repo_path here gets a declared no-op instead of
	// a silent one: a git worktree's administrative data lives under the
	// ORIGINALLY recorded repo's .git and cannot be relocated by mago, so the
	// recorded repo is what composes worktree_add_command/repo_path below,
	// never the caller's fresh (and possibly stale or mistaken) argument.
	if task.WorktreePath != "" {
		env := reply.Envelope{
			"task_id":              task.ID,
			"name":                 task.DisplayName(),
			"subject":              task.Subject,
			"status":               task.Status,
			"stage":                task.Stage,
			"branch":               task.Branch,
			"base_ref":             base,
			"worktree_path":        task.WorktreePath,
			"repo_path":            task.RepoPath,
			"worktree_add_command": worktreeAddCommand(task.RepoPath, task.Branch, task.WorktreePath, base),
			"watch_command":        watchCommand(task.WorktreePath),
		}
		next := "lane already open — run watch_command to track it (the dashboard link is unavailable right now)"
		var issues []string
		if u := laneURL(h.dashBase(), task.ID); u != "" {
			env["dashboard_url"] = u
			next = "lane already open — its link is in the status line (dashboard_url is the fallback — don't repeat it in chat)"
		} else {
			issues = append(issues, "dashboard unavailable — dashboard_url omitted; check the mago server logs")
		}
		if repo != task.RepoPath {
			issues = append(issues, fmt.Sprintf(
				"repo_path=%s was not used — this lane is recorded at repo_path=%s; a git worktree can't be "+
					"relocated by mago, so worktree_add_command and repo_path above use the recorded repo",
				truncEcho(repo), task.RepoPath))
		}
		if len(issues) > 0 {
			env["issues"] = issues
		}
		return reply.Emit(reply.OK(next, env))
	}

	name := task.DisplayName()
	branch := composeBranch(task.ID, name)
	worktree := worktreePath(repo, task.ID, name)

	started, err := h.store.StartLane(ctx, task.ID, branch, worktree, repo)
	if errors.Is(err, store.ErrUnsafeBranch) {
		return reply.Emit(reply.Fail("unsafe-branch", "the composed branch is not ref-safe — the stored name is corrupt; recreate the task", err.Error()))
	}
	if errors.Is(err, store.ErrTaskClosed) {
		return reply.Emit(reply.Fail("task-closed", "a closed task has no lane to open — task_update status=pending first (deliberately, not in_progress: this is the first writer in a task's life, so 'pending' is the honest treat-this-as-fresh signal), then task_start", err.Error()))
	}
	if err != nil {
		return reply.Emit(dbFail(err))
	}

	env := reply.Envelope{
		"task_id":              started.ID,
		"subject":              started.Subject,
		"name":                 name,
		"status":               started.Status,
		"stage":                started.Stage,
		"branch":               started.Branch,
		"base_ref":             base,
		"worktree_path":        started.WorktreePath,
		"repo_path":            started.RepoPath,
		"worktree_add_command": worktreeAddCommand(repo, branch, worktree, base),
		"watch_command":        watchCommand(worktree),
	}
	// The worktree is cut from base HEAD, and the server never runs git — so
	// remind the operator to land any prerequisite work on base first, or it
	// won't be in the lane. Named with the actual base, not a literal "main".
	baseNote := "the worktree is based on " + base + " HEAD, so commit any prerequisite work to " + base + " first or it won't be in the lane"
	next := "run worktree_add_command to create the worktree (the dashboard link is unavailable right now) — " + baseNote + " — then task_advance to 'design' with the investigation"
	if u := laneURL(h.dashBase(), started.ID); u != "" {
		env["dashboard_url"] = u
		next = "run worktree_add_command to create the worktree — " + baseNote + " — then task_advance to 'design' with the investigation — the lane link is in the status line (dashboard_url is the fallback — don't repeat it in chat)"
	} else {
		env["issues"] = []string{"dashboard unavailable — dashboard_url omitted; check the mago server logs"}
	}
	return reply.Emit(reply.OK(next, env))
}
