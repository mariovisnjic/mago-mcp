package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// These tests are white-box (package dashboard) on purpose: they stub the
// unexported diff func so the render tests don't need real git. The MCP tool
// surface is tested black-box in tests/; this component needs to inject a fake.

func newStoreWithLane(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "Dashboard me"); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-dashboard-me", "/tmp/wt/task-1"); err != nil {
		t.Fatalf("start lane: %v", err)
	}
	return st
}

func getBody(t *testing.T, s *Server) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

func TestDashboardRendersLaneDiff(t *testing.T) {
	s := New(newStoreWithLane(t))
	s.diff = func(string) (laneDiff, error) {
		return laneDiff{Stat: " file.go | 2 +-", Status: " M file.go"}, nil
	}
	body := getBody(t, s)
	// html/template escapes '+' to "&#43;" in the HTML source (renders as '+'
	// in the browser), so assert on substrings that don't contain '+'.
	for _, want := range []string{"Dashboard me", "mago/1-dashboard-me", "file.go |", "M file.go"} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered page missing %q", want)
		}
	}
}

func TestDashboardEmpty(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if body := getBody(t, New(st)); !strings.Contains(body, "No open lanes") {
		t.Errorf("empty dashboard should say 'No open lanes'")
	}
}

func TestDashboardShowsGitError(t *testing.T) {
	s := New(newStoreWithLane(t))
	s.diff = func(string) (laneDiff, error) {
		return laneDiff{}, errors.New("not a git repository")
	}
	if body := getBody(t, s); !strings.Contains(body, "not a git repository") {
		t.Errorf("dashboard should surface the git error")
	}
}

// TestGitDiffOnRealRepo exercises the real read-only git helper against a
// throwaway repo: a modified tracked file shows in the stat, an untracked file
// shows in the status.
func TestGitDiffOnRealRepo(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init")
	write("a.txt", "one\n")
	git("add", "a.txt")
	git("commit", "-m", "init")
	write("a.txt", "one\ntwo\n") // modify tracked
	write("b.txt", "new\n")      // add untracked

	d, err := gitDiff(dir)
	if err != nil {
		t.Fatalf("gitDiff: %v", err)
	}
	if !strings.Contains(d.Stat, "a.txt") {
		t.Errorf("stat should mention modified a.txt, got: %q", d.Stat)
	}
	if !strings.Contains(d.Status, "b.txt") {
		t.Errorf("status should mention untracked b.txt, got: %q", d.Status)
	}
}
