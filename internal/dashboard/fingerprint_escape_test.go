package dashboard

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// stubDiffServer builds a one-lane dashboard whose diff is stubbed to return the
// given files and per-file errors verbatim — so a test can compose two states
// whose fingerprint inputs collide under an unescaped delimiter. The lane's name
// and subject are identical across calls, so the only thing that can move the
// fingerprint is the stubbed diff/fileErr fields under test.
func stubDiffServer(t *testing.T, files []fileDiff, ferrs []fileErr) *Server {
	t.Helper()
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "same-subject", "", "same-name", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-same", "/tmp/wt/1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	s := New(st)
	s.diff = func(string) ([]fileDiff, []fileErr, error) { return files, ferrs, nil }
	return s
}

func fpOf(t *testing.T, s *Server) string {
	t.Helper()
	d, err := s.snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return d.FP
}

// TestFingerprintEscapesNewFreeTextFields is a CHARACTERIZATION guard (it PASSES
// today) for the %q escaping on the free-text fields introduced by task 106's
// canonical-invocation work: the per-file-error line `FE|%q|%q` (Path, Msg) and
// the diff-row line `r|…|%q|%q|%q` (OldText, NewText, HunkTxt). It exists because
// TestFingerprintNoDelimiterAliasing no longer exercises that escaping (finding
// 48): once the fingerprint stopped hashing the raw diff, its two crafted states
// differ only in the terminal Subject field, which distinguishes even without
// escaping — so a %q→%s regression on the new fields would pass unnoticed.
//
// Each subtest composes two lane states whose serialized fingerprint inputs are
// BYTE-IDENTICAL if the %q were dropped to %s (the `|` in one field slides across
// the boundary into the adjacent field), yet distinct with %q present. So the
// assertion fpA != fpB holds today and would FAIL the instant a field lost its
// %q — which is the regression this guard is here to catch.
func TestFingerprintEscapesNewFreeTextFields(t *testing.T) {
	// FE|%q|%q — Path vs Msg. Under %s both serialize to "FE|a|b|c".
	t.Run("fileErr Path/Msg", func(t *testing.T) {
		a := stubDiffServer(t, nil, []fileErr{{Path: "a|b", Msg: "c"}})
		b := stubDiffServer(t, nil, []fileErr{{Path: "a", Msg: "b|c"}})
		if fpOf(t, a) == fpOf(t, b) {
			t.Error("distinct fileErr states aliased to one fingerprint — FE| Path/Msg is no longer quote-escaped in the hash input")
		}
	})

	// r|…|%q|%q|%q — OldText vs NewText. Under %s both serialize the row text as
	// "…|a|b|c|" regardless of where the "b" sits.
	t.Run("diff row OldText/NewText", func(t *testing.T) {
		rowsA := []diffRow{{Kind: rowChange, OldText: "a|b", NewText: "c"}}
		rowsB := []diffRow{{Kind: rowChange, OldText: "a", NewText: "b|c"}}
		a := stubDiffServer(t, []fileDiff{{Path: "f", Rows: rowsA}}, nil)
		b := stubDiffServer(t, []fileDiff{{Path: "f", Rows: rowsB}}, nil)
		if fpOf(t, a) == fpOf(t, b) {
			t.Error("distinct diff-row states aliased to one fingerprint — r| OldText/NewText is no longer quote-escaped in the hash input")
		}
	})
}
