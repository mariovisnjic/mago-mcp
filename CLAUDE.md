# mago-mcp — project instructions

A minimal Model Context Protocol server in Go + SQLite, built from scratch as a
learning project — one deliberate piece at a time, understanding every line. See
`README.md` for the roadmap.

## Commit rules

- **Never add a `Co-Authored-By` trailer** (or any AI-attribution line) to commits
  in this repo.

## Build / test / dev loop

```sh
go build -o mago-mcp .   # compile the binary
go test ./...            # run tests
go vet ./...             # static checks
```

After a server code change, rebuild (`go build -o mago-mcp .`) and reconnect the
server in Claude Code (`/mcp`) — the installed launcher runs the compiled binary,
so a rebuild is required for changes to take effect.

## Conventions

- Never write to stdout from server code — stdout is the MCP JSON-RPC channel. Log
  to stderr (`log`) only.
- Grow the tool surface one piece at a time; keep each step small and tested.
