#!/bin/sh
# Claude Code statusLine command for mago: prints the active lane's deep
# link (with task id, stage, and subject) in one line, or nothing when no
# dashboard is running or no lane is open — the status line must never show
# garbage or block. Wire it up in ~/.claude/settings.json:
#
#   "statusLine": {
#     "type": "command",
#     "command": "/path/to/mago-mcp/scripts/mago-statusline.sh",
#     "refreshInterval": 5
#   }
#
# Honors MAGO_DASH_ADDR, the same override the server binds to — including
# the host-less ":port" form (an all-interfaces bind is reachable on
# loopback, so probe it there).
addr="${MAGO_DASH_ADDR:-127.0.0.1:8787}"
case "$addr" in :*) addr="127.0.0.1${addr}" ;; esac
curl -fsS --max-time 0.3 "http://${addr}/statusline" 2>/dev/null || true
