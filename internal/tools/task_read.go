package tools

import (
	"context"
	"errors"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskReadInput is the argument schema for task_read.
type taskReadInput struct {
	TaskID int64 `json:"task_id" jsonschema:"id of the task to read"`
}

// taskRead returns one task by id, or a not-found envelope.
func (h *handlers) taskRead(ctx context.Context, _ *mcp.CallToolRequest, in taskReadInput) (*mcp.CallToolResult, any, error) {
	task, err := h.store.GetTask(ctx, in.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return reply.Emit(reply.NotFound(in.TaskID))
	}
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	out := reply.Envelope{
		"task_id":    task.ID,
		"subject":    task.Subject,
		"name":       task.DisplayName(),
		"status":     task.Status,
		"stage":      task.Stage,
		"created_at": task.CreatedAt,
		"updated_at": task.UpdatedAt,
	}
	// The composed brief: the original plus every appended addendum, in order
	// (task_amend_brief). brief_addenda is always present ([] when none) so a
	// reader never distinguishes "no addenda" from "field absent".
	brief, err := h.store.ComposedBrief(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	if brief != "" {
		out["brief"] = brief
	}
	addenda, err := h.store.BriefAddenda(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	out["brief_addenda"] = addenda

	if task.WorktreePath != "" {
		out["branch"] = task.Branch
		out["worktree_path"] = task.WorktreePath
		out["watch_command"] = watchCommand(task.WorktreePath)
	}

	// The stage history, evidence included — the task's TDD audit trail.
	log, err := h.store.StageLog(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	out["stage_log"] = log

	// The drift history: every cheap-pass run between green and review.
	drifts, err := h.store.DriftLog(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	out["drift_checks"] = drifts

	// The verify history: every recorded verify run, in the order they ran.
	runs, err := h.store.VerifyLog(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	out["verify_runs"] = runs

	// The scope declarations: each round's declared diff shape and roster.
	scopes, err := h.store.ScopeLog(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	out["review_scopes"] = scopes

	// And the review history: every checker report, each round's
	// consolidation, and every round decision.
	reports, decisions, err := h.store.ReviewLog(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	out["review_reports"] = reports
	out["review_decisions"] = decisions

	cons, err := h.store.ConsolidationLog(ctx, task.ID)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	out["review_consolidations"] = cons

	return reply.Emit(reply.OK("task loaded", out))
}
