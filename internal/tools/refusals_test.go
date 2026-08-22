package tools

import (
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// Task 163: store.ErrTaskClosed is hand-mapped to a refusal at 11 call sites
// (9 distinct texts, one — review_close.go:122 — an accidental divergence
// with no reopen instruction); store.ErrNotGreen at 7 sites (5 texts);
// store.ErrNoDriftPass at 3 sentinel-mapped call sites plus a 4th,
// non-sentinel equivalent at task_update.go:131-141 (a bool check,
// DriftPassCurrent, with its own hand-written text) — all verified by
// grep + reading every site across internal/tools/*.go during this task's
// design stage. This file pins the shared table's existence and a couple of
// representative outputs per sentinel, per the design evidence's chosen
// approach (taskClosedRefusal/notGreenRefusal/noDriftPassRefusal, each keyed
// by the calling tool's own name — the riskClassRefusal shape,
// task_create.go:49-60, generalised from one `if tool == ...` branch to a
// small per-tool table).
//
// RED: taskClosedRefusal, notGreenRefusal and noDriftPassRefusal do not exist
// yet on this branch — compile failure.

// TestTaskClosedRefusalSharedTable checks two representative tools: "verify"
// (one of the nine sites sharing the "reopen ... in_progress" family) and
// "review_close" (the one accidental divergence this task's fix targets —
// review_close must land in the SAME family as review_report/review_scope/
// review_consolidate, all "aren't reviewed", not keep its bare "the task is
// already closed" sentence).
func TestTaskClosedRefusalSharedTable(t *testing.T) {
	err := store.ErrTaskClosed
	cases := []struct {
		tool        string
		wantContain []string
	}{
		{"verify", []string{"reopen", "in_progress"}},
		{"review_close", []string{"reviewed", "reopen", "in_progress"}},
	}
	for _, c := range cases {
		env := taskClosedRefusal(c.tool, err)
		if ok, _ := env["ok"].(bool); ok {
			t.Errorf("%s: taskClosedRefusal produced ok=true, want a refusal", c.tool)
		}
		if reason, _ := env["reason"].(string); reason != "task-closed" {
			t.Errorf("%s: reason = %q, want task-closed", c.tool, reason)
		}
		next, _ := env["next"].(string)
		for _, want := range c.wantContain {
			if !strings.Contains(next, want) {
				t.Errorf("%s: next = %q, want it to contain %q", c.tool, next, want)
			}
		}
	}

	// The exact fix: review_close's text must no longer be the bare divergent
	// sentence review_close.go:122 has today.
	closeNext, _ := taskClosedRefusal("review_close", err)["next"].(string)
	if closeNext == "the task is already closed" {
		t.Errorf("review_close's taskClosedRefusal is still the old divergent text: %q", closeNext)
	}
}

// TestTaskStartKeepsItsOwnLiteral: task_start's ErrTaskClosed text is a
// DELIBERATE divergence (task_start_closed_test.go, task 154) — it names
// status=pending, not in_progress, because task_start is the first writer in
// a task's life. taskClosedRefusal's shared table must NOT know a "task_start"
// entry that says "in_progress": task_start.go keeps composing its own
// literal reply.Fail call, outside this table, exactly as it does today.
func TestTaskStartKeepsItsOwnLiteral(t *testing.T) {
	if _, ok := taskClosedVerb["task_start"]; ok {
		t.Errorf("taskClosedVerb has a \"task_start\" entry: %v — task_start's reopen route is a different "+
			"STATUS (pending, not in_progress), so it must not be folded into the shared in_progress template; "+
			"it keeps composing its own reply.Fail literal, the way task_start.go:120 does today", taskClosedVerb)
	}
}

func TestNotGreenRefusalSharedTable(t *testing.T) {
	err := store.ErrNotGreen
	env := notGreenRefusal("verify", err)
	if reason, _ := env["reason"].(string); reason != "not-green" {
		t.Errorf("reason = %q, want not-green", reason)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "green") {
		t.Errorf("next = %q, want it to mention reaching stage 'green'", next)
	}
}

func TestNoDriftPassRefusalSharedTable(t *testing.T) {
	err := store.ErrNoDriftPass
	env := noDriftPassRefusal("review_close", err)
	if reason, _ := env["reason"].(string); reason != "no-drift-pass" {
		t.Errorf("reason = %q, want no-drift-pass", reason)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "drift") {
		t.Errorf("next = %q, want it to mention drift", next)
	}
}
