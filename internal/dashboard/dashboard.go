// Package dashboard is a loopback HTTP view of the harness's open lanes and
// their live worktree diffs, rendered GitHub-style side-by-side. It reads the
// same store the MCP server writes, and (unlike the git-blind MCP server) runs
// read-only git to compute each diff.
//
// The page refreshes without flicker: instead of a meta-refresh full reload, a
// small script polls /fragment with an ETag (a fingerprint of the diffs). When
// nothing changed the server returns 304 and the DOM is left untouched.
package dashboard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// templateFS embeds the dashboard's HTML templates (CSS/markup/JS), compiled
// into the binary so the default path needs no on-disk templates directory
// at runtime. MAGO_DASH_DEV=1 bypasses this in favor of re-reading the same
// files from disk on every request — see Server.template() and devDir below.
//
// The shared templates/css.html block renders .empty a few rules earlier
// than the pre-refactor per-page inline CSS did; the reorder is deliberate
// (task 161) and cascade-inert, since none of the reordered selectors conflict.
//
//go:embed templates/*.html
var templateFS embed.FS

// Server renders the dashboard. diff is injectable so tests can stub git.
type Server struct {
	store *store.Store
	diff  diffFunc
	tmpl  *template.Template
	shell string // sha256(sorted template filenames+contents) — see shellFingerprint

	dev    bool   // MAGO_DASH_DEV=1: template() re-parses devDir from disk on every call
	devDir string // internal/dashboard/templates next to the source file, set by New regardless of dev
}

// New builds a dashboard server backed by st, using real git for diffs.
//
// devDir is resolved unconditionally (via runtime.Caller, next to this
// source file) because it names a filesystem fact independent of dev mode —
// only whether template() actually reads from it depends on MAGO_DASH_DEV.
// In the default (non-dev) path the embedded FS is parsed and fingerprinted
// once here, template.Must-style: a broken embedded template is a build-time
// bug, so failing loudly at startup is correct — the graceful per-request
// error path in template() is dev mode's alone, where a human is mid-edit.
func New(st *store.Store) *Server {
	s := &Server{
		store: st,
		diff:  gitFullDiff,
	}

	if _, file, _, ok := runtime.Caller(0); ok {
		s.devDir = filepath.Join(filepath.Dir(file), "templates")
	}

	if os.Getenv("MAGO_DASH_DEV") != "" {
		s.dev = true
		return s
	}

	s.tmpl = template.Must(parseTemplates(templateFS))
	shell, err := shellFingerprint(templateFS)
	if err != nil {
		// The embedded FS is compiled in; reading it back can't fail.
		panic(fmt.Sprintf("dashboard: shellFingerprint(templateFS): %v", err))
	}
	s.shell = shell
	return s
}

// template returns the template set to render with and its shell fingerprint.
// Outside dev mode it returns the cached s.tmpl/s.shell New built at startup
// — no disk access, no re-parse. In dev mode (MAGO_DASH_DEV=1) it re-parses
// s.devDir from disk on every call, so an on-disk edit is visible on the very
// next request with no rebuild and no MCP reconnect; a parse error (e.g. a
// mid-edit syntax mistake) comes back as an error for the caller to turn into
// a per-request http.Error, never a panic that would take the process down.
func (s *Server) template() (*template.Template, string, error) {
	if !s.dev {
		return s.tmpl, s.shell, nil
	}
	fsys := os.DirFS(s.devDir)
	tmpl, err := parseTemplates(fsys)
	if err != nil {
		return nil, "", fmt.Errorf("dev-mode template parse (devDir=%s): %w", s.devDir, err)
	}
	shell, err := shellFingerprint(fsys)
	if err != nil {
		return nil, "", fmt.Errorf("dev-mode shell fingerprint (devDir=%s): %w", s.devDir, err)
	}
	return tmpl, shell, nil
}

