package tests

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// startLane opens a lane for a task — the enforced first step (worktree +
// dashboard link) every stage move now requires. repo_path only has to be an
// existing directory: the server composes git commands, it never runs them.
func startLane(t *testing.T, cs *mcp.ClientSession, id float64) {
	t.Helper()
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": id, "repo_path": t.TempDir()})
	if env["ok"] != true {
		t.Fatalf("task_start not ok: %v", env)
	}
}

// These tests define the lane-first gate: the worktree + clickable dashboard
// link are the enforced first step of every task. task_create already hands
// out the live dashboard base URL, no stage moves happen until task_start
// opened a lane (the reply that carries the worktree command and the lane's
// deep link), and every task_advance keeps the lane link in front of the
// caller.

func TestAdvanceRefusedWithoutLane(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "no lane yet"})
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	if env["ok"] != false || env["reason"] != "no-lane" {
		t.Fatalf("advance without a lane: want no-lane, got: %v", env)
	}
	// The refusal steers to the mandatory first step.
	if next, _ := env["next"].(string); !strings.Contains(next, "task_start") {
		t.Errorf("next should point at task_start, got %q", next)
	}
}

func TestTaskCreateHandsOutDashboardLink(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "link me"})
	if env["dashboard_url"] != testDashURL {
		t.Errorf("task_create dashboard_url = %v, want %q", env["dashboard_url"], testDashURL)
	}
	if next, _ := env["next"].(string); !strings.Contains(next, "task_start") {
		t.Errorf("next should name task_start as the first step, got %q", next)
	}
}

func TestTaskCreateOmitsDeadDashboardLink(t *testing.T) {
	t.Parallel()
	cs := newTestClientDash(t, "")
	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "no dash"})
	if _, present := env["dashboard_url"]; present {
		t.Errorf("no dashboard available: dashboard_url should be omitted, got %v", env["dashboard_url"])
	}
}

func TestTaskAdvanceOmitsDeadDashboardLink(t *testing.T) {
	t.Parallel()
	cs := newTestClientDash(t, "")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "no dash"})
	startLane(t, cs, 1)
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	if env["ok"] != true {
		t.Fatalf("advance should succeed without a dashboard: %v", env)
	}
	if _, present := env["dashboard_url"]; present {
		t.Errorf("no dashboard available: dashboard_url should be omitted, got %v", env["dashboard_url"])
	}
}

func TestTaskAdvanceCarriesLaneLink(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "keep the link close"})
	startLane(t, cs, 1)
	env := callEnvelope(t, cs, "task_advance", map[string]any{
		"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	if env["ok"] != true {
		t.Fatalf("advance with a lane should succeed: %v", env)
	}
	if env["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("task_advance dashboard_url = %v, want the lane deep link", env["dashboard_url"])
	}
}
