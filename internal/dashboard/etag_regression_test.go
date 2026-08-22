package dashboard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// These three tests are the RED evidence for task 160 (dashboard ETag
// fingerprint + poller hardening). They pin the three verified drift cases
// the hand-mirrored fingerprint in snapshot() (dashboard.go) misses because
// it hashes a hand-picked field list instead of the bytes the "lanes"
// template actually renders. All three are written to FAIL against today's
// code and to PASS once the fix hashes the rendered fragment bytes instead.

// TestFragmentETagChangesOnSubjectWhenGitErrors: on the git-error branch of
// snapshot() (dashboard.go:154), the L-line is `L%d|%s|%s|ERR:%q` — task ID,
// Status, Stage, and the git error text only. DisplayName and Subject are
// rendered unconditionally in the lane header (the {{if .Err}} guard wraps
// only the diff body, not the <h2>), but are hashed only on the NON-error
// branch (:163). So a subject change on a lane whose git is currently
// failing changes the visible page with no fingerprint movement.
func TestFragmentETagChangesOnSubjectWhenGitErrors(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	s := New(st)
	s.diff = func(string) ([]fileDiff, []fileErr, error) {
		return nil, nil, errors.New("not a git repository")
	}

	etag := getFragmentETag(t, s)

	newSubject := "renamed while git is failing"
	if _, err := st.UpdateTask(ctx, 1, &newSubject, nil, nil, nil); err != nil {
		t.Fatalf("update subject: %v", err)
	}

	body := getBody(t, s)
	if !strings.Contains(body, newSubject) {
		t.Fatalf("rendered body did not pick up the new subject; body=%s", body)
	}
	if getFragmentETag(t, s) == etag {
		t.Error("fingerprint unchanged after a subject update on a git-error lane — DisplayName/Subject are not hashed on the error branch (dashboard.go:154)")
	}
}

// TestFragmentETagChangesOnBranchWorktreeChange: Branch and WorktreePath are
// rendered in the lane header (dashboard.go:318, `{{.Task.Branch}}` /
// `{{.Task.WorktreePath}}`) but neither the success L-line (:163) nor the
// error L-line (:154) ever hashes them. StartLane is a plain idempotent
// UPDATE (store.go:1000-1040, no "already started" guard), so calling it a
// second time with a different branch/worktree is a legitimate, public-API
// way to change these fields on an already-open lane.
func TestFragmentETagChangesOnBranchWorktreeChange(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	s := New(st)
	noDiff(s)

	etag := getFragmentETag(t, s)

	if _, err := st.StartLane(ctx, 1, "mago/1-renamed-branch", "/tmp/wt/task-1-moved", ""); err != nil {
		t.Fatalf("restart lane with a new branch/worktree: %v", err)
	}

	body := getBody(t, s)
	if !strings.Contains(body, "mago/1-renamed-branch") || !strings.Contains(body, "/tmp/wt/task-1-moved") {
		t.Fatalf("rendered body did not pick up the new branch/worktree; body=%s", body)
	}
	if getFragmentETag(t, s) == etag {
		t.Error("fingerprint unchanged after Branch/WorktreePath changed — they are rendered (dashboard.go:318) but never hashed (neither :163 nor :154)")
	}
}

// TestFragmentETagUnchangedBySameTupleReportIdentitySwap: the R-line hash
// input is `R%d|%s|%s|%d` = Round|Checker|Verdict|StageLogID (dashboard.go:139)
// — it never includes the report row's own id. The consolidator chip's
// staleness (progress.go:163) compares the CURRENT MAX(id) among a round's
// reports ("reportsHead") against the value the consolidation recorded at
// ship time. Bumping a report's raw id while holding round/checker/verdict/
// stage_log_id fixed leaves the R-line (and the stored C-line, which echoes
// the consolidation's OWN recorded ReportsHead) byte-for-byte identical,
// while the freshly recomputed reportsHead no longer matches — flipping the
// rendered chip from "ship" to "stale" under an unchanged fingerprint.
//
// A literal duplicate (round, checker, stage_log_id) row cannot be produced
// through the public store API: RecordReview refuses it at the application
// layer (ErrAlreadyReported, review.go:264-266) and review_reports itself
// carries UNIQUE(task_id, round, checker, stage_log_id) at the schema layer
// (migrations/0004_review.sql:25, preserved by 0024's rebuild). So this test
// deliberately bypasses the store package via a second raw connection to the
// SAME database file to reassign a report's id directly — standing in for
// the identity-not-hashed blind spot the field-list hash can never see,
// which the rendered-bytes fix closes regardless of whether this exact path
// is reachable in production today.
func TestFragmentETagUnchangedBySameTupleReportIdentitySwap(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.OpenForTest(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.CreateTask(ctx, "same-tuple", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-same-tuple", "/tmp/wt/1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	advance(t, st, "design", "red", "green")
	driftPass(t, st)
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "no findings")
	}
	consolidateStore(t, st, "ship")

	s := New(st)
	noDiff(s)
	etag := getFragmentETag(t, s)

	// Sanity: the consolidator chip is "ship" before the swap.
	if body := getBody(t, s); !strings.Contains(body, `<span class="checker ship">consolidator</span>`) {
		t.Fatalf("expected consolidator chip to render ship before the swap; body=%s", body)
	}

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer raw.Close()
	var maxID int64
	if err := raw.QueryRow(`SELECT MAX(id) FROM review_reports`).Scan(&maxID); err != nil {
		t.Fatalf("select max report id: %v", err)
	}
	if _, err := raw.Exec(`UPDATE review_reports SET id = ? WHERE id = ?`, maxID+1000, maxID); err != nil {
		t.Fatalf("bump report id: %v", err)
	}

	// The rendered chip DID change: reportsHead no longer matches the
	// consolidation's stored watermark, so the chip flips to stale.
	body := getBody(t, s)
	if !strings.Contains(body, `<span class="checker stale">consolidator</span>`) {
		t.Fatalf("expected consolidator chip to render stale after the id swap; body=%s", body)
	}

	if getFragmentETag(t, s) == etag {
		t.Error("fingerprint unchanged after a report's identity (id) changed under a fixed (round,checker,verdict,head) tuple — the consolidator chip flips ship->stale but the R-line hash (dashboard.go:139) can't see it")
	}
}
