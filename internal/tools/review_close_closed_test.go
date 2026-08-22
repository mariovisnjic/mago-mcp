package tools

import (
	"strings"
	"testing"
)

// Task 163: review_close.go:122's ErrTaskClosed mapping is the one accidental
// divergence in the store-sentinel refusal inventory — "the task is already
// closed", dropping the reopen instruction every sibling in the review-round
// family (review_report.go:48, review_scope.go:77, review_consolidate.go:44,
// all "closed tasks aren't reviewed — reopen with task_update
// status=in_progress if this is deliberate") gives. No comment justifies the
// difference and no existing test pins the old text — confirmed by grepping
// the whole repo for `"the task is already closed"` and for
// `"task-closed"` before writing this, per task 163's design evidence.
//
// This pins the FIX: review_close's task-closed reply must name the reopen
// route, like every other sentinel-error site in the family. RED against the
// current code, which still returns the bare "the task is already closed"
// sentence with neither substring.
func TestReviewCloseErrTaskClosedNamesReopenRoute(t *testing.T) {
	h, ctx := newRepoHandlers(t)
	if _, err := h.store.CreateTask(ctx, "abandon me", "", "", "", ""); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	abandoned := "abandoned"
	if _, err := h.store.UpdateTask(ctx, 1, nil, &abandoned, nil, nil); err != nil {
		t.Fatalf("abandon task: %v", err)
	}

	res, _, err := h.reviewClose(ctx, nil, reviewCloseInput{TaskID: 1, Decision: "ship"})
	env := decodeEnv(t, res, err)
	if ok, _ := env["ok"].(bool); ok {
		t.Fatalf("review_close on an abandoned task was NOT refused: %v", env)
	}
	if reason, _ := env["reason"].(string); reason != "task-closed" {
		t.Errorf("reason = %q, want task-closed", reason)
	}
	next, _ := env["next"].(string)
	if !strings.Contains(next, "reopen") || !strings.Contains(next, "in_progress") {
		t.Errorf("next = %q, want it to name the reopen route (task_update status=in_progress), "+
			"the way review_report/review_scope/review_consolidate's identical \"aren't reviewed\" text does — "+
			"review_close.go:122 currently says just \"the task is already closed\", the accidental divergence "+
			"task 163's design evidence flagged", next)
	}
}
