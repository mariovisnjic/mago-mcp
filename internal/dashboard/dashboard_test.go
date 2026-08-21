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
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "Dashboard me", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := st.StartLane(ctx, 1, "mago/1-dashboard-me", "/tmp/wt/task-1", ""); err != nil {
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

func TestDashboardRendersSideBySide(t *testing.T) {
	s := New(newStoreWithLane(t))
	s.diff = func(string) ([]fileDiff, []fileErr, error) {
		return parseUnifiedDiff(`diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,2 +1,2 @@
 keep
-old line
+new line
`), nil, nil
	}
	body := getBody(t, s)
	for _, want := range []string{
		"Dashboard me", "mago/1-dashboard-me", "README.md",
		"old line", "new line", // both sides present
		`class="side old"`, `class="side new"`, // side-by-side columns rendered
		`id="lane-1"`,        // the anchor dashboard_url deep links point at
		`class="stage plan"`, // the TDD stage badge (fresh lane sits at plan)
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered page missing %q", want)
		}
	}
}

// TestFragmentETag covers the no-flicker mechanism: an unchanged fingerprint
// yields 304 (so the client leaves the DOM alone).
func TestFragmentETag(t *testing.T) {
	s := New(newStoreWithLane(t))
	s.diff = func(string) ([]fileDiff, []fileErr, error) {
		return parseUnifiedDiff("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n"), nil, nil
	}

	first := httptest.NewRecorder()
	s.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/fragment", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("first /fragment = %d, want 200", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("/fragment did not set an ETag")
	}

	req := httptest.NewRequest(http.MethodGet, "/fragment", nil)
	req.Header.Set("If-None-Match", etag)
	second := httptest.NewRecorder()
	s.ServeHTTP(second, req)
	if second.Code != http.StatusNotModified {
		t.Errorf("unchanged /fragment = %d, want 304", second.Code)
	}
}

func TestDashboardEmpty(t *testing.T) {
	st, err := store.OpenForTest(filepath.Join(t.TempDir(), "test.db"))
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
	s.diff = func(string) ([]fileDiff, []fileErr, error) {
		return nil, nil, errors.New("not a git repository")
	}
	if body := getBody(t, s); !strings.Contains(body, "not a git repository") {
		t.Errorf("dashboard should surface the git error")
	}
}

func TestHealthz(t *testing.T) {
	st := newStoreWithLane(t)
	// /healthz proves possession of the claimed nonce by HMAC-ing the
	// caller's challenge — it never serves the nonce itself.
	if err := st.ClaimDashboard(context.Background(), "health-nonce-xyz"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	rec := httptest.NewRecorder()
	New(st).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, healthPath+"?c=chal", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d, want 200", healthPath, rec.Code)
	}
	got := strings.TrimSpace(rec.Body.String())
	if got == "health-nonce-xyz" {
		t.Fatal("/healthz served the raw nonce")
	}
	if got != healthResponse("health-nonce-xyz", "chal") {
		t.Errorf("%s body = %q, want HMAC(nonce, chal)", healthPath, got)
	}
}

// TestEnsureStartsThenPeerReuses covers both sides of the embed contract: a
// free port is served by this process, and a second Ensurer on the same port
// adopts the first dashboard instead of failing. The listener goroutine leaks
// until the test process exits, which is fine — production ties it to mago's
// life.
func TestEnsureStartsThenPeerReuses(t *testing.T) {
	// Two co-located mago instances share the SAME store — the channel the
	// port-holder's nonce lives in, so the peer can authenticate and adopt.
	st := newStoreWithLane(t)
	url1, started, err := NewEnsurer(st, "127.0.0.1:0").Ensure()
	if err != nil || !started {
		t.Fatalf("first Ensure: url=%q started=%v err=%v", url1, started, err)
	}

	addr := strings.TrimPrefix(url1, "http://")
	url2, started2, err := NewEnsurer(st, addr).Ensure()
	if err != nil {
		t.Fatalf("peer Ensure: %v", err)
	}
	if started2 {
		t.Error("peer Ensure claims to have started a new listener")
	}
	if url2 != url1 {
		t.Errorf("reused url = %q, want %q", url2, url1)
	}
}

// TestEnsureRefusesForeignPort: a busy port that is NOT a mago dashboard must
// surface an error, never a link to someone else's server.
func TestEnsureRefusesForeignPort(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("hello"))
	}))
	t.Cleanup(foreign.Close)

	addr := strings.TrimPrefix(foreign.URL, "http://")
	if url, _, err := NewEnsurer(newStoreWithLane(t), addr).Ensure(); err == nil {
		t.Errorf("Ensure reused a non-mago server at %q", url)
	}
}

// TestGitFullDiffOnRealRepo exercises the real read-only git path against a
// throwaway repo: a modified tracked file and an untracked new file both appear.
func TestGitFullDiffOnRealRepo(t *testing.T) {
	dir := t.TempDir()
	// This builder's git helper inherits the process env via os.Environ(), so
	// drop git's four repository-discovery vars first — otherwise, under
	// criterion 4's exported-vars run, init/add/commit operate on the alien repo
	// the ambient env points at instead of this fixture.
	discoveryVarsNeutralized(t)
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
	write("b.txt", "new\n")      // untracked

	files, _, err := gitFullDiff(dir)
	if err != nil {
		t.Fatalf("gitFullDiff: %v", err)
	}

	// A modified tracked file and an untracked new file both appear, and the
	// diff parses into exactly those two files.
	if len(files) != 2 {
		t.Fatalf("parsed %d files from real diff, want 2 (%q)", len(files), diffPathsOf(files))
	}
	byPath := make(map[string]fileDiff, len(files))
	for _, f := range files {
		byPath[f.Path] = f
	}
	addedText := func(f fileDiff) string {
		var b strings.Builder
		for _, r := range f.Rows {
			b.WriteString(r.NewText)
			b.WriteByte('\n')
		}
		return b.String()
	}
	if f, ok := byPath["a.txt"]; !ok {
		t.Errorf("modified tracked file a.txt missing; got %q", diffPathsOf(files))
	} else if !strings.Contains(addedText(f), "two") {
		t.Errorf("a.txt diff missing the added line %q", "two")
	}
	if f, ok := byPath["b.txt"]; !ok {
		t.Errorf("untracked file b.txt missing; got %q", diffPathsOf(files))
	} else if !strings.Contains(addedText(f), "new") {
		t.Errorf("b.txt diff missing the added line %q", "new")
	}
}
