// Package tests holds black-box tests that drive the MCP server through its
// public API (store.Open + tools.NewServer) over an in-memory transport — the
// same wiring main() uses, so they exercise the real thing end to end.
package tests

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/mariovisnjic/mago-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// testDashURL is the dashboard base URL the test server is wired with. It's a
// deliberately fake host: tests only assert on the composed links, no HTTP
// request ever goes to it.
const testDashURL = "http://dash.test"

// fixedDash is a stub DashEnsurer: a constant base URL ("" = unavailable).
type fixedDash string

func (f fixedDash) Ensure() (string, bool, error) {
	if f == "" {
		return "", false, errors.New("no dashboard")
	}
	return string(f), false, nil
}

// newTestClient spins up the real server backed by a fresh temp-dir SQLite store
// and returns a connected client session. Everything is torn down via t.Cleanup.
func newTestClient(t *testing.T) *mcp.ClientSession {
	t.Helper()
	return newTestClientDash(t, testDashURL)
}

// newTestClientDash is newTestClient with an explicit dashboard URL, so tests
// can also exercise the no-dashboard ("") wiring.
func newTestClientDash(t *testing.T, dashURL string) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()

	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	// Two ends of one pipe. Server connects before the client, because the
	// client initializes the MCP session during its own connect.
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := tools.NewServer(st, fixedDash(dashURL)).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { clientSession.Close() })

	return clientSession
}

// callEnvelope calls a tool and decodes its single text block as an envelope.
func callEnvelope(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("%s: want 1 content block, got %d", name, len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s: want *mcp.TextContent, got %T", name, res.Content[0])
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(text.Text), &env); err != nil {
		t.Fatalf("%s: decode envelope: %v\nraw: %s", name, err, text.Text)
	}
	return env
}

func TestPing(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "ping"})
	if err != nil {
		t.Fatalf("call ping: %v", err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("want 1 content block, got %d", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("want *mcp.TextContent, got %T", res.Content[0])
	}
	if text.Text != "pong" {
		t.Errorf("ping = %q, want %q", text.Text, "pong")
	}
}
