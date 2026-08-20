package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// premortemRecordInput is the argument schema for premortem_record.
type premortemRecordInput struct {
	TaskID  int64  `json:"task_id" jsonschema:"id of the task whose pending revise is being pre-morted"`
	Verdict string `json:"verdict" jsonschema:"the pre-mortem's verdict: fail (a concrete failure of the proposed fix was found and narrated) | pass (attacked it and could not break it). A fail blocks nothing — it is what you change before writing code"`
	Sketch  string `json:"sketch" jsonschema:"the PROPOSED fix as a short sketch — ten lines of pseudocode is enough; the ordering, the guards and the early returns are what gets attacked"`
	Report  string `json:"report" jsonschema:"the attack on that sketch, verbatim — the concrete failure it produces, or an explicit account of what was tried and held"`
}

// premortemRecord records the one pre-mortem a revise round owes: an
// adversarial pass over the PROPOSED fix, written as a sketch, before the fix is
// implemented. It is deliberately cheap — one report, no roster, no
// consolidation — and it is what task_advance back to 'red' is gated on.
//
// It is its own tool rather than a fifth review_report checker: the roster seats
// review CODE inside an open round, and a pre-mortem reviews a SKETCH between
// rounds. Sharing review_reports would have put a non-roster row in the table
// nine roster queries read, where three roster seats plus a pre-mortem count as
// four distinct checkers and retire the DB's own demand for the refuter.
func (h *handlers) premortemRecord(ctx context.Context, _ *mcp.CallToolRequest, in premortemRecordInput) (*mcp.CallToolResult, any, error) {
	verdict := strings.TrimSpace(in.Verdict)
	if !store.IsValidVerdict(verdict) {
		return reply.Emit(reply.Fail("invalid-argument", "use verdict pass or fail — 'fail' means the attack found a concrete failure of the proposed fix, and it blocks nothing", "unknown verdict: "+truncEcho(verdict)))
	}
	sketch := strings.TrimSpace(in.Sketch)
	if sketch == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the proposed fix as a sketch — ten lines of pseudocode is enough; without it there is nothing for the attack to be about, and a pre-mortem with no sketch is theatre", "sketch is required"))
	}
	if tooLong(sketch) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the sketch under 64KB — it is the shape of the fix, not the fix", "sketch exceeds the 64KB limit"))
	}
	report := strings.TrimSpace(in.Report)
	if report == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the attack — 'attacked X, Y and Z and could not break them' is a valid report, an empty one is not", "report is required"))
	}
	if tooLong(report) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the report under 64KB — narrate the failure, don't paste the code", "report exceeds the 64KB limit"))
	}

	p, err := h.store.RecordPremortem(ctx, in.TaskID, verdict, sketch, report)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't pre-morted — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "a pre-mortem attacks the fix a CLOSED round asked for — finish the TDD cycle and run the round first", err.Error()))
	case errors.Is(err, store.ErrNoPendingRevise):
		return reply.Emit(reply.Fail("no-pending-revise", "a pre-mortem belongs between a review_close(revise) and the red advance that implements the fix. Nothing is pending on the current code: record a roster checker's report with review_report, or close the round with review_close", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	next := "pre-mortem recorded — task_advance to 'red' with the failing tests for the fix is now unlocked"
	if verdict == "fail" {
		next = "pre-mortem FOUND a failure in the proposed fix — change the fix before you implement it, and re-record if the shape moved (it costs one call, and it is the whole saving). " + next
	}
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":      in.TaskID,
		"verdict":      verdict,
		"round":        p.Round,
		"stage_log_id": p.StageLogID,
	}))
}
