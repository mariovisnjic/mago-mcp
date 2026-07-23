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
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "x", "seed brief", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}

	seq, err := st.AmendBrief(ctx, 1, "add one")
	if err != nil {
		t.Fatalf("amend one: %v", err)
	}
	if seq != 1 {
		t.Errorf("first amend seq = %d, want 1", seq)
	}
	seq, err = st.AmendBrief(ctx, 1, "add two")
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
	if _, err := st.UpdateTask(ctx, 1, nil, &closed); err != nil {
		t.Fatalf("close task: %v", err)
	}
	if _, err := st.AmendBrief(ctx, 1, "too late"); !errors.Is(err, ErrTaskClosed) {
		t.Errorf("amend closed task: err = %v, want ErrTaskClosed", err)
	}

	// A missing task is not-found.
	if _, err := st.AmendBrief(ctx, 999, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("amend missing task: err = %v, want ErrNotFound", err)
	}
}
