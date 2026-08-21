package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskAdvanceInput is the argument schema for task_advance.
type taskAdvanceInput struct {
	TaskID   int64  `json:"task_id" jsonschema:"id of the task to advance"`
	ToStage  string `json:"to_stage" jsonschema:"stage to advance to: 'design' (investigation done), 'red' (failing tests written and run) or 'green' (the tests pass)"`
	Evidence string `json:"evidence" jsonschema:"what proves the stage: for design the investigation (root cause with file:line facts, alternatives considered, chosen approach, class sweep); for red the failing test output; for green the passing output"`
}

// taskAdvance moves a task through the TDD stages — plan → design → red →
// green, with green → red opening the next cycle — recording the evidence in
// the stage log. The order is enforced in the store and the
// completed-requires-green rule by the database, so a skipped stage is
// refused at the write, not left to convention.
func (h *handlers) taskAdvance(ctx context.Context, _ *mcp.CallToolRequest, in taskAdvanceInput) (*mcp.CallToolResult, any, error) {
	stage := strings.TrimSpace(in.ToStage)
	if !store.IsValidStage(stage) {
		return reply.Emit(reply.Fail("invalid-argument", "use to_stage 'design', 'red' or 'green'", "unknown stage: "+truncEcho(stage)))
	}
	evidence := strings.TrimSpace(in.Evidence)
	if evidence == "" {
		return reply.Emit(reply.Fail("invalid-argument", "pass the evidence: the investigation for 'design', the test output for 'red'/'green'", "evidence is required — a stage claim without evidence is just a claim"))
	}
	if tooLong(evidence) {
		return reply.Emit(reply.Fail("invalid-argument", "keep evidence under 64KB — the failure/pass summary lines, not the whole log", "evidence exceeds the 64KB limit"))
	}

	task, err := h.store.AdvanceStage(ctx, in.TaskID, stage, evidence)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks don't advance — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNoLane):
		return reply.Emit(reply.Fail("no-lane", "open a lane with task_start first — it returns the worktree command and the clickable dashboard link, the enforced first step of every task", err.Error()))
	case errors.Is(err, store.ErrIllegalTransition):
		return reply.Emit(reply.Fail("illegal-transition", "the order is plan → design (investigation) → red (failing tests) → green (passing tests) → red (next cycle)", err.Error()))
	case errors.Is(err, store.ErrNoMatrix):
		return reply.Emit(reply.Fail("no-matrix",
			"this task is classed concurrent or destructive, so its design evidence owes a "+
				"state/interleaving-MATRIX section: enumerate the interacting states as cells, before any code "+
				"exists. Task 139 shipped a design with no matrix and then spent four review rounds on cells "+
				"nobody had listed — and when a checker finally walked the whole matrix, every cell checked out "+
				"at once. Open the section with a heading LINE, in any of three shapes: a markdown heading "+
				"whose text contains \"matrix\" (\"## State matrix\", \"### winner × loser × shutdown-latch "+
				"matrix\" — the space after the #s is required); a \"LABEL: content\" line with \"matrix\" "+
				"before the first colon (\"STATE MATRIX: winner × loser × latch\", \"Matrix of states:\", "+
				"\"MATRIX (all cells):\"); or a bare ALL-CAPS label ending the line (\"INTERLEAVING MATRIX\", "+
				"\"INTERLEAVING MATRIX (3 x 2 x 2)\"). A leading -/*/1. list marker is fine, a unicode bullet "+
				"is not. Then task_advance again. Ordinary prose does not count: the line has to be SHAPED "+
				"like a heading or a label — sentence punctuation rules it out, a label must OPEN with a "+
				"letter or a digit (so \"// matrix:\" or \"-- matrix:\" is quoted source, not a label) and a "+
				"\":=\" is not a label colon. Only the LABEL shape bounds the words around the word, at three "+
				"before and four after; the heading and ALL-CAPS shapes carry no length limit at all, so a "+
				"long honest heading is fine. The server checks "+
				"only that such a line is THERE — enumerating the cells is yours. "+
				"If the classification was wrong: task_update(task_id=N, risk_class=\"pure\") records that the "+
				"question was asked and answered, and risk_class=\"\" clears it altogether.",
			err.Error()))
	case errors.Is(err, store.ErrNoPremortem):
		return reply.Emit(reply.Fail("no-premortem",
			"the last review round closed 'revise', so this loop-back implements a fix nobody has attacked yet. "+
				"Sketch the proposed fix (ten lines of pseudocode is enough), have one adversarial seat attack the SKETCH, "+
				"and record both with premortem_record — one cheap report, no roster, no consolidation, and a 'fail' verdict "+
				"blocks nothing (changing the fix before writing code is the point). Then task_advance to 'red'. "+
				"If you already recorded one on this task: a pre-mortem counts for the ROUND it was recorded in and no other, "+
				"and two consecutive revises share a stage head — so the earlier round's does not carry over, and this "+
				"round needs its own.",
			err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	var next string
	var issues []string
	switch stage {
	case "design":
		next = "write failing tests, run them, and task_advance to 'red' with the failing output"
	case "red":
		next = "implement the minimum code to make the tests pass, then task_advance to 'green' with the passing output"
	case "green":
		// The hint is derived from the store, not remembered: mechanically
		// ShipCurrent is false right after an advance (the advance itself
		// voids any prior ship), but deriving it means the hint can never
		// lie. A derivation error degrades the reply — the advance already
		// landed, so the hint falls back to the protocol walk and the error
		// surfaces in issues.
		shipped, shipErr := h.store.ShipCurrent(ctx, task.ID)
		if shipErr != nil {
			shipped = false
			issues = append(issues, shipErr.Error())
		}
		next = greenNext(shipped)
	}
	env := reply.Envelope{
		"task_id": task.ID,
		"subject": task.Subject,
		"name":    task.DisplayName(),
		"status":  task.Status,
		"stage":   task.Stage,
	}
	if len(issues) > 0 {
		env["issues"] = issues
	}
	// The lane's live view travels with every stage move, so the clickable
	// link is never more than one reply away.
	if u := laneURL(h.dashBase(), task.ID); u != "" {
		env["dashboard_url"] = u
	}
	return reply.Emit(reply.OK(next, env))
}
