package store

import (
	"context"
	"errors"
	"testing"
)

// This file is task 162's (store-authoring-collapse) safety net against its
// own "fat recordAtHead" alternative, rejected in the design evidence
// specifically because of RecordConsolidation's divergence: three extra gates
// (missingCheckers, driftPassAt, reportsHeadAt) and a wider return signature
// — (rc ReviewConsolidation, missing []string, err error) — that a uniform
// generic writer template cannot express without either widening recordAtHead
// past the point of being a simple helper, or moving `missing` into a typed
// error and changing RecordConsolidation's public error contract (which the
// tools layer destructures positionally today: internal/tools/review_*.go).
//
// It deliberately references NO new symbol (no queryAll, no recordAtHead) —
// it is written and verified to PASS against the CURRENT implementation, and
// must keep passing after the green stage refactors RecordConsolidation to
// call recordAtHead for just its INSERT+read-back tail (consolidation.go:88-
// 103). If a future edit collapses RecordConsolidation into the same shape as
// RecordDrift/RecordVerify/RecordPremortem — losing a gate, or losing the
// `missing` return — this file breaks, either at compile time (the 3-value
// call sites below stop compiling) or at the specific t.Run assertions.
func TestRecordConsolidationDivergenceFromRecordAtHead(t *testing.T) {
	t.Run("three-value return signature survives a refactor", func(t *testing.T) {
		st := scopedGreenTask(t) // green + passing drift check, task id 1
		ctx := context.Background()

		// If RecordConsolidation is ever folded into a uniform (T, error)
		// shape, this line stops compiling — the earliest, cheapest possible
		// failure signal.
		var rc ReviewConsolidation
		var missing []string
		var err error
		rc, missing, err = st.RecordConsolidation(ctx, 1, "revise", "not yet reviewed")
		if !errors.Is(err, ErrReviewIncomplete) {
			t.Fatalf("RecordConsolidation before any reports: err = %v, want ErrReviewIncomplete", err)
		}
		if rc != (ReviewConsolidation{}) {
			t.Errorf("RecordConsolidation on ErrReviewIncomplete: rc = %+v, want the zero value", rc)
		}
		if len(missing) == 0 {
			t.Fatal("RecordConsolidation on ErrReviewIncomplete: missing is empty, want the full required roster")
		}
		for _, c := range ValidCheckers {
			found := false
			for _, m := range missing {
				if m == c {
					found = true
				}
			}
			if !found {
				t.Errorf("missing = %v, want it to include %q (missingCheckers gate)", missing, c)
			}
		}
	})

	t.Run("driftPassAt gate refuses a consolidation once drift goes stale at the head", func(t *testing.T) {
		st := scopedGreenTask(t) // records ONE passing drift check at the current head
		ctx := context.Background()

		for _, c := range ValidCheckers {
			if _, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings"); err != nil {
				t.Fatalf("record %s: %v", c, err)
			}
		}
		// Re-fail drift AT THE SAME HEAD — RecordReview's own driftPassAt gate
		// already let the four reports above land (drift was still passing at
		// the time each was recorded); the newest verdict at the head is what
		// gates, so this failing re-run changes what RecordConsolidation sees
		// without touching the reports.
		if _, err := st.RecordDrift(ctx, 1, "fail", "stale scope"); err != nil {
			t.Fatalf("re-fail drift: %v", err)
		}

		rc, missing, err := st.RecordConsolidation(ctx, 1, "revise", "consolidating despite stale drift")
		if !errors.Is(err, ErrNoDriftPass) {
			t.Fatalf("RecordConsolidation with a stale (failing) drift check: err = %v, want ErrNoDriftPass", err)
		}
		if rc != (ReviewConsolidation{}) || missing != nil {
			t.Errorf("RecordConsolidation on ErrNoDriftPass: (rc, missing) = (%+v, %v), want both zero", rc, missing)
		}
	})

	t.Run("reportsHeadAt watermark is derived, not caller-supplied, and survives in the returned row", func(t *testing.T) {
		st := scopedGreenTask(t)
		ctx := context.Background()

		var lastReportID int64
		for _, c := range ValidCheckers {
			round, _, err := st.RecordReview(ctx, 1, c, "pass", "no findings")
			if err != nil {
				t.Fatalf("record %s: %v", c, err)
			}
			if round != 1 {
				t.Fatalf("round = %d, want 1", round)
			}
		}
		head, err := st.StageHead(ctx, 1)
		if err != nil {
			t.Fatalf("stage head: %v", err)
		}
		// reportsHeadAt is unexported (task 165 dropped the out-of-transaction
		// ReportsHeadAt wrapper, which had no caller left outside this test) —
		// open a scoped tx to call it directly, the queryAll[T]-via-Tx pattern
		// (queryall_test.go's TestQueryAllReturnsRowsInOrderViaTx). Rolled back
		// immediately: it's a pure read and st.db's _txlock=immediate would
		// otherwise hold the write lock across the RecordConsolidation call below.
		tx, err := st.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		wantHead, err := reportsHeadAt(ctx, tx, 1, 1, head)
		tx.Rollback()
		if err != nil {
			t.Fatalf("reports head: %v", err)
		}
		_ = lastReportID

		rc, missing, err := st.RecordConsolidation(ctx, 1, "ship", "all clear")
		if err != nil {
			t.Fatalf("RecordConsolidation: err = %v, missing = %v, want nil", err, missing)
		}
		if missing != nil {
			t.Errorf("missing = %v on a successful consolidation, want nil", missing)
		}
		if rc.ReportsHead != wantHead {
			t.Errorf("rc.ReportsHead = %d, want %d (derived via reportsHeadAt inside the same transaction, never trusted from the caller)", rc.ReportsHead, wantHead)
		}
		if rc.Round != 1 || rc.Proposal != "ship" || rc.Report != "all clear" || rc.StageLogID != head {
			t.Errorf("rc = %+v, want Round=1 Proposal=ship Report=%q StageLogID=%d", rc, "all clear", head)
		}
		if rc.CreatedAt == "" {
			t.Error("rc.CreatedAt is empty, want a real read-back timestamp")
		}
	})
}
