package tools

import (
	"context"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskCreateInput is the argument schema for task_create. The `jsonschema` tag
// text becomes the field description the model sees when deciding how to call.
type taskCreateInput struct {
	Subject string `json:"subject" jsonschema:"one-line description of the task"`
	Brief   string `json:"brief,omitempty" jsonschema:"the initial ask or ticket text (e.g. the Jira description) — the coverage checker reviews the implementation against this at close"`
	Name    string `json:"name,omitempty" jsonschema:"optional short obvious name (slug) for the task — derived from the subject when omitted; normalized to lowercase-hyphen either way"`
}

// taskCreate validates the subject, inserts the task, and returns its id.
func (h *handlers) taskCreate(ctx context.Context, _ *mcp.CallToolRequest, in taskCreateInput) (*mcp.CallToolResult, any, error) {
	subject := strings.TrimSpace(in.Subject)
	if subject == "" {
		return reply.Emit(reply.Fail("invalid-argument", "call task_create again with a non-empty subject", "subject is required"))
	}
	if tooLong(subject) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the subject to one line — details belong in brief", "subject exceeds the 64KB limit"))
	}
	brief := strings.TrimSpace(in.Brief)
	if tooLong(brief) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the brief under 64KB — the ticket text, not its attachments", "brief exceeds the 64KB limit"))
	}
	name := strings.TrimSpace(in.Name)
	if tooLong(name) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the name short — it is a slug, capped to 25 chars after derivation", "name exceeds the 64KB limit"))
	}

	task, err := h.store.CreateTask(ctx, subject, brief, name)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	env := reply.Envelope{
		"task_id": task.ID,
		"subject": task.Subject,
		"name":    task.DisplayName(),
		"status":  task.Status,
		"stage":   task.Stage,
	}
	if task.Brief != "" {
		env["brief"] = task.Brief
	}
	// The dashboard link rides along from the very first call as the
	// machine-readable fallback — its human home is the status line
	// (/statusline), so the hint must not steer it into chat. When the
	// dashboard cannot be ensured the reply says so — a silently missing
	// link is exactly the failure mode this field exists to prevent.
	next := "open a lane with task_start — the enforced first step; it returns the worktree command, and the lane link appears in the status line (dashboard_url is the fallback — don't repeat it in chat). Then task_advance to 'design' with the investigation"
	if base := h.dashBase(); base != "" {
		env["dashboard_url"] = base
	} else {
		env["issues"] = []string{"dashboard unavailable — dashboard_url omitted; check the mago server logs"}
		next = "open a lane with task_start — the enforced first step (the dashboard link is unavailable right now). Then task_advance to 'design' with the investigation"
	}
	return reply.Emit(reply.OK(next, env))
}
