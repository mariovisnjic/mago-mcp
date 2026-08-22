package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Task 94's concurrency contract for the store's transaction mode. Written
// before the implementation, per the workflow.
//
// Why these tests did not exist before: the whole suite passes IDENTICALLY
// whether the defect is present or fixed, because `internal/store` had ZERO
// concurrency coverage — the only prior art in the repo was
// internal/dashboard/hardening_test.go. That absence is why 19 transaction
// sites shipped with a deferred read-then-write shape that loses 60 of 90
// barrier-synchronised writes. These tests close the gap.
//
// The defect: every writer opens a DEFERRED transaction (BeginTx with nil
// opts) and reads before it writes. Under WAL the first read pins a snapshot;
// when a second transaction then tries to upgrade to a write, its snapshot is
// stale and SQLite refuses the upgrade WITHOUT invoking the busy handler — so
// busy_timeout(5000) never applies and the call fails in tens of microseconds.

const (
	// contendedWriters/contendedTrials are acceptance criterion 1's harness
	// shape: n=3 handles from separate Open calls on one DB file, 30 trials,
	// 90 writes total, all of which must land.
	contendedWriters = 3
	contendedTrials  = 30
	contendedWrites  = contendedWriters * contendedTrials
)

// contendedResult is what one barrier-synchronised run observed.
type contendedResult struct {
	ok       int
	failed   int
	failLat  []time.Duration // how long each REFUSED write took to be refused
	firstErr error

	// store and taskIDs are kept so a caller can read the rows BACK. ok and
	// failed count RETURN VALUES, and a writer that reported success without
	// inserting — or without committing — satisfies an ok count of 90 while the
	// row it claimed to write is not there. Only a SELECT tells those apart.
	store   *Store
	taskIDs []int64
}

