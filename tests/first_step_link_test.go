package tests

import (
	"strings"
	"testing"
)

// These tests define the first-step link guarantee: task_create and
// task_start always come back with the dashboard link — and when the
// dashboard truly cannot be ensured, the reply SAYS so in issues instead of
// silently dropping the field. Since the status line became the link's home
// (user decision 2026-07-21), the next hints must NOT instruct chat mentions
// of it — the field stays as the machine-readable fallback, the chat stays
// clean.

func TestFirstStepHintsDontMentionLinkInChat(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	created := callEnvelope(t, cs, "task_create", map[string]any{"subject": "link me"})
	if _, present := created["dashboard_url"]; !present {
		t.Errorf("task_create should still carry dashboard_url as the fallback, got %v", created)
	}
	if next, _ := created["next"].(string); strings.Contains(next, "show the user") {
		t.Errorf("task_create next must not instruct chat mentions of the link, got %q", next)
	}

	started := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	if _, present := started["dashboard_url"]; !present {
		t.Errorf("task_start should still carry dashboard_url as the fallback, got %v", started)
	}
	next, _ := started["next"].(string)
	if strings.Contains(next, "show the user") {
		t.Errorf("task_start next must not instruct chat mentions of the link, got %q", next)
	}
	// Stale steering fixed: the first move after a lane opens is design.
	if !strings.Contains(next, "design") || strings.Contains(next, "'red'") {
		t.Errorf("task_start next should steer to design, not red, got %q", next)
	}

	// The idempotent already-open path follows the same contract.
	again := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	if next, _ := again["next"].(string); strings.Contains(next, "show the user") {
		t.Errorf("repeat task_start next must not instruct chat mentions of the link, got %q", next)
	}
}

func TestFirstStepsSayWhyWhenDashboardDown(t *testing.T) {
	t.Parallel()
	cs := newTestClientDash(t, "")

	created := callEnvelope(t, cs, "task_create", map[string]any{"subject": "no dash"})
	if _, present := created["dashboard_url"]; present {
		t.Errorf("no dashboard: dashboard_url should be omitted, got %v", created["dashboard_url"])
	}
	issues, _ := created["issues"].([]any)
	if len(issues) == 0 || !strings.Contains(issues[0].(string), "dashboard") {
		t.Errorf("task_create should say WHY the link is missing, got issues %v", created["issues"])
	}

	started := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	if _, present := started["dashboard_url"]; present {
		t.Errorf("no dashboard: dashboard_url should be omitted, got %v", started["dashboard_url"])
	}
	issues, _ = started["issues"].([]any)
	if len(issues) == 0 || !strings.Contains(issues[0].(string), "dashboard") {
		t.Errorf("task_start should say WHY the link is missing, got issues %v", started["issues"])
	}

	// The idempotent already-open path degrades the same way.
	again := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	if _, present := again["dashboard_url"]; present {
		t.Errorf("no dashboard: repeat task_start should omit dashboard_url, got %v", again["dashboard_url"])
	}
	issues, _ = again["issues"].([]any)
	if len(issues) == 0 || !strings.Contains(issues[0].(string), "dashboard") {
		t.Errorf("repeat task_start should say WHY the link is missing, got issues %v", again["issues"])
	}
}