// templateHTMLFiles lists every ".html" file under fsys, sorted, at any
// depth — so the same helper works whether fsys is rooted AT the templates
// directory (os.DirFS(s.devDir), or a to-be-stripped embed.FS) or still
// carries the templates/ prefix (the raw //go:embed'd templateFS, embedded
// relative to this package's directory).
func templateHTMLFiles(fsys fs.FS) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".html") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// parseTemplates parses every *.html file in fsys into one named template
// set (each file holds a single {{define "name"}} block; see templates/).
func parseTemplates(fsys fs.FS) (*template.Template, error) {
	files, err := templateHTMLFiles(fsys)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("parseTemplates: no .html files found")
	}
	return template.New("dash").ParseFS(fsys, files...)
}

// shellFingerprint fingerprints the template set — the page's CSS/markup/JS
// shell, as opposed to the per-lane DATA the "lanes" fragment renders — as a
// sha256 over each file's sorted name and contents. Outside dev mode this is
// computed once at New and fixed for the process's life (it can only change
// across a rebuild+restart); that is exactly the signal the poller's reload
// check (in page.html's embedded <script>) needs. Left unquoted (unlike the
// ETag): it travels in its own header (X-Mago-Shell), not an ETag/
// If-None-Match pair, so RFC 7232's quoting rule does not apply to it.
func shellFingerprint(fsys fs.FS) (string, error) {
	files, err := templateHTMLFiles(fsys)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, f := range files {
		data, err := fs.ReadFile(fsys, f)
		if err != nil {
			return "", err
		}
		h.Write([]byte(f))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type laneView struct {
	Task       store.Task
	Steps      []stepView     // the per-lane step tracker, rendered above the diff
	Chips      []checkerChip  // checker states while the lane sits at review
	Dispatches []dispatchChip // running build subagents ('agent running' chips), at any stage
	Revise     *reviseView    // why the lane looped back, when the last round said revise
	Files      []fileDiff
	FileErrs   []fileErr // per-file diff failures, shown alongside Files (never a silent drop)
	Err        string    // non-empty if git failed for this worktree as a whole
}

type pageData struct {
	Lanes []laneView
	FP    string // the fragment's ETag (quoted per RFC 7232) — seeds the poller's fp
	Shell string // this process's shell version — seeds the poller's reload check
}

// laneViews reads every open lane and computes its diff — the data the
// "lanes" template renders. It computes no fingerprint itself: task 160
// found the old hand-picked hash of these same reads had drifted from what
// actually renders, three separate ways (a field rendered but never hashed,
// a field hashed on one branch and not the other, and a derived render
// value — the consolidator chip's staleness — driven by state the hash never
// captured at all). render below hashes the TEMPLATE'S OUTPUT instead of a
// hand-picked field list, which makes that whole class of drift structurally
// impossible: whatever changes in the rendered bytes changes the hash, full
// stop, with nothing left to remember to keep in sync.
func (s *Server) laneViews() ([]laneView, error) {
	lanes, err := s.store.ListLanes(context.Background())
	if err != nil {
		return nil, err
	}
	views := make([]laneView, 0, len(lanes))
	for _, t := range lanes {
		v := laneView{Task: t}

		// Review/timeline state renders on the page (steps, chips, the
		// revise banner).
		head, err := s.store.StageHead(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		reports, decisions, err := s.store.ReviewLog(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		consolidations, err := s.store.ConsolidationLogManifest(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		driftPassed, err := s.store.DriftPassCurrent(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		roster, err := s.store.RequiredRosterCurrent(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		// Dispatches render as chips at any stage. Running rows are 'agent
		// running' chips; parked rows (closed but a handle survived) are a
		// distinct resumable chip. running and parked are disjoint by
		// ended_at, so a live agent is never shown as parked.
		active, err := s.store.ActiveDispatches(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		parked, err := s.store.ListDispatches(context.Background(), store.DispatchFilter{TaskID: t.ID, State: store.DispatchParked})
		if err != nil {
			return nil, err
		}
		v.Dispatches = make([]dispatchChip, 0, len(active)+len(parked))
		for _, d := range active {
			v.Dispatches = append(v.Dispatches, dispatchChip{Label: d.Label})
		}
		for _, d := range parked {
			v.Dispatches = append(v.Dispatches, dispatchChip{Label: d.Label, Parked: true})
		}
		// The pre-mortem chip's state. Read through the MANIFEST projection, not a
		// third reader: the chip renders only round/verdict/head, so the per-poll
		// query never carries a sketch (the same reason the consolidations read
		// just above uses ConsolidationLogManifest rather than the verbatim log).
		premortems, err := s.store.PremortemLogManifest(context.Background(), t.ID)
		if err != nil {
			return nil, err
		}
		v.Steps, v.Chips, v.Revise = laneProgress(t, head, driftPassed, roster, reports, consolidations, decisions, premortems)

		if files, ferrs, derr := s.diff(t.WorktreePath); derr != nil {
			v.Err = derr.Error()
		} else {
			v.Files = files
			v.FileErrs = ferrs
		}
		views = append(views, v)
	}
	return views, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/":
		s.render(w, "page", "")
	case "/fragment":
		s.render(w, "lanes", r.Header.Get("If-None-Match"))
	case "/statusline":
		// One plain-text line for the Claude Code status line — see
		// statusline.go and scripts/mago-statusline.sh.
		s.serveStatusline(w, r)
	case "/tasks":
		// The all-tasks overview — every task (not just open lanes),
		// filterable by state. A cheap on-demand render, no diff/ETag/poll;
		// see tasks.go.
		s.renderTasks(w, r)
	case healthPath:
		// Prove possession of the claimed nonce WITHOUT disclosing it: answer
		// the caller's challenge with HMAC(nonce, challenge). A poller can't
		// learn the nonce, so it can't replay us after a port-swap.
		nonce, _ := s.store.DashboardNonce(r.Context())
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if nonce != "" {
			fmt.Fprintln(w, healthResponse(nonce, r.URL.Query().Get("c")))
		}
	default:
		http.NotFound(w, r)
	}
}

// render writes the named template. s.template() resolves the template set
// and shell fingerprint first — outside dev mode that's the cached values
// New built (no disk access); in dev mode it's a fresh re-parse of devDir,
// and a parse error here becomes a per-request 500, never a panic. Once
// resolved, X-Mago-Shell is set unconditionally — it costs nothing to send
// even on the error path below, and the poller needs it on every response (a
// 500 included) to notice a rebuild+restart as early as possible. The
// "lanes" fragment is then rendered into a buffer so the ETag is a hash of
// the exact bytes a client would receive; for the fragment path, if the
// caller's ETag still matches, this returns 304 (nothing to redraw) WITHOUT
// ever writing the buffer. Only after that header dance succeeds does the
// buffered bytes become the response body, so what got hashed is
// byte-for-byte what gets served — no hand-picked field list left to drift
// from either.
func (s *Server) render(w http.ResponseWriter, name, ifNoneMatch string) {
	tmpl, shell, err := s.template()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Mago-Shell", shell)

	views, err := s.laneViews()
	if err != nil {
		http.Error(w, "read lanes: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "lanes", pageData{Lanes: views}); err != nil {
		http.Error(w, "render lanes: "+err.Error(), http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256(buf.Bytes())
	etag := fmt.Sprintf("%q", hex.EncodeToString(sum[:])) // RFC 7232 opaque-tag: DQUOTE ... DQUOTE

	w.Header().Set("ETag", etag)
	if name == "lanes" && ifNoneMatch == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if name == "lanes" {
		w.Write(buf.Bytes())
		return
	}
	// "page": the buffer above only existed to derive the ETag/data-fp seed.
	// Render the full document with "lanes" nested inside it in the usual
	// way ({{template "lanes" .}}, unchanged in the template below) using
	// the SAME views already read — a second, cheap template execution of a
	// small fragment, not a second store/git read, and (deliberately) not a
	// template.HTML re-injection of the buffer either, matching the same
	// avoidance renderTasks already documents for /tasks.
	_ = tmpl.ExecuteTemplate(w, name, pageData{Lanes: views, FP: etag, Shell: shell})
}