// countRows counts the rows one writer actually left behind, summed over every
// trial task id. Each trial task is created fresh by runContended and touched by
// nothing else, so the total is exactly what this run wrote.
//
// table comes from the case table below — a literal in this file, never caller
// input — which is why it can be interpolated: a table name cannot be a bound
// parameter in SQLite.
func countRows(t *testing.T, st *Store, table string, taskIDs []int64) int {
	t.Helper()
	total := 0
	for _, id := range taskIDs {
		var n int
		if err := st.db.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM `+table+` WHERE task_id = ?`, id).Scan(&n); err != nil {
			t.Fatalf("count %s rows for task %d: %v", table, id, err)
		}
		total += n
	}
	return total
}

// runContended opens `contendedWriters` independent store handles on one DB
// file and drives `contendedTrials` rounds of simultaneous writes. Each round
// releases every writer from a closed-channel barrier at once, which is the
// worst case the brief names — not an expected rate.
//
// Each trial gets its OWN task id. That is not incidental: OpenDispatch caps a
// task at maxOpenDispatches (64) open rows, so pointing all 90 writes at one
// task would start returning ErrTooManyDispatches at 64 and the harness would
// be measuring the ceiling instead of contention.
//
// write receives one handle and the trial's task id.
func runContended(t *testing.T, write func(*Store, int64) error) contendedResult {
	t.Helper()
	return runContendedAt(t, filepath.Join(t.TempDir(), "contended.db"), write)
}

// runContendedAt is runContended against a caller-chosen database path. Task 95
// needs it because the DSN the store composes depends on the PATH: a filename
// carrying '&', '=' or '%' is legal on disk but lands inside a URI, so
// criterion 1 has to be measured on those paths and not only on a clean one.
func runContendedAt(t *testing.T, path string, write func(*Store, int64) error) contendedResult {
	t.Helper()

	handles := make([]*Store, contendedWriters)
	for i := range handles {
		// Production Open, deliberately not OpenForTest (task 149): this file's
		// contract is write behaviour under contention at the configuration
		// production runs, synchronous=FULL included.
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open handle %d: %v", i, err)
		}
		t.Cleanup(func() { st.Close() })
		handles[i] = st
	}
	ctx := context.Background()

	// One task per trial, created up front on a single handle — uncontended
	// setup, so a failure here is a real bug and not the defect under test.
	taskIDs := make([]int64, contendedTrials)
	for i := range taskIDs {
		task, err := handles[0].CreateTask(ctx, fmt.Sprintf("contended trial %d", i), "", "", "", "")
		if err != nil {
			t.Fatalf("create task for trial %d: %v", i, err)
		}
		taskIDs[i] = task.ID
	}

	var mu sync.Mutex
	res := contendedResult{store: handles[0], taskIDs: taskIDs}
	for trial := 0; trial < contendedTrials; trial++ {
		start := make(chan struct{})
		var ready, done sync.WaitGroup
		ready.Add(contendedWriters)
		done.Add(contendedWriters)

		for w := 0; w < contendedWriters; w++ {
			go func(h *Store, taskID int64) {
				defer done.Done()
				ready.Done()
				<-start // every writer leaves the gate together

				began := time.Now()
				err := write(h, taskID)
				elapsed := time.Since(began)

				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					res.failed++
					res.failLat = append(res.failLat, elapsed)
					if res.firstErr == nil {
						res.firstErr = err
					}
					return
				}
				res.ok++
			}(handles[w], taskIDs[trial])
		}
		ready.Wait()
		close(start)
		done.Wait()
	}
	return res
}

// recordFindingWrite and openDispatchWrite are the two writers criterion 1
// names. RecordFinding is task 84's addition; OpenDispatch shipped rounds ago.
// Covering both is the point: the fix is only real if it fixes the CLASS, not
// the instance that exposed it.
func recordFindingWrite(h *Store, taskID int64) error {
	_, err := h.RecordFinding(context.Background(), NewFinding{
		TaskID:    taskID,
		Seat:      "security",
		Title:     "contended write",
		Narrative: "written by the concurrency harness",
		Citation:  "internal/store/concurrency_test.go",
		Class:     "latent-note",
	})
	return err
}

func openDispatchWrite(h *Store, taskID int64) error {
	_, err := h.OpenDispatch(context.Background(), taskID, "seat", "")
	return err
}

// TestConcurrentWritersLoseNoWrites is acceptance criterion 1: a synchronized
// n=3 x 30-trial harness must record 90 of 90 writes landing.
//
// It asserts the COUNT, not merely the absence of an error, because the defect
// is silent data loss: the caller is told "database is locked" and the row it
// meant to write simply is not there.
//
// Determinism: the barrier is a closed channel, so contention is created rather
// than raced for, and the assertion is an exact count over 90 attempts. On head
// 60 of the 90 are refused, so red does not depend on catching a narrow window
// — it needs only one loss out of 90 to trip, and it gets sixty. On a loaded
// machine the only way this test could fail spuriously AFTER the fix is a
// writer exceeding the full busy_timeout of 5000ms, which is ~1100x the
// slowest successful write measured under the fix (4.4ms p50, 11ms max).
func TestConcurrentWritersLoseNoWrites(t *testing.T) {
	for _, c := range []struct {
		name  string
		write func(*Store, int64) error
		table string // where write's row lands, so it can be counted back
	}{
		{"RecordFinding", recordFindingWrite, "findings"}, // task 84's writer
		{"OpenDispatch", openDispatchWrite, "dispatches"}, // a pre-existing writer
	} {
		t.Run(c.name, func(t *testing.T) {
			res := runContended(t, c.write)
			if res.ok != contendedWrites {
				t.Errorf("%d of %d concurrent %s writes landed (%d refused); "+
					"every write must land. First refusal: %v",
					res.ok, contendedWrites, c.name, res.failed, res.firstErr)
			}
			// The ROWS, not the return values — this is the half the comment
			// above promises ("the row it meant to write simply is not there")
			// and the half res.ok cannot deliver, since a writer that reports
			// success without inserting, or without committing, returns nil 90
			// times over an empty table.
			if rows := countRows(t, res.store, c.table, res.taskIDs); rows != contendedWrites {
				t.Errorf("%d of %d concurrent %s writes are actually IN the database, "+
					"though %d calls returned nil; a write that reports success "+
					"without leaving a row is exactly the silent loss this test exists "+
					"to catch",
					rows, contendedWrites, c.name, res.ok)
			}
		})
	}
}

// minRefusalWait is the floor this suite puts under a contention refusal.
//
// It is chosen from the gap between two measured regimes, not from taste:
//   - INSTANT refusal (the defect): the busy handler is never invoked, so the
//     refusal returns with no waiting at all — measured at n=3 on head, 60
//     refusals with min 72us, p50 104-136us, max 697us.
//   - REAL waiting (a busy handler that is actually consulted): a write that
//     contends and then succeeds takes 4.4ms p50 / 11ms max under the fix, and
//     a write that genuinely exhausts the budget takes the full 5000ms.
//
// 1ms sits between them: ~1.4x above the slowest instant refusal ever observed
// and ~4.4x below the fastest real wait. Red is robust because it trips if ANY
// of the ~60 refusals is fast, so masking it would require every one of the 60
// to slow down by 1.4x at once. Green is robust because under the fix there are
// no refusals at all, and any that did occur would have waited on the handler.
const minRefusalWait = time.Millisecond

// TestBusyTimeoutIsConsulted pins the MECHANISM rather than the symptom: a
// contended write must either succeed or fail SLOWLY.
//
// busy_timeout(5000) is on the DSN today (store.go:208) and does nothing,
// because the retry loop in the driver's transpiled SQLite
// (lib/sqlite_g_*.go, sqlite3BtreeBeginTrans) reaches the busy handler only as
// the THIRD conjunct of a short-circuiting condition whose second conjunct
// (inTransaction == TRANS_NONE) is already false once the deferred transaction
// has run its first SELECT. So the refusal arrives ~0.002% of the way into a
// 5000ms budget.
//
// Keeping this test alongside the count assertion matters: a future change that
// reintroduces deferred writes would fail HERE even if timing luck let all 90
// writes land in TestConcurrentWritersLoseNoWrites.
func TestBusyTimeoutIsConsulted(t *testing.T) {
	res := runContended(t, recordFindingWrite)

	var fast []time.Duration
	for _, d := range res.failLat {
		if d < minRefusalWait {
			fast = append(fast, d)
		}
	}
	if len(fast) > 0 {
		sort.Slice(fast, func(i, j int) bool { return fast[i] < fast[j] })
		t.Errorf("%d of %d refusals arrived in under %v (fastest %v, slowest fast %v) — "+
			"busy_timeout(5000) was never consulted, so the write was dropped instead of waiting. "+
			"A contended write must either succeed or wait for its budget. First refusal: %v",
			len(fast), len(res.failLat), minRefusalWait, fast[0], fast[len(fast)-1], res.firstErr)
	}
}

// TestConcurrentWritersLoseNoWritesOnNastyPaths is task 95's half of acceptance
// criterion 1 — "the concurrency harness must land 90 of 90 under a shadowing
// MAGO_DB exactly as it does under a clean one" — plus the addendum's WAIT
// requirement, run over the path space the store accepts.
//
// WHY THE ACCEPTED PATH SPACE. Criterion 1 is worded for a shadowing MAGO_DB,
// and for a '?'-bearing value the chosen design satisfies it BY REFUSAL: there
// is no store to write 90 rows into, because Open never returns one (see
// TestOpenRefusesDSNShapedPath). What remains reachable is every legal filename
// that is not refused — and those are exactly the paths a hand-rolled character
// blacklist would get wrong. `amp&_txlock=deferred&.db` is a real filename that
// LOOKS like an injection and must behave like a clean path; `pct%20.db` and
// `eq=1.db` are the same trap for SQLite's URI filename parser and for '='.
// So the 90-of-90 assertion necessarily runs here, not under the '?' cases.
//
// WHY BOTH ASSERTIONS, AND WHY NEITHER SUBSTITUTES FOR THE OTHER. Measured on
// head, at n=3 x 30 trials:
//
//	suffix                      landed  refused  under 1ms  fastest refusal
//	(clean)                      90/90        0          0  -
//	?_txlock=deferred&           31/90       59         59  88.9us
//	?_pragma=busy_timeout(1)&    30/90       60          0  1.040ms
//
// TestBusyTimeoutIsConsulted's wait clause catches the first and is BLIND to the
// second: shrinking busy_timeout to 1ms loses 60 of 90 writes while every
// refusal clears the 1ms floor — the fastest by 40us. The count clause catches
// the second and would let timing luck excuse the first. Both, therefore, on
// every path.
//
// The count is read back from the DATABASE, not from the return values: a
// writer that reports success without committing satisfies an ok count of 90
// over an empty table, which is the exact shape of the loss.
func TestConcurrentWritersLoseNoWritesOnNastyPaths(t *testing.T) {
	// One root for every case, with per-case directories named by index. Not
	// tidiness: t.TempDir() inside the subtest would bake the case name into the
	// directory, so `pct%20.db` would get a DIRECTORY carrying a percent-escape,
	// and SQLite decodes escapes anywhere in a URI filename — the case would then
	// fail on a missing parent directory rather than on the transaction mode. See
	// caseDir in dsn_test.go.
	root := t.TempDir()
	for i, base := range []string{
		"clean.db",                 // the control: identical to runContended's own path
		"amp&_txlock=deferred&.db", // '&' and '=' in a filename, not in a query
		"pct%20.db",                // SQLite decodes %20 in a URI filename
		"eq=1.db",                  // a bare '='
	} {
		t.Run(base, func(t *testing.T) {
			res := runContendedAt(t, filepath.Join(caseDir(t, root, i, ""), base), recordFindingWrite)

			if res.ok != contendedWrites {
				t.Errorf("%d of %d concurrent writes landed on %q (%d refused); a legal\n"+
					"filename must not change the store's transaction mode. First refusal: %v",
					res.ok, contendedWrites, base, res.failed, res.firstErr)
			}
			if rows := countRows(t, res.store, "findings", res.taskIDs); rows != contendedWrites {
				t.Errorf("%d of %d writes are actually IN the database at %q, though %d calls\n"+
					"returned nil", rows, contendedWrites, base, res.ok)
			}

			// The addendum's requirement: a contended write must either succeed
			// or consume a real fraction of busy_timeout. It is what keeps the
			// contention refusal at internal/tools/tools.go:110-112 honest —
			// "another session held the database's write lock for as long as this
			// call waited" is false when the busy handler was never invoked.
			var fast []time.Duration
			for _, d := range res.failLat {
				if d < minRefusalWait {
					fast = append(fast, d)
				}
			}
			if len(fast) > 0 {
				sort.Slice(fast, func(i, j int) bool { return fast[i] < fast[j] })
				t.Errorf("%d of %d refusals on %q arrived in under %v (fastest %v) — the busy\n"+
					"handler was never consulted, so _txlock=immediate is not in force on this\n"+
					"path and the refusal's timing claim is false. First refusal: %v",
					len(fast), len(res.failLat), base, minRefusalWait, fast[0], res.firstErr)
			}
		})
	}
}

// pollIterations is how many times TestReadPathDoesNotRegress runs the poll.
const pollIterations = 30

// maxPollLatency bounds a single poll of the dashboard's store half. The
// dashboard polls every 2s (internal/dashboard/dashboard.go:254), so a poll
// that takes longer than this has stopped being a poll. Measured: head 0.7-1.4ms
// max, the full fix 0.36-0.55ms max, and `_txlock=immediate` WITHOUT the
// ReadOnly half 5.004s (the full busy_timeout, then an error). 1s leaves ~700x
// headroom over the passing variants and still catches the failing one by 5x.
const maxPollLatency = time.Second

// TestReadPathDoesNotRegress is acceptance criterion 4's guard on the
// dashboard's 2s poll path, and it has a SPECIAL JOB that a future reader must
// not mistake.
//
// THIS IS NOT A PERFORMANCE TEST. It is a TWO-SIDED guard, and it is the only
// thing standing between this repo and a plausible future "tidy-up":
//
//	green on head            (deferred reads never take a write lock)
//	green after the full fix  (_txlock=immediate + ReadOnly at the 8 read sites)
//	RED under _txlock=immediate ALONE
//
// That middle state is the trap. `_txlock=immediate` on its own fixes every
// writer — TestConcurrentWritersLoseNoWrites and TestBusyTimeoutIsConsulted
// both pass with it — so the ReadOnly half looks like optional cosmetics and
// invites deletion. It is not optional: modernc.org/sqlite skips the IMMEDIATE
// keyword only for opts.ReadOnly (tx.go:23), so without that flag the eight
// READ-ONLY transactions take the write lock for their whole duration and lose
// the lock to a writer that re-acquires it every few milliseconds.
//
// Measured under `_txlock=immediate` alone: 7 of these 30 iterations FAIL
// outright with `database is locked (5)` after burning the entire 5000ms
// busy_timeout, against a 2s poll interval. Note that the MEDIAN stays healthy
// (222-280us) in that state — which is exactly why this test asserts zero
// errors and a tail bound rather than an average. An average-based assertion
// would pass in the broken state and guard nothing.
//
// Determinism: the primary assertion (zero read errors) is binary, not a
// timing threshold — head and the full fix produce 0 of 30 across every run
// measured, the broken middle state produces 7 of 30. The latency assertion is
// a deliberately loose backstop for a variant that blocks without erroring.
func TestReadPathDoesNotRegress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "poll.db")
	reader, err := Open(path)
	if err != nil {
		t.Fatalf("open reader handle: %v", err)
	}
	t.Cleanup(func() { reader.Close() })
	writer, err := Open(path)
	if err != nil {
		t.Fatalf("open writer handle: %v", err)
	}
	t.Cleanup(func() { writer.Close() })

	ctx := context.Background()
	task, err := reader.CreateTask(ctx, "poll me", "", "", "", "")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	// ListLanes returns only in_progress tasks that HAVE a lane, and the poll's
	// per-lane calls are what this test is about — so the lane is required
	// setup, not decoration.
	if _, err := reader.StartLane(ctx, task.ID, "mago/1-poll-me", "/tmp/wt/task-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}

	// One writer looping for the whole window: the poll path is only
	// interesting while something holds the write lock.
	stop := make(chan struct{})
	var writerDone sync.WaitGroup
	var writesOK, writesFailed int64
	writerDone.Add(1)
	go func() {
		defer writerDone.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := recordFindingWrite(writer, task.ID); err != nil {
				atomic.AddInt64(&writesFailed, 1)
				continue
			}
			atomic.AddInt64(&writesOK, 1)
		}
	}()

	latencies := make([]time.Duration, 0, pollIterations)
	var readErrs int
	var firstReadErr error
	for i := 0; i < pollIterations; i++ {
		began := time.Now()
		err := pollOnce(ctx, reader, task.ID)
		latencies = append(latencies, time.Since(began))
		if err != nil {
			readErrs++
			if firstReadErr == nil {
				firstReadErr = err
			}
		}
	}
	close(stop)
	writerDone.Wait()

	if readErrs > 0 {
		t.Errorf("%d of %d dashboard polls FAILED while one writer was running; "+
			"the poll path must never error. First: %v",
			readErrs, pollIterations, firstReadErr)
	}
	if slowest := percentile(latencies, 1); slowest > maxPollLatency {
		t.Errorf("slowest dashboard poll took %v (p50 %v), over the %v bound — "+
			"the dashboard polls every 2s, so it has stopped keeping up",
			slowest, percentile(latencies, 0.5), maxPollLatency)
	}
	t.Logf("polls=%d errors=%d p50=%v max=%v; writer landed %d, lost %d",
		pollIterations, readErrs, percentile(latencies, 0.5), percentile(latencies, 1),
		atomic.LoadInt64(&writesOK), atomic.LoadInt64(&writesFailed))
}

// pollOnce runs the seven store calls internal/dashboard/dashboard.go's
// snapshot() makes for one lane, in that file's own order (dashboard.go:58-96).
// s.diff() is deliberately excluded: it forks git, would dominate the timing,
// and is unaffected by the transaction mode.
func pollOnce(ctx context.Context, st *Store, taskID int64) error {
	if _, err := st.ListLanes(ctx); err != nil {
		return fmt.Errorf("ListLanes: %w", err)
	}
	if _, err := st.StageHead(ctx, taskID); err != nil {
		return fmt.Errorf("StageHead: %w", err)
	}
	if _, _, err := st.ReviewLog(ctx, taskID); err != nil {
		return fmt.Errorf("ReviewLog: %w", err)
	}
	if _, err := st.ConsolidationLogManifest(ctx, taskID); err != nil {
		return fmt.Errorf("ConsolidationLogManifest: %w", err)
	}
	if _, err := st.DriftPassCurrent(ctx, taskID); err != nil {
		return fmt.Errorf("DriftPassCurrent: %w", err)
	}
	if _, err := st.RequiredRosterCurrent(ctx, taskID); err != nil {
		return fmt.Errorf("RequiredRosterCurrent: %w", err)
	}
	if _, err := st.ActiveDispatches(ctx, taskID); err != nil {
		return fmt.Errorf("ActiveDispatches: %w", err)
	}
	return nil
}

// percentile returns the p-quantile of ds (p in [0,1]). It sorts a copy so the
// caller's slice order — and any later percentile call — is unaffected.
func percentile(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	sorted := make([]time.Duration, len(ds))
	copy(sorted, ds)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[int(float64(len(sorted)-1)*p)]
}
