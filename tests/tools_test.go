package tests

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTaskCreateAndRead(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	created := callEnvelope(t, cs, "task_create", map[string]any{"subject": "first task"})
	if created["ok"] != true {
		t.Fatalf("task_create not ok: %v", created)
	}
	// JSON numbers decode to float64.
	id, ok := created["task_id"].(float64)
	if !ok || id != 1 {
		t.Fatalf("task_create task_id = %v, want 1", created["task_id"])
	}

	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": id})
	if read["ok"] != true {
		t.Fatalf("task_read not ok: %v", read)
	}
	if read["subject"] != "first task" {
		t.Errorf("subject = %v, want %q", read["subject"], "first task")
	}
	if read["status"] != "pending" {
		t.Errorf("status = %v, want %q", read["status"], "pending")
	}
}

func TestTaskCreateRejectsEmptySubject(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "   "})
	if env["ok"] != false {
		t.Fatalf("want ok=false for empty subject, got: %v", env)
	}
	if env["reason"] != "invalid-argument" {
		t.Errorf("reason = %v, want %q", env["reason"], "invalid-argument")
	}
}

// TestTaskCreateRejectsOverlongRepo is task 158(d) / finding 66: repo
// (cleanRepoArg, internal/tools/lane.go:65-75) is the one free-text field
// with no 64KB length screen — every sibling free-text field on task_create
// (subject, brief, name) already has one via tooLong. cleanRepoArg
// deliberately skips the os.Stat task_start uses (the target need not exist
// yet for a pending task), so nothing else bounds it: an absolute-but-huge
// value is accepted and stored uncapped, then echoed on every future
// task_read/task_list/finding_list render.
func TestTaskCreateRejectsOverlongRepo(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	huge := "/" + strings.Repeat("a", 70*1024)
	env := callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "repo": huge})
	if env["ok"] != false {
		t.Fatalf("task_create(repo=70KB absolute path) was accepted: %v — finding 66's self-DoS is reachable: "+
			"an oversized repo_path is stored uncapped and re-rendered on every future read", env)
	}
	if env["reason"] != "invalid-argument" {
		t.Errorf("reason = %v, want invalid-argument", env["reason"])
	}
	issues, _ := env["issues"].([]any)
	named := false
	for _, iss := range issues {
		if s, ok := iss.(string); ok && strings.Contains(s, "64KB") {
			named = true
		}
	}
	if !named {
		t.Errorf("issues should name the 64KB length limit (finding 66's fix), got: %v", issues)
	}
}

func TestTaskReadNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 999})
	if env["ok"] != false {
		t.Fatalf("want ok=false for missing task, got: %v", env)
	}
	if env["reason"] != "not-found" {
		t.Errorf("reason = %v, want %q", env["reason"], "not-found")
	}
}

func TestTaskListEmptyThenPopulated(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	empty := callEnvelope(t, cs, "task_list", map[string]any{})
	if empty["count"].(float64) != 0 {
		t.Fatalf("fresh store count = %v, want 0", empty["count"])
	}

	callEnvelope(t, cs, "task_create", map[string]any{"subject": "one"})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "two"})

	full := callEnvelope(t, cs, "task_list", map[string]any{})
	if full["count"].(float64) != 2 {
		t.Fatalf("count after 2 creates = %v, want 2", full["count"])
	}
	tasks := full["tasks"].([]any)
	if len(tasks) != 2 {
		t.Fatalf("len(tasks) = %d, want 2", len(tasks))
	}
}

func TestTaskListStatusFilter(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "stays pending"})
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "gets started"})
	callEnvelope(t, cs, "task_update", map[string]any{"task_id": 2, "status": "in_progress"})

	inProgress := callEnvelope(t, cs, "task_list", map[string]any{"status": "in_progress"})
	if inProgress["count"].(float64) != 1 {
		t.Fatalf("in_progress count = %v, want 1", inProgress["count"])
	}
}

func TestTaskListRejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_list", map[string]any{"status": "bogus"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for bad status filter, got: %v", env)
	}
}

func TestTaskUpdateStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "finish me"})

	// Completion is gated on green plus a shipped review, so walk both first.
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "failing"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "passing"})
	reviewAndShip(t, cs, 1)

	upd := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "completed"})
	if upd["ok"] != true {
		t.Fatalf("update not ok: %v", upd)
	}
	if upd["status"] != "completed" {
		t.Errorf("status after update = %v, want %q", upd["status"], "completed")
	}

	// Confirm it persisted via a fresh read.
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1})
	if read["status"] != "completed" {
		t.Errorf("read-back status = %v, want %q", read["status"], "completed")
	}
}

func TestTaskUpdateNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 999, "status": "completed"})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("want not-found, got: %v", env)
	}
}

func TestTaskUpdateRejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": "bogus"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for bad status, got: %v", env)
	}
}

// TestTaskUpdateTrimsStatusLikeTaskList is task 158(b): task_update's status
// check (task_update.go:61-66) is the only vocabulary refusal in the whole
// tool surface that does not TrimSpace before validating — task_list.go trims
// the identical vocabulary (ValidStatuses), so " completed" (a leading space)
// passes task_list's filter but is refused by task_update. Isolated from the
// TDD/review gates by walking a task all the way to a legitimately shippable
// green state first, so the only variable under test is the untrimmed status
// string itself.
func TestTaskUpdateTrimsStatusLikeTaskList(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "finish me"})
	startLane(t, cs, 1)
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "design", "evidence": "investigated"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "failing"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "passing"})
	reviewAndShip(t, cs, 1)

	// Sanity check: task_list already trims the identical vocabulary, so a
	// leading-space filter value is accepted there.
	if env := callEnvelope(t, cs, "task_list", map[string]any{"status": " completed"}); env["ok"] != true {
		t.Fatalf("task_list(status=\" completed\") not ok — the sanity check this test's asymmetry claim rests "+
			"on just broke: %v", env)
	}

	upd := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": " completed"})
	if upd["ok"] != true {
		t.Fatalf("task_update(status=\" completed\") not ok: %v — task_list.go trims this identical vocabulary "+
			"before validating (TrimSpace), so a leading space must not turn a legal status into an unknown one",
			upd)
	}
	if upd["status"] != "completed" {
		t.Errorf("status after update = %v, want %q", upd["status"], "completed")
	}
}

// TestTaskUpdateStatusRefusalDoesNotEchoAWholeArgumentBack is task 158(b)'s
// other half: task_update.go:61-66 interpolates *in.Status raw into the
// refusal instead of calling truncEcho, unlike every sibling vocabulary
// refusal (task_list, finding_list, finding_resolve, review_report,
// drift_check, review_consolidate, review_close, verify, dispatch_list,
// task_advance — see tests/findings_test.go's
// TestRefusalsDoNotEchoAWholeArgumentBack, whose own "every vocabulary
// refusal outside the findings surface" sweep table omits task_update,
// which is exactly how this survived).
//
// A raw byte-ceiling check on the WHOLE reply (mirroring that test's own
// screen verbatim) turns out NOT to discriminate this bug: reply.Emit's
// general reply-budget backstop (internal/reply/reply.go's truncateEnvelope)
// already catches an over-32KB envelope structurally — but a reply.Fail()
// envelope carries no field except the protected skeleton (ok/reason/next/
// issues), so that backstop's normal per-field truncation loop finds nothing
// truncatable and falls through to its own last-resort fallback, which
// DISCARDS `issues` entirely and substitutes a generic "reply truncated..."
// note that never mentions "status" at all. So today's reply already comes
// back small — just gutted of any diagnostic content — which is arguably
// worse than the ~71KB the historical un-truncEcho'd bug produced elsewhere,
// and a bare size assertion cannot tell the two apart. The actual defect
// this test pins is that the specific, legible, truncEcho'd complaint
// ("unknown status: sss…(N bytes)") that every sibling site produces is
// missing — replaced by content that names nothing about what was rejected.
func TestTaskUpdateStatusRefusalDoesNotEchoAWholeArgumentBack(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	huge := strings.Repeat("s", 70*1024)
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1, "status": huge})
	if env["ok"] != false {
		t.Fatalf("task_update(status=70KB) was accepted: %v", env)
	}
	issues, _ := env["issues"].([]any)
	joined := ""
	for _, iss := range issues {
		if s, ok := iss.(string); ok {
			joined += s
		}
	}
	if !strings.Contains(joined, "unknown status:") {
		t.Errorf("task_update's refusal of an oversized status should name that (truncEcho'd) in issues, like "+
			"every sibling vocabulary refusal does — instead the diagnostic was lost entirely: %v", issues)
	}
	raw, _ := json.Marshal(env)
	if len(raw) > 1024 {
		t.Errorf("task_update's refusal of a 70KB status is %d bytes — once truncEcho is applied at the source "+
			"(task_update.go), the reply-budget's own last-resort fallback should never even need to fire",
			len(raw))
	}
}

