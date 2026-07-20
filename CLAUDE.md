# mago-mcp — project instructions

A minimal Model Context Protocol server in Go + SQLite, built from scratch as a
learning project — one deliberate piece at a time, understanding every line. See
`README.md` for the roadmap.

## Commit rules

- **Never add a `Co-Authored-By` trailer** (or any AI-attribution line) to commits
  in this repo.

## Layout

Two binaries under `cmd/`, shared code under `internal/`:

- `cmd/mago-mcp` — the MCP server (stdio, launched by Claude Code)
- `cmd/dashboard` — the loopback web dashboard (long-running, you start it)
- `internal/store` — SQLite data layer + migrations
- `internal/reply` — the `{ok,next,issues}` envelope (MCP tools)
- `internal/tools` — one file per MCP tool
- `internal/dashboard` — dashboard HTTP handler + read-only git helper

## Build / test / dev loop

```sh
go build -o mago-mcp ./cmd/mago-mcp    # the MCP server binary
go build -o mago-dash ./cmd/dashboard  # the dashboard binary
go test ./...                          # run all tests
go vet ./...                           # static checks
```

After an MCP-server code change, rebuild `mago-mcp` and reconnect in Claude Code
(`/mcp`) — the installed launcher runs the compiled binary. Run the dashboard
with `./mago-dash` (defaults to http://127.0.0.1:8787).

## Conventions

- Never write to stdout from server code — stdout is the MCP JSON-RPC channel. Log
  to stderr (`log`) only.
- Grow the tool surface one piece at a time; keep each step small and tested.
