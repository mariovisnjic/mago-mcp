package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestAmendBriefStore drives the store layer directly: AmendBrief appends
// timestamped addenda (seq 1, 2, ...), ComposedBrief stitches the original
// and every addendum in order, BriefAddenda lists them, and a closed task
// refuses the append. Written before the implementation, per the workflow.
func TestAmendBriefStore(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "x", "seed brief", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}

	seq, _, err := st.AmendBrief(ctx, 1, "add one")
	if err != nil {
		t.Fatalf("amend one: %v", err)
	}
	if seq != 1 {
		t.Errorf("first amend seq = %d, want 1", seq)
	}
	seq, _, err = st.AmendBrief(ctx, 1, "add two")
	if err != nil {
		t.Fatalf("amend two: %v", err)
	}
	if seq != 2 {
		t.Errorf("second amend seq = %d, want 2", seq)
	}

	composed, err := st.ComposedBrief(ctx, 1)
	if err != nil {
		t.Fatalf("composed brief: %v", err)
	}
	one := strings.Index(composed, "seed brief")
	two := strings.Index(composed, "add one")
	three := strings.Index(composed, "add two")
	if one < 0 || two < 0 || three < 0 || !(one < two && two < three) {
		t.Errorf("composed brief = %q, want 'seed brief' then 'add one' then 'add two'", composed)
	}

	addenda, err := st.BriefAddenda(ctx, 1)
	if err != nil {
		t.Fatalf("brief addenda: %v", err)
	}
	if len(addenda) != 2 {
		t.Fatalf("brief addenda = %v, want 2 entries", addenda)
	}

	// A closed task refuses the append.
	closed := "abandoned"
	if _, err := st.UpdateTask(ctx, 1, nil, &closed, nil, nil); err != nil {
		t.Fatalf("close task: %v", err)
	}
	if _, _, err := st.AmendBrief(ctx, 1, "too late"); !errors.Is(err, ErrTaskClosed) {
		t.Errorf("amend closed task: err = %v, want ErrTaskClosed", err)
	}

	// A missing task is not-found.
	if _, _, err := st.AmendBrief(ctx, 999, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("amend missing task: err = %v, want ErrNotFound", err)
	}
}

// TestBriefAddendaUniqueSeq proves the (task_id, seq) invariant AmendBrief
// assumes is enforced by the SCHEMA, not just by the single-writer topology:
// a duplicate (task_id, seq) row is refused at the DB level even on a
// straight-SQL insert that bypasses AmendBrief's MAX(seq)+1 computation.
func TestBriefAddendaUniqueSeq(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "x", "seed", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	// AmendBrief's normal path still works: seq 1 then 2, no regression.
	if seq, _, err := st.AmendBrief(ctx, 1, "add one"); err != nil || seq != 1 {
		t.Fatalf("amend one: seq=%d err=%v, want 1/nil", seq, err)
	}
	if seq, _, err := st.AmendBrief(ctx, 1, "add two"); err != nil || seq != 2 {
		t.Fatalf("amend two: seq=%d err=%v, want 2/nil", seq, err)
	}

	// A straight-SQL duplicate (task_id, seq) — the collision a second writer
	// could produce in the narrow window AmendBrief's tx does not serialize —
	// must be refused by the schema, not silently stored.
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO brief_addenda (task_id, seq, text) VALUES (1, 1, 'dup')`)
	if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed") {
		t.Fatalf("duplicate (task_id, seq) insert: err = %v, want a UNIQUE constraint failure", err)
	}
}
