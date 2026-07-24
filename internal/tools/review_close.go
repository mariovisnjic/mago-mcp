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

	round, missing, proposal, err := h.store.CloseReview(ctx, in.TaskID, decision, notes)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "the task is already closed", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — review starts once task_advance reaches 'green'", err.Error()))
	case errors.Is(err, store.ErrNoDriftPass):
		return reply.Emit(reply.Fail("no-drift-pass", "the newest drift check on the current code is not a pass — fix the drift (a fresh red→green cycle if code changes) or re-run drift_check, then close", err.Error()))
	case errors.Is(err, store.ErrNoVerifyPass):
		return reply.Emit(reply.Fail("no-verify-pass", "run the artifact and record the observation with verify (a passing run on the current code) before shipping", err.Error()))
	case errors.Is(err, store.ErrReviewIncomplete):
		return reply.Emit(reply.Fail("incomplete-review", "record reports from: "+strings.Join(missing, ", ")+" with review_report, then review_close", err.Error()))
	case errors.Is(err, store.ErrNoConsolidation):
		return reply.Emit(reply.Fail("no-consolidation", "spawn the consolidator over the round's reports (task_read returns them) and record its proposal with review_consolidate, then review_close — a report landing after a consolidation voids it, so the seat re-runs", err.Error()))
	case errors.Is(err, store.ErrUnacknowledgedFail):
		return reply.Emit(reply.Fail("unacknowledged-fail", "the round has fail verdicts — ship only with notes acknowledging them, or decide revise", err.Error()))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	// A recorded ship IS a current-head ship — CloseReview lands at the
	// current stage head — so the shipped reply is the one place the
	// completion-unlocked wording is true.
	next := greenNext(true)
	if decision == "revise" {
		next = "make the changes (task_advance green→red for a new TDD cycle if code changes), then run a fresh review round"
	}
	env := reply.OK(next, reply.Envelope{
		"task_id":  in.TaskID,
		"round":    round,
		"decision": decision,
		"proposal": proposal,
	})
	// The closing step owns the decision, but overruling the consolidator
	// goes on the record — surfaced, not gated.
	if decision != proposal {
		env["issues"] = []string{"the decision diverges from the consolidator's proposal (" + proposal + ")"}
	}
	return reply.Emit(env)
}
