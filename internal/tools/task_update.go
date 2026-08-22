package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskUpdateInput is the argument schema for task_update. Subject and Status are
// *pointers* so we can tell "field omitted" (nil) from "field set to empty" —
// omitting a field leaves it unchanged.
type taskUpdateInput struct {
	TaskID  int64   `json:"task_id" jsonschema:"id of the task to update"`
	Subject *string `json:"subject,omitempty" jsonschema:"new subject (omit to leave unchanged)"`
	Status  *string `json:"status,omitempty" jsonschema:"new status: pending|in_progress|completed|abandoned (omit to leave unchanged)"`
	Repo    string  `json:"repo,omitempty" jsonschema:"absolute path to the task's target git repository — sets repo_path so /tasks shows its project while pending; empty/omitted leaves it unchanged"`
	// RiskClass is a POINTER, not a plain string like Repo, because all three
	// states are wanted here: omitted (nil) leaves the class alone, a named class
	// sets it, and an explicit "" CLEARS it. Repo's blank-means-unchanged shape
	// cannot express a clear at all — and here the clear is load-bearing, because
	// it is the escape hatch the matrix gate's refusal points at.
	RiskClass *string `json:"risk_class,omitempty" jsonschema:"new risk class: concurrent | destructive | pure — concurrent and destructive require a matrix section in the design evidence; see task_create's description for the exact shapes it accepts. pure and unset gate nothing. Pass \"\" to CLEAR a wrong classification; omit to leave unchanged"`
}

