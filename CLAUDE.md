# mago-mcp — project instructions

A minimal Model Context Protocol server in Go + SQLite, built from scratch as a
learning project — one deliberate piece at a time, understanding every line. See
`README.md` for the roadmap.

## Commit rules

- **Never add a `Co-Authored-By` trailer** (or any AI-attribution line) to commits
  in this repo.

## Layout

Two binaries under `cmd/`, shared code under `internal/`:

- `cmd/mago-mcp` — the MCP server (stdio, launched by Claude Code); also embeds
  and serves the dashboard while it runs
- `cmd/dashboard` — the same dashboard as an optional standalone binary (for a
  view that outlives the MCP session)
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
(`/mcp`) — the installed launcher runs the compiled binary. The server embeds the
dashboard at http://127.0.0.1:8787 (`MAGO_DASH_ADDR` overrides); `./mago-dash`
is the optional standalone that outlives the session. Whichever process binds
the port first serves; the rest detect it via `/healthz` and reuse it.

## Conventions

- Never write to stdout from server code — stdout is the MCP JSON-RPC channel. Log
  to stderr (`log`) only.
- Grow the tool surface one piece at a time; keep each step small and tested.
- Tasks follow TDD order, enforced by the server: write failing tests and
  `task_advance` to `red` (with the failing output as evidence), implement,
  `task_advance` to `green` (passing output), only then complete. Build mago
  itself the same way — red run before implementation, green run after.