func TestTaskUpdateRejectsNoFields(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_update", map[string]any{"task_id": 1})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument when no fields given, got: %v", env)
	}
}

func TestTaskStartOpensLane(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "Fix the thing"})

	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if env["ok"] != true {
		t.Fatalf("task_start not ok: %v", env)
	}
	if env["status"] != "in_progress" {
		t.Errorf("status = %v, want in_progress", env["status"])
	}
	branch, _ := env["branch"].(string)
	if !strings.HasPrefix(branch, "mago/1-") {
		t.Errorf("branch = %q, want prefix mago/1-", branch)
	}
	wt, _ := env["worktree_path"].(string)
	// Since task 20, lane artifacts lead with the task's obvious name.
	if !strings.Contains(wt, ".worktrees/1-") {
		t.Errorf("worktree_path = %q, want to contain .worktrees/1-<name>", wt)
	}
	if _, ok := env["worktree_add_command"].(string); !ok {
		t.Error("missing worktree_add_command")
	}
	if watch, _ := env["watch_command"].(string); !strings.Contains(watch, wt) {
		t.Errorf("watch_command %q should reference worktree_path %q", watch, wt)
	}
	if env["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("dashboard_url = %v, want %s/#lane-1", env["dashboard_url"], testDashURL)
	}
}

// TestTaskStartWithoutDashboard covers the degraded wiring: with no dashboard
// URL the envelope must omit the field rather than hand out a dead link.
func TestTaskStartWithoutDashboard(t *testing.T) {
	t.Parallel()
	cs := newTestClientDash(t, "")
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "no dash"})
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	if env["ok"] != true {
		t.Fatalf("task_start not ok: %v", env)
	}
	if _, present := env["dashboard_url"]; present {
		t.Errorf("dashboard_url should be omitted without a dashboard, got %v", env["dashboard_url"])
	}
}

func TestTaskStartIdempotent(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "twice"})
	first := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	second := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if second["ok"] != true {
		t.Fatalf("second start not ok: %v", second)
	}
	if first["branch"] != second["branch"] {
		t.Errorf("branch changed on re-start: %v -> %v", first["branch"], second["branch"])
	}
}

// TestTaskStartIdempotentReturnsFullLaneContract is task 158(a): the fresh
// path (task_start.go's non-idempotent branch) returns worktree_add_command
// and base_ref; the idempotent branch (task_start.go:63-83, "if a lane is
// already open, return it instead of clobbering") omits both. mago is
// git-blind — the composed command is the only artifact — so a lead whose
// worktree directory was deleted and who re-calls task_start on an
// already-open lane has no route to recreate it today.
func TestTaskStartIdempotentReturnsFullLaneContract(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "recreate me"})
	first := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if first["ok"] != true {
		t.Fatalf("first task_start not ok: %v", first)
	}
	second := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	if second["ok"] != true {
		t.Fatalf("second (idempotent) task_start not ok: %v", second)
	}

	wac, _ := second["worktree_add_command"].(string)
	if wac == "" {
		t.Errorf("idempotent task_start missing worktree_add_command — a lead whose worktree directory was "+
			"deleted has no route to recreate it (mago never runs git, so the composed command is the only "+
			"artifact): %v", second)
	}
	if fwac, _ := first["worktree_add_command"].(string); wac != fwac {
		t.Errorf("worktree_add_command changed across idempotent calls: %q -> %q", fwac, wac)
	}

	baseRef, _ := second["base_ref"].(string)
	if baseRef == "" {
		t.Errorf("idempotent task_start missing base_ref: %v", second)
	}
	if fbase, _ := first["base_ref"].(string); baseRef != fbase {
		t.Errorf("base_ref changed across idempotent calls: %q -> %q", fbase, baseRef)
	}
}

