package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These are the RED tests for task 161 (dash-dev-embed): templates move from
// the inline `templates` const to //go:embed'd files under
// internal/dashboard/templates/*.html, with a MAGO_DASH_DEV=1 escape hatch
// that re-parses from disk on every request (no rebuild, no MCP reconnect —
// see the design's Server.template() method). The default (non-dev) path is
// unchanged: parse the embedded FS once at New(st), template.Must-style.
//
// Every test below references at least one symbol the design introduces —
// s.devDir, s.template(), parseTemplates, shellFingerprint, templateFS —
// none of which exist yet, so this file does not compile today. That is the
// expected RED shape for this task: a structural refactor of WHERE templates
// live, not a behavior change to pin at the assertion level first.

// devWriteGoodTemplates writes a minimal-but-complete dev template set to
// dir: "page" (nests "lanes" the same way the real page.html does so the
// dev-mode swap is visible through the full HTTP path), "lanes", "tasks",
// and "taskrow" — the four names render()/renderTasks() execute by name.
// Each body carries a literal marker string so a test can prove exactly
// which generation of the file rendered.
func devWriteGoodTemplates(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"page.html":    `{{define "page"}}PAGE-MARKER-V1<div>{{template "lanes" .}}</div>{{end}}`,
		"lanes.html":   `{{define "lanes"}}LANES-MARKER-V1{{range .Lanes}} {{.Task.Subject}}{{end}}{{end}}`,
		"tasks.html":   `{{define "tasks"}}TASKS-MARKER-V1{{range .Active}}{{template "taskrow" .}}{{end}}{{range .Done}}{{template "taskrow" .}}{{end}}{{end}}`,
		"taskrow.html": `{{define "taskrow"}}ROW:{{.Task.Subject}}{{end}}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

// TestDevModeTemplateMethodRereadsPerRequest calls s.template() directly (no
// HTTP) and proves it: (a) parses from s.devDir when MAGO_DASH_DEV=1, and
// (b) never caches — a second call after the on-disk file changed picks up
// the new bytes with no New(st) in between, the "edit + refresh, no rebuild"
// half of criterion 2. s.devDir is assigned directly (white-box, same
// convention as stubbing s.diff elsewhere in this package) rather than
// relying on New(st)'s runtime.Caller(0) resolution, so the test targets a
// throwaway t.TempDir() instead of the real templates/ tree.
func TestDevModeTemplateMethodRereadsPerRequest(t *testing.T) {
	t.Setenv("MAGO_DASH_DEV", "1")
	dir := t.TempDir()
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "lanes.html"), []byte(body), 0o644); err != nil {
			t.Fatalf("write lanes.html: %v", err)
		}
	}

	write(`{{define "lanes"}}v1{{end}}`)

	s := New(newStoreWithLane(t))
	noDiff(s)
	s.devDir = dir

	tmpl, _, err := s.template()
	if err != nil {
		t.Fatalf("s.template() (dev mode, v1): %v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "lanes", pageData{}); err != nil {
		t.Fatalf("execute lanes (v1): %v", err)
	}
	if buf.String() != "v1" {
		t.Fatalf("first s.template() render = %q, want %q", buf.String(), "v1")
	}

	// Change the file on disk. No New(st) call, no server restart — just a
	// second s.template() call, the same shape a real second HTTP request
	// would take.
	write(`{{define "lanes"}}v2{{end}}`)

	tmpl2, _, err := s.template()
	if err != nil {
		t.Fatalf("s.template() (dev mode, v2): %v", err)
	}
	buf.Reset()
	if err := tmpl2.ExecuteTemplate(&buf, "lanes", pageData{}); err != nil {
		t.Fatalf("execute lanes (v2): %v", err)
	}
	if buf.String() != "v2" {
		t.Fatalf("second s.template() render = %q, want %q (dev mode must re-parse per call, not cache)", buf.String(), "v2")
	}
}

// TestDevModeHTTPPathReflectsDiskEditsAcrossRequests is the end-to-end
// version of the test above: it drives real requests through ServeHTTP (GET
// / and GET /tasks) rather than calling s.template() directly, proving
// render() and renderTasks() are actually WIRED to the dev-mode path (design:
// "render() ... and renderTasks() ... change their ... call sites to first
// call s.template()"), not just that the helper method works in isolation.
func TestDevModeHTTPPathReflectsDiskEditsAcrossRequests(t *testing.T) {
	t.Setenv("MAGO_DASH_DEV", "1")
	dir := t.TempDir()
	devWriteGoodTemplates(t, dir)

	s := New(newStoreWithLane(t))
	noDiff(s)
	s.devDir = dir

	getPage := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
		return rec.Body.String()
	}

	if body := getPage("/"); !strings.Contains(body, "PAGE-MARKER-V1") || !strings.Contains(body, "LANES-MARKER-V1") {
		t.Fatalf("GET / did not render the dev-mode v1 templates; body=%.300s", body)
	}
	if body := getPage("/tasks"); !strings.Contains(body, "TASKS-MARKER-V1") {
		t.Fatalf("GET /tasks did not render the dev-mode v1 template; body=%.300s", body)
	}

	// Edit the on-disk templates to v2 and confirm BOTH routes pick it up on
	// their very next request — no rebuild, no reconnect, per criterion 2.
	if err := os.WriteFile(filepath.Join(dir, "page.html"), []byte(`{{define "page"}}PAGE-MARKER-V2<div>{{template "lanes" .}}</div>{{end}}`), 0o644); err != nil {
		t.Fatalf("rewrite page.html: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks.html"), []byte(`{{define "tasks"}}TASKS-MARKER-V2{{end}}`), 0o644); err != nil {
		t.Fatalf("rewrite tasks.html: %v", err)
	}

	if body := getPage("/"); !strings.Contains(body, "PAGE-MARKER-V2") {
		t.Errorf("GET / after editing page.html still serves the old template; body=%.300s", body)
	}
	if body := getPage("/tasks"); !strings.Contains(body, "TASKS-MARKER-V2") {
		t.Errorf("GET /tasks after editing tasks.html still serves the old template; body=%.300s", body)
	}
}

// TestDevModeBrokenTemplateReturns500NotPanic covers criterion 2's error
// path: a syntactically broken on-disk template must surface as a per-request
// http.Error(500) via s.template()'s error return, never a panic that would
// take the whole running dashboard process down — the exact risk of editing
// a template live while the dashboard is being watched. It also proves the
// server recovers on the very next request once the file is fixed, with no
// restart.
func TestDevModeBrokenTemplateReturns500NotPanic(t *testing.T) {
	t.Setenv("MAGO_DASH_DEV", "1")
	dir := t.TempDir()
	devWriteGoodTemplates(t, dir)

	s := New(newStoreWithLane(t))
	noDiff(s)
	s.devDir = dir

	// Sanity: good templates serve fine before anything is broken.
	if body := getBody(t, s); !strings.Contains(body, "PAGE-MARKER-V1") {
		t.Fatalf("sanity GET / before breaking the template failed; body=%.300s", body)
	}

	// Break "lanes" with an unparseable action (unterminated {{).
	if err := os.WriteFile(filepath.Join(dir, "lanes.html"), []byte(`{{define "lanes"}}{{.Task.`), 0o644); err != nil {
		t.Fatalf("write broken lanes.html: %v", err)
	}

	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("ServeHTTP panicked on a broken dev-mode template instead of returning a 500: %v", r)
			}
		}()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("GET / with a broken dev-mode template = %d, want %d", rec.Code, http.StatusInternalServerError)
	}

	// Fix the file. The SAME *Server, same process, next request only.
	devWriteGoodTemplates(t, dir)
	body := getBody(t, s)
	if !strings.Contains(body, "PAGE-MARKER-V1") {
		t.Errorf("server did not recover after the broken template was fixed; body=%.300s", body)
	}
}

// TestNonDevModeIgnoresDiskAndUsesCachedTemplate covers criterion 2's other
// half — the default path is unaffected. Without MAGO_DASH_DEV set, s.devDir
// pointing at a directory whose "lanes" template is an obvious canary must
// never leak into the render: the default path parses the embedded FS once
// at New(st) and never looks at s.devDir again.
func TestNonDevModeIgnoresDiskAndUsesCachedTemplate(t *testing.T) {
	// MAGO_DASH_DEV deliberately left unset.
	s := New(newStoreWithLane(t))
	noDiff(s)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lanes.html"), []byte(`{{define "lanes"}}SHOULD-NEVER-RENDER-CANARY{{end}}`), 0o644); err != nil {
		t.Fatalf("write canary lanes.html: %v", err)
	}
	s.devDir = dir

	body := getBody(t, s)
	if strings.Contains(body, "SHOULD-NEVER-RENDER-CANARY") {
		t.Error("non-dev-mode render consulted s.devDir on disk instead of the cached embedded template")
	}
	if !strings.Contains(body, "Dashboard me") {
		t.Errorf("default (non-dev) path should render normally; body=%.300s", body)
	}
}

// TestTemplateMethodReturnsCachedShellWhenNotDevMode asserts s.template()'s
// non-dev branch returns the EXACT cached s.tmpl/s.shell New(st) already
// computed — pointer equality on *template.Template proves no fresh parse
// happened (a fresh parse of identical bytes would still be a different
// *template.Template value), matching the design's "returns cached s.tmpl/
// s.shell when not in dev mode".
func TestTemplateMethodReturnsCachedShellWhenNotDevMode(t *testing.T) {
	s := New(newStoreWithLane(t))

	tmpl, shell, err := s.template()
	if err != nil {
		t.Fatalf("s.template() (non-dev): %v", err)
	}
	if tmpl != s.tmpl {
		t.Error("non-dev s.template() returned a different *template.Template than the cached s.tmpl — it should not re-parse")
	}
	if shell != s.shell {
		t.Errorf("non-dev s.template() shell = %q, want cached s.shell = %q", shell, s.shell)
	}
}

// TestNewResolvesDevDirNextToSourceTemplates pins the construction-time half
// of the design: New(st) resolves s.devDir via runtime.Caller(0) to the
// on-disk internal/dashboard/templates/ directory sitting next to
// dashboard.go — the SAME files //go:embed compiles in — so dev mode edits
// the files that ship, not a separate copy.
func TestNewResolvesDevDirNextToSourceTemplates(t *testing.T) {
	s := New(newStoreWithLane(t))

	if s.devDir == "" {
		t.Fatal("New(st) did not set s.devDir")
	}
	info, err := os.Stat(filepath.Join(s.devDir, "lanes.html"))
	if err != nil {
		t.Fatalf("s.devDir/lanes.html should exist once task 161's templates/ directory lands: %v", err)
	}
	if info.IsDir() {
		t.Errorf("s.devDir/lanes.html is a directory, want a regular file")
	}
}

// TestEmbeddedTemplatesByteCompatible exercises the production //go:embed FS
// directly through the new parseTemplates(fsys fs.FS) helper and re-checks
// one of the sharpest pre-existing pinned assertions (name_test.go's exact
// lane-header markup, `<h2>dashboard-me <span class="muted">#1</span> —
// Dashboard me`) against it. This is criterion 3 (rendered output otherwise
// byte-compatible): once templates move from the inline `templates` const to
// internal/dashboard/templates/*.html, this exact header string must still
// come out byte-for-byte the same. It fails to COMPILE today because neither
// parseTemplates nor templateFS (the //go:embed var) exists yet — a
// legitimate red for a structural, not-yet-implemented refactor.
func TestEmbeddedTemplatesByteCompatible(t *testing.T) {
	tmpl, err := parseTemplates(templateFS)
	if err != nil {
		t.Fatalf("parseTemplates(templateFS): %v", err)
	}

	s := &Server{store: newStoreWithLane(t), tmpl: tmpl}
	noDiff(s)

	body := getBody(t, s)
	const want = `<h2>dashboard-me <span class="muted">#1</span> — Dashboard me`
	if !strings.Contains(body, want) {
		t.Errorf("embedded-template render lost the pinned lane header format %q; body=%.400s", want, body)
	}
}

// TestShellFingerprintDeterministicOverEmbeddedFS pins shellFingerprint's
// contract (sha256 over sorted filenames+contents, per the design) against
// the real embedded FS: same input, same output, and never empty — the
// property the poller's rebuild-detection (X-Mago-Shell) depends on across
// the templates/*.html split, an ETag-regression-style check in the spirit
// of task 160's fingerprint hardening but for the shell fingerprint rather
// than the per-lane one.
func TestShellFingerprintDeterministicOverEmbeddedFS(t *testing.T) {
	fp1, err := shellFingerprint(templateFS)
	if err != nil {
		t.Fatalf("shellFingerprint(templateFS): %v", err)
	}
	fp2, err := shellFingerprint(templateFS)
	if err != nil {
		t.Fatalf("shellFingerprint(templateFS) (second call): %v", err)
	}
	if fp1 != fp2 {
		t.Errorf("shellFingerprint(templateFS) not deterministic: %q vs %q", fp1, fp2)
	}
	if fp1 == "" {
		t.Error("shellFingerprint(templateFS) returned an empty string")
	}
}

// TestNewUsesShellFingerprintOfEmbeddedFS ties New(st)'s s.shell to
// shellFingerprint(templateFS) specifically — not just "some non-empty
// string" — so a future change to shellFingerprint's algorithm or to what
// New wires it to is caught here rather than only via the poller's runtime
// behavior.
func TestNewUsesShellFingerprintOfEmbeddedFS(t *testing.T) {
	want, err := shellFingerprint(templateFS)
	if err != nil {
		t.Fatalf("shellFingerprint(templateFS): %v", err)
	}

	s := New(newStoreWithLane(t))
	if s.shell != want {
		t.Errorf("New(st).shell = %q, want shellFingerprint(templateFS) = %q", s.shell, want)
	}
}
