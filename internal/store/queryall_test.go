package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// This file exercises queryAll[T] and rowScanner, task 162's proposed
// generic replacement for the Query → defer Close → for Next → Scan →
// append → rows.Err() skeleton confirmed at 30+ sites in this package. It
// deliberately targets mutation_runs / MutationRun / scanMutationRun — an
// existing table, struct and scan function (mutation.go) — rather than
// standing up a throwaway table, so the test proves queryAll against a real
// scan function with the EXACT signature (`func(rowScanner) (T, error)`)
// scanTask, scanMutationRun and scanFinding already share independently
// (store.go:251, mutation.go:63, findings.go:321).
//
// Neither queryAll nor rowScanner exist yet — this file does not compile
// until the green stage adds them.
func TestQueryAllReturnsRowsInOrderViaDB(t *testing.T) {
	st := mutationHostStore(t) // existing fixture: opens a store, creates task 1
	ctx := context.Background()

	want := make([]MutationRun, 0, 3)
	for i, mutant := range []string{"M1", "M2", "M3"} {
		m, err := st.RecordMutationRun(ctx, 1, i+1, mutant, "foo.go:10", "swap +/-", "caught", "test X failed")
		if err != nil {
			t.Fatalf("seed run %s: %v", mutant, err)
		}
		want = append(want, m)
	}

	got, err := queryAll(ctx, st.db,
		`SELECT `+mutationRunColumns+` FROM mutation_runs WHERE task_id = ?`+mutationRunsOrder,
		[]any{int64(1)}, scanMutationRun)
	if err != nil {
		t.Fatalf("queryAll: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("queryAll returned %d rows, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestQueryAllReturnsRowsInOrderViaTx proves the executor parameter accepts
// a *sql.Tx as well as a *sql.DB — the reason the design chose the
// txQueryer-shaped signature over a *sql.DB-only one: several existing
// readers (reviewLog/reviewLogManifest inside ReadAnchors' snapshot,
// composeBrief's addenda loop inside AmendBrief's write transaction) run
// inside a caller-owned transaction and queryAll has to replace them too.
func TestQueryAllReturnsRowsInOrderViaTx(t *testing.T) {
	st := mutationHostStore(t)
	ctx := context.Background()

	want, err := st.RecordMutationRun(ctx, 1, 1, "M5", "bar.go:22", "flip bool", "survived", "no test caught it")
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}

	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback()

	got, err := queryAll(ctx, tx,
		`SELECT `+mutationRunColumns+` FROM mutation_runs WHERE task_id = ?`+mutationRunsOrder,
		[]any{int64(1)}, scanMutationRun)
	if err != nil {
		t.Fatalf("queryAll via tx: %v", err)
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("queryAll via tx = %+v, want [%+v]", got, want)
	}
}

func TestQueryAllPropagatesQueryError(t *testing.T) {
	st := mutationHostStore(t)
	ctx := context.Background()

	_, err := queryAll(ctx, st.db, `SELECT * FROM not_a_real_table`, nil, scanMutationRun)
	if err == nil {
		t.Fatal("queryAll against a nonexistent table returned nil error, want the driver's error")
	}
}

func TestQueryAllPropagatesScanError(t *testing.T) {
	st := mutationHostStore(t)
	ctx := context.Background()

	if _, err := st.RecordMutationRun(ctx, 1, 1, "M9", "baz.go:1", "delete stmt", "caught", "ev"); err != nil {
		t.Fatalf("seed run: %v", err)
	}

	boom := errors.New("boom: deliberate scan failure")
	got, err := queryAll(ctx, st.db,
		`SELECT `+mutationRunColumns+` FROM mutation_runs WHERE task_id = ?`+mutationRunsOrder,
		[]any{int64(1)},
		func(row rowScanner) (MutationRun, error) { return MutationRun{}, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("queryAll with a failing scan func: err = %v, want errors.Is(err, boom)", err)
	}
	if got != nil {
		t.Errorf("queryAll with a failing scan func: got = %v, want nil", got)
	}
}

// TestQueryAllPropagatesRowsErr provokes a genuine rows.Err() — as opposed
// to a per-row Scan error — by racing a short context deadline against a
// deliberately slow query (a recursive CTE generating far more rows than the
// deadline allows it to finish stepping through). Verified empirically
// (outside this lane, against the same driver/pragmas) to deterministically
// surface as rows.Err() = context.DeadlineExceeded well before the CTE's own
// cap is reached, so this is not a timing-flaky sleep/cancel race — the
// deadline elapses mid-iteration by construction, every run.
func TestQueryAllPropagatesRowsErr(t *testing.T) {
	st := mutationHostStore(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	got, err := queryAll[int64](ctx, st.db, `
		WITH RECURSIVE cnt(x) AS (
			SELECT 1
			UNION ALL
			SELECT x+1 FROM cnt WHERE x < 50000000
		)
		SELECT x FROM cnt`, nil,
		func(row rowScanner) (int64, error) {
			var x int64
			err := row.Scan(&x)
			return x, err
		})
	if err == nil {
		t.Fatal("queryAll over a query that outlives its context deadline returned nil error, want rows.Err() to surface it")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
	if got != nil {
		t.Errorf("got = %v, want nil once rows.Err() is non-nil", got)
	}
}