// TestTaskStartIdempotentDeclaresIgnoredRepoMismatch is task 158(a)'s other
// half: the idempotent branch validates repo_path/base_ref (they reach the
// same checks the fresh path uses) and then silently discards them — a
// caller passing a DIFFERENT repo_path on a re-call gets no indication its
// argument had no effect. The lane is bound to the ORIGINALLY recorded repo
// (a git worktree's administrative data lives under that repo's .git, so it
// cannot be silently relocated by mago), so the fix is to keep using the
// recorded repo_path and declare the mismatch, never to silently swap it in
// or drop it without comment.
func TestTaskStartIdempotentDeclaresIgnoredRepoMismatch(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repoA := t.TempDir()
	repoB := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "moved repo"})
	first := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repoA})
	if first["ok"] != true {
		t.Fatalf("first task_start not ok: %v", first)
	}

	second := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repoB})
	if second["ok"] != true {
		t.Fatalf("second task_start (different repo_path) not ok: %v", second)
	}
	if second["repo_path"] != repoA {
		t.Errorf("repo_path = %v, want the ORIGINALLY recorded %q — a git worktree can't be relocated by mago",
			second["repo_path"], repoA)
	}
	issues, _ := second["issues"].([]any)
	found := false
	for _, iss := range issues {
		if s, ok := iss.(string); ok && strings.Contains(s, repoB) {
			found = true
		}
	}
	if !found {
		t.Errorf("issues should declare the ignored repo_path=%s argument, got: %v", repoB, second["issues"])
	}
}

func TestTaskStartNotFound(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 999, "repo_path": t.TempDir()})
	if env["ok"] != false || env["reason"] != "not-found" {
		t.Fatalf("want not-found, got: %v", env)
	}
}

func TestTaskStartRejectsRelativeRepoPath(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": "relative/path"})
	if env["ok"] != false || env["reason"] != "invalid-argument" {
		t.Fatalf("want invalid-argument for relative repo_path, got: %v", env)
	}
}

// TestTaskStartNextWarnsAboutBase pins the operator reminder: the fresh-lane
// `next` must name the base ref the worktree is cut from and warn that
// prerequisite work has to be committed to that ref first, or it won't be in
// the lane. It must use the actual base value, not a hardcoded "main".
func TestTaskStartNextWarnsAboutBase(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)

	// Default base (main).
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "default base"})
	env := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": t.TempDir()})
	next, _ := env["next"].(string)
	if !strings.Contains(next, "main") {
		t.Errorf("next should name the base ref (main), got %q", next)
	}
	if !strings.Contains(next, "commit") {
		t.Errorf("next should remind to commit prerequisite work, got %q", next)
	}

	// Explicit non-default base must be named, not the literal "main".
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "custom base"})
	env2 := callEnvelope(t, cs, "task_start", map[string]any{"task_id": 2, "repo_path": t.TempDir(), "base_ref": "develop"})
	next2, _ := env2["next"].(string)
	if !strings.Contains(next2, "develop") {
		t.Errorf("next should name the actual base ref (develop), got %q", next2)
	}
}

func TestLaneWatchBeforeStart(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	env := callEnvelope(t, cs, "lane_watch", map[string]any{"task_id": 1})
	if env["ok"] != false || env["reason"] != "no-lane" {
		t.Fatalf("want no-lane before start, got: %v", env)
	}
}

func TestLaneWatchAfterStart(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})
	env := callEnvelope(t, cs, "lane_watch", map[string]any{"task_id": 1})
	if env["ok"] != true {
		t.Fatalf("lane_watch not ok: %v", env)
	}
	if _, ok := env["watch_command"].(string); !ok {
		t.Error("missing watch_command")
	}
	if env["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("dashboard_url = %v, want %s/#lane-1", env["dashboard_url"], testDashURL)
	}
}

// TestTaskListSurfacesLane pins that the lane fields are still available from
// task_list — behind `lane: true` since task 83. The row is lean by default
// (watch_command alone is a ~250-byte shell one-liner per row, and the full
// list was refused by the client for exceeding its token ceiling); the lean
// default itself is pinned by TestTaskListLeanByDefault.
func TestTaskListSurfacesLane(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	repo := t.TempDir()
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "x"})
	callEnvelope(t, cs, "task_start", map[string]any{"task_id": 1, "repo_path": repo})

	list := callEnvelope(t, cs, "task_list", map[string]any{"lane": true})
	first := list["tasks"].([]any)[0].(map[string]any)
	if _, ok := first["watch_command"].(string); !ok {
		t.Errorf("started task in list missing watch_command: %v", first)
	}
	if _, ok := first["branch"].(string); !ok {
		t.Errorf("started task in list missing branch: %v", first)
	}
	if first["dashboard_url"] != testDashURL+"/#lane-1" {
		t.Errorf("started task in list dashboard_url = %v, want %s/#lane-1", first["dashboard_url"], testDashURL)
	}
}
