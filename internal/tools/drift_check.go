package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// driftCheckInput is the argument schema for drift_check.
type driftCheckInput struct {
	TaskID  int64  `json:"task_id" jsonschema:"id of the task to drift-check"`
	Verdict string `json:"verdict" jsonschema:"the drift verdict: pass | fail"`
	Report  string `json:"report" jsonschema:"the drift report, verbatim — criteria coverage vs the brief, scope, test fidelity; or an explicit 'no drift'"`
}

// driftCheck records the cheap post-green pass that gates the review round:
// criteria coverage vs the brief, scope, test fidelity. Review reports are
// refused until the current stage head has a passing drift check, so the
// checkers' effort is never spent on drifted code. A re-run at the same head
// supersedes — the newest verdict is what gates.
func (h *handlers) driftCheck(ctx context.Context, _ *mcp.CallToolRequest, in driftCheckInput) (*mcp.CallToolResult, any, error) {
	verdict := strings.TrimSpace(in.Verdict)
	if !store.IsValidVerdict(verdict) {
		return reply.Emit(reply.Fail("invalid-argument", "use verdict pass or fail", "unknown verdict: "+truncEcho(verdict)))
	}
	report := strings.TrimSpace(in.Report)
	if report == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the drift report — 'no drift' is a valid report, an empty one is not", "report is required"))
	}
	if tooLong(report) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the report under 64KB — cite the drifted clauses, don't paste the diff", "report exceeds the 64KB limit"))
	}

	dc, err := h.store.RecordDrift(ctx, in.TaskID, verdict, report)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't drift-checked — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — the drift check runs on passing code, once task_advance reaches 'green'", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	next := "drift pass — spawn the roster's checker agents (security, validity, coverage, and the refuter with its adversarial framing: 'this code has a bug; find it') and record each with review_report"
	if verdict == "fail" {
		next = "drift fail — fix the drift (a fresh red→green cycle if code changes), then re-run drift_check"
	}
	// The risk-classed clause (task 145). DERIVED from the store rather than
	// remembered, on task_advance's precedent (its green branch derives `shipped`
	// the same way): deriving it means the hint can never lie about a class that
	// changed after the task was created. A derivation error degrades the reply —
	// the drift check itself already landed — so the hint falls back to the plain
	// one and the error surfaces in `issues` instead of being swallowed.
	//
	// Task 139's ROUND-1 drift check passed with "Test fidelity: assertions are
	// behavioral … No drift" while a test PINNED the safety-contradicting behaviour
	// that became finding 215 (empty root → nil though a marked folder existed;
	// remove_files_test.go:132-148). Round 2's report then had to say that test
	// "now pins the honest side". The question below is the one that would have
	// caught it, and it is asked only of the tasks whose brief has safety clauses
	// to contradict — an unclassed task's hint is unchanged, byte for byte.
	var issues []string
	task, terr := h.store.GetTask(ctx, in.TaskID)
	switch {
	case terr != nil:
		issues = append(issues, terr.Error())
	case store.RequiresMatrix(task.RiskClass):
		next += ". This task is classed " + task.RiskClass + ", so the check also asks: does any TEST " +
			"PIN a behaviour that CONTRADICTS the brief's safety clauses? A test asserting today's wrong " +
			"answer reads as coverage and sails through a drift check that only counts criteria"
	}

	env := reply.Envelope{
		"task_id":      in.TaskID,
		"verdict":      verdict,
		"stage_log_id": dc.StageLogID,
	}
	if len(issues) > 0 {
		env["issues"] = issues
	}
	return reply.Emit(reply.OK(next, env))
}
