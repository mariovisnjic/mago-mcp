package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// reviewCloseInput is the argument schema for review_close.
type reviewCloseInput struct {
	TaskID   int64  `json:"task_id" jsonschema:"id of the task whose review round to close"`
	Decision string `json:"decision" jsonschema:"the closing decision: 'ship' (unlocks completion) or 'revise' (another round of changes is needed)"`
	Notes    string `json:"notes,omitempty" jsonschema:"why — especially for revise: what must change before the next round"`
}

// reviewClose records the closing step's decision on the current review round.
// It refuses to close a round that is missing checker reports, and names the
// missing ones so the closer can go get them.
func (h *handlers) reviewClose(ctx context.Context, _ *mcp.CallToolRequest, in reviewCloseInput) (*mcp.CallToolResult, any, error) {
	decision := strings.TrimSpace(in.Decision)
	if !store.IsValidDecision(decision) {
		return reply.Emit(reply.Fail("invalid-argument", "use decision ship or revise", "unknown decision: "+decision))
	}

	notes := strings.TrimSpace(in.Notes)
	if tooLong(notes) {
		return reply.Emit(reply.Fail("invalid-argument", "keep notes under 64KB — summarize", "notes exceeds the 64KB limit"))
	}

	round, missing, err := h.store.CloseReview(ctx, in.TaskID, decision, notes)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "the task is already closed", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — review starts once task_advance reaches 'green'", err.Error()))
	case errors.Is(err, store.ErrReviewIncomplete):
		return reply.Emit(reply.Fail("incomplete-review", "record reports from: "+strings.Join(missing, ", ")+" with review_report, then review_close", err.Error()))
	case errors.Is(err, store.ErrUnacknowledgedFail):
		return reply.Emit(reply.Fail("unacknowledged-fail", "the round has fail verdicts — ship only with notes acknowledging them, or decide revise", err.Error()))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	next := "review shipped — complete the task with task_update status=completed"
	if decision == "revise" {
		next = "make the changes (task_advance green→red for a new TDD cycle if code changes), then run a fresh review round"
	}
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":  in.TaskID,
		"round":    round,
		"decision": decision,
	}))
}
