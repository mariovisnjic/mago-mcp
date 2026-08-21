package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsValidTier(t *testing.T) {
	for _, tier := range []string{"delivery", "slice", "static", "na"} {
		if !IsValidTier(tier) {
			t.Errorf("IsValidTier(%q) = false, want true", tier)
		}
	}
	// 'inspection' is deliberately NOT a tier — the gate exists to require an
	// observation OVER inspection, so a passing "inspection" verify would be a
	// no-op. And a verdict value is not a tier.
	for _, tier := range []string{"", "inspection", "run", "DELIVERY", "pass"} {
		if IsValidTier(tier) {
			t.Errorf("IsValidTier(%q) = true, want false", tier)
		}
	}
}

func TestRecordVerifyRequiresOpenGreen(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.RecordVerify(ctx, 999, "static", "go test ./... ok", "none", "pass"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("verify on a missing task: err = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateTask(ctx, "not green yet", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "go test ./... ok", "none", "pass"); !errors.Is(err, ErrNotGreen) {
		t.Fatalf("verify on a non-green task: err = %v, want ErrNotGreen", err)
	}
}

func TestRecordVerifySupersedes(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()

	if _, err := st.RecordVerify(ctx, 1, "delivery", "opened index.html via file://; blank page", "none", "fail"); err != nil {
		t.Fatalf("record verify fail: %v", err)
	}
	if ok, err := st.VerifyPassCurrent(ctx, 1); err != nil || ok {
		t.Fatalf("VerifyPassCurrent after a fail = %v (err %v), want false", ok, err)
	}
	if _, err := st.RecordVerify(ctx, 1, "delivery", "reopened; plays", "none", "pass"); err != nil {
		t.Fatalf("record superseding verify pass: %v", err)
	}
	if ok, err := st.VerifyPassCurrent(ctx, 1); err != nil || !ok {
		t.Fatalf("VerifyPassCurrent after a superseding pass = %v (err %v), want true", ok, err)
	}
}

// fullPassingRound records a passing report from every checker in ValidCheckers
// + a ship consolidation on task 1 at its current head (scopedGreenTask already
// recorded a passing drift), leaving verify as the only remaining
// ship/completion gate.
func fullPassingRound(t *testing.T, st *Store, ctx context.Context) {
	t.Helper()
	for _, c := range ValidCheckers {
		if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
			t.Fatalf("record %s: %v", c, err)
		}
	}
	if _, _, err := st.RecordConsolidation(ctx, 1, "ship", "clean"); err != nil {
		t.Fatalf("record consolidation: %v", err)
	}
}

func TestCloseReviewNeedsVerifyPass(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()
	fullPassingRound(t, st, ctx)

	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); !errors.Is(err, ErrNoVerifyPass) {
		t.Fatalf("ship without a verify: err = %v, want ErrNoVerifyPass", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "slice", "rendered the component in jsdom with mock data", "prod feed flow: staging QA", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); err != nil {
		t.Fatalf("ship after a passing verify: %v", err)
	}
}

// White-box backstop (the pattern of the other gate tests): with a full round
// satisfied at the head, the review_decisions_need_verify trigger must refuse a
// ship from straight SQL past the app layer until a passing verify exists.
func TestShipDecisionTriggerNeedsVerify(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()
	fullPassingRound(t, st, ctx)
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}

	_, err = st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id) VALUES (1, 1, 'ship', '', ?)`, head)
	if err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("raw ship without a verify: err = %v, want the verify-gate refusal", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "static", "go test ./... green", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id) VALUES (1, 1, 'ship', '', ?)`, head); err != nil {
		t.Fatalf("raw ship after a passing verify should succeed: %v", err)
	}
}

// White-box backstop mirroring TestCompletionTriggerNeedsDriftPass: the
// tasks_completion_verify_gate trigger must refuse completion of a shipped task
// whose newest verify at the current head is a fail, and a superseding pass
// unblocks it.
func TestCompletionTriggerNeedsVerify(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()
	fullPassingRound(t, st, ctx)

	if _, err := st.RecordVerify(ctx, 1, "delivery", "ran it end to end", "none", "pass"); err != nil {
		t.Fatalf("record verify pass: %v", err)
	}
	if _, _, _, _, err := st.CloseReview(ctx, 1, "ship", "", RoundMeta{}); err != nil {
		t.Fatalf("close ship: %v", err)
	}

	if _, err := st.RecordVerify(ctx, 1, "delivery", "re-ran; regressed", "none", "fail"); err != nil {
		t.Fatalf("record post-ship verify fail: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET status = 'completed' WHERE id = 1`); err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("completion over a post-ship verify fail: err = %v, want the verify-gate refusal", err)
	}
	if _, err := st.RecordVerify(ctx, 1, "delivery", "fixed; re-ran clean", "none", "pass"); err != nil {
		t.Fatalf("record superseding verify pass: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET status = 'completed' WHERE id = 1`); err != nil {
		t.Fatalf("completion after a superseding verify pass should pass the trigger: %v", err)
	}
}

func TestVerifyTierCheckConstraint(t *testing.T) {
	st := scopedGreenTask(t)
	ctx := context.Background()
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO verify_runs (task_id, stage_log_id, tier, evidence, residual, verdict) VALUES (1, ?, 'bogus', 'e', 'none', 'pass')`, head); err == nil {
		t.Fatalf("insert with an unknown tier should be refused by the CHECK constraint")
	}
}
