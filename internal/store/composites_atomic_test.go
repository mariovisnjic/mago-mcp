package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// These are task 96's permanent guards on the one property the fix exists to
// establish: a failure in a composite's read-back must NOT leave a durable
// write the caller is told did not land.
//
// The window they exercise — write committed, read-back failed — is not
// reachable from a hermetic `go test` by ordinary contention, because WAL
// readers do not block on writers (task 94 measured a read under a held write
// lock at ~42µs, and zero read failures over 2400 writes). So the tests reach
// it through the package's fault seam, failNextReadBack: nil in production, set
// here to force the NEXT in-transaction read-back to fail exactly once
// (fail-once — readBackFault clears it), inside the writer's transaction so the
// deferred Rollback undoes the write. Same precedent as chmodFile's seam in
// store.go: an indirection tests can stub instead of invoking the real thing.

// TestCreateTaskReadBackFailureMakesNoDurableWrite pins criterion 3 for
// CreateTask: force its in-transaction read-back to fail and the whole INSERT
// must roll back, so the caller gets an error AND no task row survives — the
// alternative (durable row, error returned) is exactly what lets a retry insert
// a SECOND task (tasks has no uniqueness on subject).
func TestCreateTaskReadBackFailureMakesNoDurableWrite(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	t.Cleanup(func() { failNextReadBack = nil })
	ctx := context.Background()

	sentinel := errors.New("injected read-back failure")
	failNextReadBack = sentinel
	if _, err := st.CreateTask(ctx, "subj", "brief", "", "", ""); !errors.Is(err, sentinel) {
		t.Fatalf("CreateTask with a failing read-back: err = %v, want the injected sentinel", err)
	}
	// The seam is fail-once: readBackFault cleared it.
	if failNextReadBack != nil {
		t.Fatalf("failNextReadBack not cleared after use — the seam must fail exactly once")
	}
	// The INSERT rolled back with the transaction: no task persisted.
	tasks, err := st.ListTasks(ctx, "")
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("after a failed read-back, %d tasks persist, want 0 — the write was durable-but-unreported", len(tasks))
	}

	// The retry (seam now clear) lands exactly one task — not a second row on
	// top of a durable first.
	got, err := st.CreateTask(ctx, "subj", "brief", "", "", "")
	if err != nil {
		t.Fatalf("retry CreateTask: %v", err)
	}
	if got.Subject != "subj" {
		t.Fatalf("retry CreateTask subject = %q, want %q", got.Subject, "subj")
	}
	tasks, err = st.ListTasks(ctx, "")
	if err != nil {
		t.Fatalf("list tasks after retry: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("after the retry, %d tasks persist, want 1", len(tasks))
	}
}

// TestAmendBriefReadBackFailureMakesNoDurableWriteAndNoDouble pins criteria 3
// and 6 for the headline case: task_amend_brief's write-then-read pair, folded
// into AmendBrief's own transaction. Force the in-tx compose to fail and the
// addendum INSERT must roll back — so a retry (the caller's response to a
// db-fail it cannot tell apart from a failed append) re-appends cleanly and the
// composed brief carries the text ONCE, at seq 1, rather than twice at seq 1
// and 2.
func TestAmendBriefReadBackFailureMakesNoDurableWriteAndNoDouble(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	t.Cleanup(func() { failNextReadBack = nil })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "subj", "original brief", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}

	const addendum = "ADDED-CLAUSE"

	// The first append's read-back fails: the tool would return a db-fail here,
	// indistinguishable from "the append did not land".
	sentinel := errors.New("injected read-back failure")
	failNextReadBack = sentinel
	if _, _, err := st.AmendBrief(ctx, 1, addendum); !errors.Is(err, sentinel) {
		t.Fatalf("AmendBrief with a failing read-back: err = %v, want the injected sentinel", err)
	}
	if failNextReadBack != nil {
		t.Fatalf("failNextReadBack not cleared after use — the seam must fail exactly once")
	}
	// The INSERT rolled back: zero addenda.
	if addenda, err := st.BriefAddenda(ctx, 1); err != nil {
		t.Fatalf("brief addenda after failed amend: %v", err)
	} else if len(addenda) != 0 {
		t.Fatalf("after a failed read-back, %d addenda persist, want 0 — the append was durable-but-unreported", len(addenda))
	}

	// The retry (seam now clear) re-appends the same text. It must land at seq 1
	// on a clean slate, not seq 2 on top of a durable first.
	seq, composed, err := st.AmendBrief(ctx, 1, addendum)
	if err != nil {
		t.Fatalf("retry amend: %v", err)
	}
	if seq != 1 {
		t.Fatalf("retry amend landed at seq %d, want 1 — the first append should have rolled back", seq)
	}
	if got := strings.Count(composed, addendum); got != 1 {
		t.Fatalf("AmendBrief's composed brief carries %q %d times, want 1:\n%s", addendum, got, composed)
	}

	// And the persisted state agrees: exactly one addendum, and ComposedBrief
	// (the task's contract for drift_check and the coverage checker) shows it
	// once.
	if addenda, err := st.BriefAddenda(ctx, 1); err != nil {
		t.Fatalf("brief addenda after retry: %v", err)
	} else if len(addenda) != 1 {
		t.Fatalf("after the retry, %d addenda persist, want 1", len(addenda))
	}
	stored, err := st.ComposedBrief(ctx, 1)
	if err != nil {
		t.Fatalf("composed brief: %v", err)
	}
	if got := strings.Count(stored, addendum); got != 1 {
		t.Fatalf("composed brief carries %q %d times, want 1:\n%s", addendum, got, stored)
	}
}
