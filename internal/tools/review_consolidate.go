package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// reviewConsolidateInput is the argument schema for review_consolidate.
type reviewConsolidateInput struct {
	TaskID   int64  `json:"task_id" jsonschema:"id of the task whose review round to consolidate"`
	Proposal string `json:"proposal" jsonschema:"the decision the consolidator proposes: ship | revise"`
	Report   string `json:"report" jsonschema:"the consolidator's synthesis, verbatim — which findings survived the FP screen and why the proposal follows"`
}

// reviewConsolidate records the consolidator seat's output for the current
// round: after every required checker reported, a fourth agent reads the
// verbatim reports (task_read returns them), applies the FP screen (a finding
// survives only as a concrete failure narrative with a verified file:line;
// security findings are triaged here, never dropped upstream), and proposes
// the closing decision. review_close is refused until this exists.
func (h *handlers) reviewConsolidate(ctx context.Context, _ *mcp.CallToolRequest, in reviewConsolidateInput) (*mcp.CallToolResult, any, error) {
	proposal := strings.TrimSpace(in.Proposal)
	if !store.IsValidDecision(proposal) {
		return reply.Emit(reply.Fail("invalid-argument", "use proposal ship or revise", "unknown proposal: "+truncEcho(proposal)))
	}
	report := strings.TrimSpace(in.Report)
	if report == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the consolidator's synthesis — which findings survived the FP screen and why the proposal follows", "report is required"))
	}
	if tooLong(report) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the synthesis under 64KB — cite the surviving findings, don't paste the reports", "report exceeds the 64KB limit"))
	}

	rc, missing, err := h.store.RecordConsolidation(ctx, in.TaskID, proposal, report)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't reviewed — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — review starts once task_advance reaches 'green'", err.Error()))
	case errors.Is(err, store.ErrNoDriftPass):
		return reply.Emit(reply.Fail("no-drift-pass", "the newest drift check on the current code is not a pass — fix the drift (a fresh red→green cycle if code changes) or re-run drift_check, then re-run the seat", err.Error()))
	case errors.Is(err, store.ErrReviewIncomplete):
		return reply.Emit(reply.Fail("incomplete-review", "the consolidator reads the round's reports — record reports from: "+strings.Join(missing, ", ")+" with review_report first", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	// This `next` is where the COMMIT instruction lives, and the placement is
	// structural rather than editorial (finding 257). review_close's own reply is
	// composed AFTER the decision row is written, so no wording of it can put a
	// hash on the row it is describing — and there is no second chance, because a
	// repeat close at the same head is refused `incomplete-review` (currentRound is
	// COUNT(decisions)+1). Consolidation is the last hop at which "commit, then
	// close with the hash" is still actionable, and therefore the only surface that
	// can make the round AFTER this one cheap.
	//
	// Unconditional on the proposal: a ship can be voided by a later stage move,
	// and the round that follows then needs the same boundary a revise's would.
	return reply.Emit(reply.OK(
		"consolidation recorded (proposal: "+proposal+"). COMMIT the lane now (git add -A && git commit) — "+
			"that hash captures the code the seats just reviewed. Then decide with review_close "+
			"(ship|revise) and pass it as round_commit on that same call, so the following panel can be "+
			"scoped to a delta instead of the whole lane diff. review_close is once per round, so a hash "+
			"made afterwards has no row left to land on.",
		reply.Envelope{
			"task_id":      in.TaskID,
			"round":        rc.Round,
			"proposal":     rc.Proposal,
			"stage_log_id": rc.StageLogID,
		}))
}
