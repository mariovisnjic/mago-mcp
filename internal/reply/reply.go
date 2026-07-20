// Package reply defines the {ok, next, issues} envelope that EVERY tool returns,
// and the seam (Emit) that turns an envelope into an MCP tool result. The `next`
// field tells the caller what to do after this call — the model routes on it,
// not on remembered protocol.
package reply

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Envelope is the shape every tool returns.
type Envelope map[string]any

// OK builds a success envelope. `data` carries the tool-specific fields.
func OK(next string, data Envelope) Envelope {
	e := Envelope{"ok": true, "next": next, "issues": []string{}}
	for k, v := range data {
		e[k] = v
	}
	return e
}

// Fail builds a refusal envelope. `reason` is a short machine-readable code,
// `next` is the recovery hint, `issue` is the human-readable detail.
func Fail(reason, next, issue string) Envelope {
	return Envelope{"ok": false, "reason": reason, "next": next, "issues": []string{issue}}
}

// NotFound is the single response for "no such task" — deliberately identical
// whether the id never existed or belongs to someone else, so it can't be used
// to probe for the existence of rows.
func NotFound(taskID int64) Envelope {
	return Fail(
		"not-found",
		"verify the task id with task_list",
		fmt.Sprintf("no task with id %d", taskID),
	)
}

// Emit serializes an envelope to pretty JSON and wraps it as the tool result the
// model reads. This is the single seam where an Envelope becomes an MCP reply.
func Emit(env Envelope) (*mcp.CallToolResult, any, error) {
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}, nil, nil
}
