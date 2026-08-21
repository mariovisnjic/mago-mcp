package tests

import (
	"strings"
	"testing"
)

// These tests define task 22: the name seam hardened at both ends — the
// task_create name input is capped like its sibling fields, and the
// composed worktree_add_command stays byte-identical for legal names (the
// branch is refused at the write when unsafe, never quoted around).
// Written before the implementation, per the workflow.

func TestOversizeNameRefused(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	big := strings.Repeat("a", 65*1024)
	env := callEnvelope(t, cs, "task_create", map[string]any{
		"subject": "x", "name": big})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("oversize name: want invalid-argument, got ok=%v reason=%v", env["ok"], env["reason"])
	}
}

// TestBaseRefRejectsLeadingDash pins the mirror seam: base_ref reaches the
// composed git command in the commit-ish position, so a leading-dash value
// (a git flag like --force) must be refused — the same anchor safeBranch
// gets, on its documented mirror safeRef.
func TestBaseRefRejectsLeadingDash(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "name": "seam"})
	env := callEnvelope(t, cs, "task_start", map[string]any{
		"task_id": 1, "repo_path": t.TempDir(), "base_ref": "--force"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("leading-dash base_ref: want invalid-argument, got ok=%v reason=%v", env["ok"], env["reason"])
	}
}

// TestWorktreeAddCommandByteIdentical pins the acceptance criterion: for a
// legal name the pasteable command is exactly the unquoted-branch form —
// hardening must refuse unsafe branches at the write, not re-quote the
// command every operator has been pasting.
func TestWorktreeAddCommandByteIdentical(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "name": "seam"})
	repo := t.TempDir()
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if env["ok"] != true {
		t.Fatalf("task_start not ok: %v", env)
	}
	wt, _ := env["worktree_path"].(string)
	want := "git -C '" + repo + "' worktree add -b mago/1-seam '" + wt + "' 'main'"
	if got, _ := env["worktree_add_command"].(string); got != want {
		t.Errorf("worktree_add_command = %q, want byte-identical %q", got, want)
	}
}
