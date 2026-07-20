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
}

// taskCreate validates the subject, inserts the task, and returns its id.
func (h *handlers) taskCreate(ctx context.Context, _ *mcp.CallToolRequest, in taskCreateInput) (*mcp.CallToolResult, any, error) {
	subject := strings.TrimSpace(in.Subject)
	if subject == "" {
		return reply.Emit(reply.Fail("invalid-argument", "call task_create again with a non-empty subject", "subject is required"))
	}

	task, err := h.store.CreateTask(ctx, subject)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	return reply.Emit(reply.OK("open a lane with task_start; TDD order: write failing tests and task_advance to 'red' before any implementation", reply.Envelope{
		"task_id": task.ID,
		"subject": task.Subject,
		"status":  task.Status,
		"stage":   task.Stage,
	}))
}
