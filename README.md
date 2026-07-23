# mago-mcp

A minimal [Model Context Protocol](https://modelcontextprotocol.io) server, written in
Go with SQLite, built from scratch as a learning project — one deliberate piece at a
time, understanding every line.

## Why

A personal, self-owned task/orchestration harness for Claude Code.

## Stack

- **Go** — a single static binary, nothing to provision.
- **SQLite** — the store is one file; migrations self-apply on first run. No Docker, no
  Postgres, no bootstrap step.
- **stdio transport** — Claude Code launches the binary and talks to it over
  stdin/stdout (no port).

## Design principles

- **Server-side gates** — rules live at the write, not in the prompt.
- **Self-describing returns** — every tool says what happened and what to do next.
- **Derive, don't store** — compute what you can instead of persisting it.
- **Keep the server git-blind** — it stores worktree paths; git runs outside it.

## How it runs (the dispatch model)

mago is the store and the gates; the **lead** — the main Claude Code session —
is the orchestrator, and it does not do the work itself. Each step of a task's
lifecycle (investigate, write the failing tests, implement, and each review
seat) runs as a **background subagent**, so the lead stays free to talk with
you while the work runs. mago never spawns agents — it can't, it's a stdio MCP
server; the lead spawns them with the Agent tool and, on each completion,
records the result through mago's gated tools and advances the stage.

Watch it happen on the dashboard: the live git-diff updates in real time as a
subagent writes code in the lane's worktree. (The step-tracker reflects the
last *completed* stage — a stage is recorded when it finishes, with its
evidence — so it trails the in-flight work by one step; the diff is the live
signal.) An **agent-running chip** covers the stages the diff doesn't: the lead
records each spawned subagent (`dispatch_open`) and clears it on the completion
wake-up (`dispatch_close`), so stage-less work that writes no code — investigate
and the parallel review seats — is visible while it runs.

## Build & run

```sh
go build -o mago-mcp ./cmd/mago-mcp     # MCP server (installed in Claude Code)
go build -o mago-dash ./cmd/dashboard   # standalone dashboard (optional)
```

The MCP server embeds the dashboard: while a mago session is connected it serves
http://127.0.0.1:8787 itself (`MAGO_DASH_ADDR` overrides), and the lane tools
return a clickable `dashboard_url` per lane. `./mago-dash` remains for a
dashboard that outlives the session; whichever process binds the port first
serves it, and the others reuse it.

## Status line (the sticky lane link)

The dashboard serves `/statusline`: one plain-text line with the active lane's
deep link, task id, stage and subject (`mago #17 [red] Status-line surface …
http://127.0.0.1:8787/#lane-17 +1`), picking the most recently updated lane and
counting the rest — and nothing at all when no lane is open. Wire it into
Claude Code so the link sits under the input box instead of depending on chat,
via `~/.claude/settings.json`:

```json
"statusLine": {
  "type": "command",
  "command": "/path/to/mago-mcp/scripts/mago-statusline.sh",
  "refreshInterval": 5
}
```

The script (`scripts/mago-statusline.sh`) curls the endpoint with a 300ms cap
and prints nothing when no dashboard is running — the status line never shows
garbage and never blocks. It honors `MAGO_DASH_ADDR` like the server does.
