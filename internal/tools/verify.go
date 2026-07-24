package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// verifyInput is the argument schema for verify.
type verifyInput struct {
	TaskID   int64  `json:"task_id" jsonschema:"id of the task to record a verify run for"`
	Tier     string `json:"tier" jsonschema:"how the artifact was exercised: delivery (ran the whole artifact as it ships, e.g. opened the page as file://) | slice (ran the changed unit against a harness) | static (build/typecheck/suite green, no behavioral run) | na (nothing executable to run — say why in evidence)"`
	Evidence string `json:"evidence" jsonschema:"verbatim: the command(s) run and the observed output — what proves the tier"`
	Residual string `json:"residual" jsonschema:"what was NOT observed and ships on inspection/human QA (e.g. prod-auth flow, visual sign-off); 'none' if nothing"`
	Verdict  string `json:"verdict" jsonschema:"the verify verdict: pass | fail"`
}

// verify records an observed-evidence run at the task's current stage head: the
// artifact was exercised at the declared tier, with verbatim evidence and a
// residual of what was not observed. A passing verify at the current head is
// required to ship (review_close) and to complete. A re-run at the same head
// supersedes — the newest verdict is what gates.
func (h *handlers) verify(ctx context.Context, _ *mcp.CallToolRequest, in verifyInput) (*mcp.CallToolResult, any, error) {
	tier := strings.TrimSpace(in.Tier)
	if !store.IsValidTier(tier) {
		return reply.Emit(reply.Fail("invalid-argument", "use one of: "+strings.Join(store.ValidTiers, ", "), "unknown tier: "+tier))
	}
	verdict := strings.TrimSpace(in.Verdict)
	if !store.IsValidVerdict(verdict) {
		return reply.Emit(reply.Fail("invalid-argument", "use verdict pass or fail", "unknown verdict: "+verdict))
	}
	evidence := strings.TrimSpace(in.Evidence)
	if evidence == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include the evidence — the command(s) run and the observed output", "evidence is required"))
	}
	residual := strings.TrimSpace(in.Residual)
	if residual == "" {
		return reply.Emit(reply.Fail("invalid-argument", "state the residual — what was NOT observed, or 'none'", "residual is required ('none' is valid)"))
	}
	if tooLong(evidence) || tooLong(residual) {
		return reply.Emit(reply.Fail("invalid-argument", "keep evidence and residual under 64KB each — cite, don't paste everything", "a field exceeds the 64KB limit"))
	}

	vr, err := h.store.RecordVerify(ctx, in.TaskID, tier, evidence, residual, verdict)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrTaskClosed):
		return reply.Emit(reply.Fail("task-closed", "closed tasks aren't verified — reopen with task_update status=in_progress if this is deliberate", err.Error()))
	case errors.Is(err, store.ErrNotGreen):
		return reply.Emit(reply.Fail("not-green", "finish the TDD cycle first — verify runs on passing code, once task_advance reaches 'green'", err.Error()))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	next := "verify pass recorded — the current code has an observed-evidence run; finish the review round and review_close ship"
	if verdict == "fail" {
		next = "verify fail recorded — fix the artifact (a fresh red→green cycle if code changes), then re-run verify before shipping"
	}
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":      in.TaskID,
		"tier":         tier,
		"verdict":      verdict,
		"stage_log_id": vr.StageLogID,
	}))
}
