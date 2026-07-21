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

## Roadmap (step by step)

- [x] 0. Project skeleton + GitHub repo
- [x] 1. Barebones MCP server: one `ping` tool over stdio — install and call it from Claude Code
- [x] 2. SQLite store + self-applying migrations on startup
- [x] 3. A tiny owned task store: create / read / update, with self-describing `{ok, next, issues}` returns
- [x] 4. Lane / worktree tracking + a live git-diff dashboard
- [x] 5. Dashboard embedded in the MCP server + clickable `dashboard_url` per lane — self-healing: lane tools re-verify (and re-bind if needed) on every call, so a handed-out link is never dead
- [x] 6. TDD stage gate: plan → red → green via `task_advance` with test-output evidence; completion requires green
- [x] 7. Review gate: three checkers (security, validity, coverage vs the task's brief) report via `review_report`, a closing step decides ship/revise via `review_close`; completion requires a ship made at the current stage head
- [x] 8. Dashboard timeline: per-lane step tracker (plan → red → green → review → done) above the diff, checker chips for the current round (pass/fail/pending/stale), and a revise banner naming which checker denied and why
- [x] 9. Design stage: plan → design → red — `task_advance` to `design` carries the investigation as evidence (root cause with file:line facts, alternatives considered, chosen approach, class sweep) before any TDD red
- [x] 10. Drift check: after green, before the verifiers — a cheap pass (criteria coverage, scope, test fidelity vs the brief) that catches implementation drift before review effort is spent, recorded with `drift_check`; review reports are refused until the current code has a passing one
- [x] 11. Risk-scaled checker roster: small/docs-only diffs run fewer checkers — `review_scope` takes the lane's verbatim `git diff --numstat --no-renames`, derives and records the round's roster (docs-only → coverage; small → security + validity; else all three), and `review_close` requires exactly that roster; no declaration means all three
- [x] 12. Consolidator seat: a fourth agent that reads the round's reports (via `task_read`), applies the FP screen, and records a proposed decision with `review_consolidate` — `review_close` is refused until the consolidation is the round's last word (a stage move or any later report voids it), and the close reply carries the proposal (overruling it lands in `issues`)  ← you are here
- [ ] 13. … richer harness functionality, added as real needs arise

## Design principles (borrowed from studying team-harness)

- **Server-side gates** — rules live at the write, not in the prompt.
- **Self-describing returns** — every tool says what happened and what to do next.
- **Derive, don't store** — compute what you can instead of persisting it.
- **Keep the server git-blind** — it stores worktree paths; git runs outside it.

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
