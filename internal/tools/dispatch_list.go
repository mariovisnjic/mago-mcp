package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// dispatch_list's row cap, modeled on finding_list. A dispatch row is small
// (label ≤ 200 bytes, handle ≤ 512), so the whole matching set is read and
// capped in Go rather than at the SQL level — but the cap still ANNOUNCES
// itself (total beside count, issues naming the gap) so no row is ever dropped
// silently. A task spawns ~7-9 agents, so the default clears any single task
// and the ceiling clears a healthy cross-task read.
const (
	defaultDispatchLimit = 50
	maxDispatchLimit     = 200
)

// dispatchListInput is the argument schema for dispatch_list. Every field is
// optional: no task_id reads every task's dispatches (task 87 item 1's
// cross-task "which of my agents survived?" query), bounded by the limit.
type dispatchListInput struct {
	TaskID int64  `json:"task_id,omitempty" jsonschema:"scope to one task's dispatches; omit for every task's — the cross-task which-agents-survived query"`
	State  string `json:"state,omitempty" jsonschema:"running (still open) | parked (closed but a handle was kept — resumable) | all (the default — every dispatch)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"max rows to return (default 50, ceiling 200); when more match, total says how many and issues names the cap"`
}

// dispatchList reads dispatches back with their handle and identity — the
// post-compaction recovery read. A cold lead calls it to see which agents it
// spawned (state=running) and which are still resumable (state=parked); the
// handle plus task/label/started_at is enough to wake the right one.
func (h *handlers) dispatchList(ctx context.Context, _ *mcp.CallToolRequest, in dispatchListInput) (*mcp.CallToolResult, any, error) {
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = store.DispatchAll
	}
	if state != store.DispatchRunning && state != store.DispatchParked && state != store.DispatchAll {
		return reply.Emit(reply.Fail("invalid-argument",
			"use state running, parked, or all (the default)",
			"unknown state: "+truncEcho(state)))
	}

	limit := in.Limit
	if limit == 0 {
		limit = defaultDispatchLimit
	}
	if limit < 0 || limit > maxDispatchLimit {
		return reply.Emit(reply.Fail("invalid-argument",
			fmt.Sprintf("pass a limit between 1 and %d, or omit it for %d", maxDispatchLimit, defaultDispatchLimit),
			fmt.Sprintf("limit out of range: %d", limit)))
	}

	all, err := h.store.ListDispatches(ctx, store.DispatchFilter{TaskID: in.TaskID, State: state})
	if err != nil {
		return reply.Emit(dbFail(err))
	}
	total := len(all)
	rows := all
	if total > limit {
		rows = all[:limit]
	}
	count := len(rows)

	next := fmt.Sprintf("%d of %d %s dispatch(es)", count, total, state)
	if total == 0 {
		next = "no " + state + " dispatches in this scope"
	}
	env := reply.OK(next, reply.Envelope{
		"dispatches": rows,
		"count":      count,
		"total":      total,
		"state":      state,
		"limit":      limit,
	})
	// The cap declares itself: the caller can always tell what it did NOT get and
	// what to do about it. Ordered by id, so the dropped rows are the newest tail.
	if total > count {
		env["issues"] = []string{fmt.Sprintf(
			"%d of %d dispatches returned — capped at limit=%d, and the %d left out are the TAIL of the id order. "+
				"Raise `limit` (max %d), or scope by task_id/state to narrow the set.",
			count, total, limit, total-count, maxDispatchLimit)}
	}
	return reply.Emit(env)
}