// taskUpdate changes a task's subject, status, target repo and/or risk class.
func (h *handlers) taskUpdate(ctx context.Context, _ *mcp.CallToolRequest, in taskUpdateInput) (*mcp.CallToolResult, any, error) {
	// repo tags the task's target repo (repo_path) so /tasks shows its project
	// while it is still pending (task 113); validated like task_start's repo_path
	// (absolute, canonicalised with filepath.Clean, not stat'd), blank leaves it
	// unchanged. A repo-only update is a legitimate change — the backfill path —
	// so the "nothing to update" guard must count it too, not just subject/status.
	repo, ok, repoOver := cleanRepoArg(in.Repo)
	if repoOver {
		return reply.Emit(reply.Fail("invalid-argument", "keep repo under 64KB — it is a filesystem path, not free text", "repo exceeds the 64KB limit"))
	}
	if !ok {
		return reply.Emit(reply.Fail("invalid-argument", "pass repo as an absolute path to the target git repo, or omit it", "repo must be an absolute path"))
	}
	// The same lesson, one field later (task 145): a risk_class-only update is a
	// legitimate change — it is the whole backfill path for the tasks that already
	// exist — so the guard below counts it too. Missing that would make
	// classifying an existing task impossible while every other test stayed green.
	if in.Subject == nil && in.Status == nil && repo == "" && in.RiskClass == nil {
		return reply.Emit(reply.Fail("invalid-argument", "provide subject, status, repo and/or risk_class to change", "nothing to update"))
	}

	// Validate + normalize the provided fields before touching the DB.
	var subject *string
	if in.Subject != nil {
		s := strings.TrimSpace(*in.Subject)
		if s == "" {
			return reply.Emit(reply.Fail("invalid-argument", "subject must be non-empty", "subject is empty"))
		}
		if tooLong(s) {
			return reply.Emit(reply.Fail("invalid-argument", "keep the subject to one line — details belong in brief", "subject exceeds the 64KB limit"))
		}
		subject = &s
	}
	// Trimmed before validating — mirroring task_list's identical vocabulary
	// check (task_list.go) — and the TRIMMED pointer is what flows to every use
	// below (the completed-gate check and the store write), never in.Status
	// itself: passing the untrimmed pointer through would store a value like
	// " completed" that this very check just accepted as meaning "completed".
	var status *string
	if in.Status != nil {
		s := strings.TrimSpace(*in.Status)
		if !store.IsValidStatus(s) {
			return reply.Emit(reply.Fail(
				"invalid-argument",
				"use one of: "+strings.Join(store.ValidStatuses, ", "),
				"unknown status: "+truncEcho(s),
			))
		}
		status = &s
	}
	// The risk class, normalized through the same validator task_create uses so
	// the two entry points cannot disagree about what is storable. A pointer to ""
	// survives as a pointer to "" — that is the CLEAR, and collapsing it to nil
	// here would silently turn "clear this" into "leave it alone".
	var riskClass *string
	if in.RiskClass != nil {
		rc, ok := cleanRiskClassArg(*in.RiskClass)
		if !ok {
			return reply.Emit(riskClassRefusal("task_update", *in.RiskClass))
		}
		riskClass = &rc
	}

	// The TDD gate, pre-checked here for a friendly refusal (the CHECK
	// constraint in the DB is the backstop): completion requires green.
	if status != nil && *status == "completed" {
		task, err := h.store.GetTask(ctx, in.TaskID)
		if errors.Is(err, store.ErrNotFound) {
			return reply.Emit(reply.NotFound(in.TaskID))
		}
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		if task.Stage != "green" {
			return reply.Emit(reply.Fail(
				"tdd-gate",
				"TDD order first: task_advance to 'red' with failing test output, then to 'green' with passing output, then complete",
				fmt.Sprintf("task %d is at stage %q — completion requires green", in.TaskID, task.Stage),
			))
		}

		// The review gate (the trigger in the DB is the backstop): the latest
		// review decision must be a ship made at the current stage head — any
		// task_advance after a ship voids it.
		shipped, err := h.store.ShipCurrent(ctx, in.TaskID)
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		if !shipped {
			return reply.Emit(reply.Fail(
				"review-gate",
				greenCloseProtocol,
				fmt.Sprintf("task %d has no ship decision on its current code", in.TaskID),
			))
		}

		// The drift gate extends to completion (task 24, the
		// tasks_completion_drift_gate trigger is the backstop): a drift fail
		// re-recorded after the ship voids completion until a re-run passes —
		// a task never completes while its current-head drift verdict is fail.
		driftPassed, err := h.store.DriftPassCurrent(ctx, in.TaskID)
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		if !driftPassed {
			return reply.Emit(reply.Fail(
				"no-drift-pass",
				"the newest drift check on the current code is not a pass — re-run drift_check (fix the drift first if the code changed), then complete",
				fmt.Sprintf("task %d has a failing drift check on its current code", in.TaskID),
			))
		}

		// The verify gate extends to completion (task 52, the
		// tasks_completion_verify_gate trigger is the backstop): a shipped
		// task never completes while its current-head verify run is not a
		// pass — a post-ship verify fail blocks completion until a
		// superseding pass.
		verified, err := h.store.VerifyPassCurrent(ctx, in.TaskID)
		if err != nil {
			return reply.Emit(dbFail(err))
		}
		if !verified {
			return reply.Emit(reply.Fail(
				"no-verify-pass",
				"the newest verify run on the current code is not a pass — re-run the artifact and record it with verify, then complete",
				fmt.Sprintf("task %d has no passing verify run on its current code", in.TaskID),
			))
		}
	}

	// Only pass a repo pointer when one was actually given; blank means "leave
	// repo_path unchanged" (the nil-tri-state UpdateTask already uses).
	var repoPtr *string
	if repo != "" {
		repoPtr = &repo
	}
	task, err := h.store.UpdateTask(ctx, in.TaskID, subject, status, repoPtr, riskClass)
	if errors.Is(err, store.ErrNotFound) {
		return reply.Emit(reply.NotFound(in.TaskID))
	}
	if err != nil {
		return reply.Emit(dbFail(err))
	}

	env := reply.Envelope{
		"task_id":    task.ID,
		"subject":    task.Subject,
		"name":       task.DisplayName(),
		"status":     task.Status,
		"stage":      task.Stage,
		"created_at": task.CreatedAt,
		"updated_at": task.UpdatedAt,
	}
	// Echo the stored repo so the caller can confirm the project /tasks will show.
	if task.RepoPath != "" {
		env["repo_path"] = task.RepoPath
	}
	// And the stored class, so a set is confirmable — and, by its ABSENCE, so is a
	// clear: an unset task carries no risk_class key at all, here as everywhere.
	if task.RiskClass != "" {
		env["risk_class"] = task.RiskClass
	}
	return reply.Emit(reply.OK("updated", env))
}
