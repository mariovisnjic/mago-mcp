package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// reviewScopeInput is the argument schema for review_scope.
type reviewScopeInput struct {
	TaskID  int64  `json:"task_id" jsonschema:"id of the task whose review round to scope"`
	Numstat string `json:"numstat" jsonschema:"the lane diff's shape, verbatim: the output of 'git diff --numstat --no-renames <base>' in the worktree"`
}

// reviewScope records the lane's declared diff shape and returns the checker
// roster the server derived from it: docs-only diffs need coverage alone,
// small code diffs need security + validity (the drift check already
// screened coverage), everything else needs all three. The roster is
// recorded at the current stage head; review_close then requires exactly
// those reports. No declaration means the full roster — declaring can only
// reduce work, never skip it silently.
func (h *handlers) reviewScope(ctx context.Context, _ *mcp.CallToolRequest, in reviewScopeInput) (*mcp.CallToolResult, any, error) {
	numstat := strings.TrimSpace(in.Numstat)
	if numstat == "" {
		return reply.Emit(reply.Fail("invalid-argument", "paste the verbatim `git diff --numstat --no-renames` output of the lane's diff", "numstat is required"))
	}
	if tooLong(numstat) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the declaration under 64KB — numstat lines only, not the diff body", "numstat exceeds the 64KB limit"))
	}

	sc, err := h.store.RecordScope(ctx, in.TaskID, numstat)
	switch {
	case errors.Is(err, store.ErrBadNumstat):
		return reply.Emit(reply.Fail("invalid-argument", "each line must be `added<TAB>removed<TAB>path` — the verbatim `git diff --numstat --no-renames` output (rename syntax is refused: the old name must not speak for the new file)", err.Error()))
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — scope the review once task_advance reaches 'green'", err.Error()))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	next := "spawn the required checkers (" + strings.Join(sc.Roster, ", ") + ") and record each with review_report — after a passing drift_check"
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":      in.TaskID,
		"class":        sc.Class,
		"roster":       sc.Roster,
		"why":          sc.Why,
		"stage_log_id": sc.StageLogID,
	}))
}
