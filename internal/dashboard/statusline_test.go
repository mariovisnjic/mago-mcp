package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// These tests define the /statusline surface: one plain-text line a Claude
// Code statusLine command can curl — the active lane's deep link plus task
// id, stage, and a capped subject; an empty body when no lane is open (the
// status line stays clean between lanes). Written before the implementation,
// per the workflow.

// getStatusline fetches /statusline and returns the recorder for header
// assertions alongside the body.
func getStatusline(t *testing.T, s *Server) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/statusline", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/statusline = %d, want 200", rec.Code)
	}
	return rec
}

func TestStatuslineEmptyWithoutLanes(t *testing.T) {
	st, err := store.OpenForTest(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	s := New(st)
	noDiff(s)

	// No open lane → nothing at all: the status line stays clean (user
	// decision 2026-07-21, amending the brief's base-URL fallback).
	rec := getStatusline(t, s)
	if body := strings.TrimSpace(rec.Body.String()); body != "" {
		t.Errorf("no open lane should render nothing, got %q", body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
}

func TestStatuslineSingleLane(t *testing.T) {
	st := newStoreWithLane(t) // task 1 "Dashboard me", lane open, stage plan
	s := New(st)
	noDiff(s)

	body := strings.TrimSpace(getStatusline(t, s).Body.String())
	// The deep link's base must derive from the request's Host — a hardcoded
	// base would keep the /#lane-1 suffix but break this pin.
	for _, want := range []string{"#1", "[plan]", "Dashboard me", "http://example.com/#lane-1"} {
		if !strings.Contains(body, want) {
			t.Errorf("statusline missing %q, got %q", want, body)
		}
	}
	if strings.Contains(body, "\n") {
		t.Errorf("statusline must be a single line, got %q", body)
	}
	if strings.Contains(body, "+") {
		t.Errorf("single lane should not advertise more lanes, got %q", body)
	}
}

func TestStatuslinePicksMostRecentLaneAndCountsRest(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "Newer work", "", "", "", ""); err != nil {
		t.Fatalf("create task 2: %v", err)
	}
	if _, err := st.StartLane(ctx, 2, "mago/2-newer-work", "/tmp/wt/task-2", ""); err != nil {
		t.Fatalf("start lane 2: %v", err)
	}
	s := New(st)
	noDiff(s)

	// Same-second timestamps: the higher id is the deterministic tie-break
	// for "most recently updated".
	body := strings.TrimSpace(getStatusline(t, s).Body.String())
	for _, want := range []string{"#2", "Newer work", "/#lane-2", "+1"} {
		if !strings.Contains(body, want) {
			t.Errorf("statusline missing %q, got %q", want, body)
		}
	}
	if strings.Contains(body, "/#lane-1") {
		t.Errorf("statusline should link only the active lane, got %q", body)
	}
}

func TestStatuslineSubjectCapped(t *testing.T) {
	st, err := store.OpenForTest(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	long := strings.Repeat("very long subject ", 20) // ~360 chars
	if _, err := st.CreateTask(ctx, long, "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-long", "/tmp/wt/task-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	s := New(st)
	noDiff(s)

	body := strings.TrimSpace(getStatusline(t, s).Body.String())
	if len(body) > 200 {
		t.Errorf("statusline should cap the subject; line is %d chars: %q", len(body), body)
	}
	if !strings.Contains(body, "…") {
		t.Errorf("capped subject should show the ellipsis, got %q", body)
	}
}

// TestStatuslineSanitizesControlRunes closes round 1's security finding:
// the subject renders into the operator's terminal, so control runes —
// escape sequences, bells, interior newlines — must never survive into the
// body. They arrive via task subjects (only surrounding whitespace is
// trimmed on write) and would otherwise clear screens, rewrite titles, or
// break the one-line contract.
func TestStatuslineSanitizesControlRunes(t *testing.T) {
	st, err := store.OpenForTest(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "evil \x1b[2J\x1b]0;pwned\a\nSECOND LINE\u202e\u200b\ufeff\u2028\u2029 subject", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-evil", "/tmp/wt/task-1", ""); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	s := New(st)
	noDiff(s)

	body := strings.TrimRight(getStatusline(t, s).Body.String(), "\n")
	if strings.Contains(body, "\n") {
		t.Errorf("interior newline survived — one-line contract broken: %q", body)
	}
	// Beyond Cc: bidi/zero-width/separator runes (Cf, Zl, Zp) must not
	// survive either — an unterminated RLO would visually reverse the
	// trusted lane link (task 21, the round-2 residual of task 17).
	for _, bad := range []string{"\x1b", "\a", "\u202e", "\u200b", "\ufeff", "\u2028", "\u2029"} {
		if strings.Contains(body, bad) {
			t.Errorf("control byte %q survived into the status line: %q", bad, body)
		}
	}
	for _, want := range []string{"evil", "SECOND LINE", "/#lane-1"} {
		if !strings.Contains(body, want) {
			t.Errorf("sanitized line should keep the printable text %q, got %q", want, body)
		}
	}
}

func TestStatuslineUnknownPathStill404s(t *testing.T) {
	s := New(newStoreWithLane(t))
	noDiff(s)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/statuslinex", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/statuslinex = %d, want 404", rec.Code)
	}
}
