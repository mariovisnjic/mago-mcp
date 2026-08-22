// Package store is the data layer: it owns the SQLite database, applies
// migrations, and exposes domain methods (CreateTask, GetTask). It returns
// plain Go values and errors — it knows nothing about MCP or envelopes.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver (no cgo)
)

// migrationsFS bakes the .sql files INTO the compiled binary. That matters
// because Claude Code launches the binary from an unknown working directory —
// reading migrations from disk at runtime would be fragile. Embedded, they
// travel inside the executable.
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

// ErrNotFound is returned by GetTask/UpdateTask when no task has the given id.
var ErrNotFound = errors.New("task not found")

// ValidStatuses is the set of legal task statuses. It MUST stay in sync with the
// CHECK constraint in migrations/0001_init.sql — the DB is the ultimate gate;
// this mirror just lets the tools layer reject a bad value with a friendly
// message before the write instead of surfacing a raw constraint error.
var ValidStatuses = []string{"pending", "in_progress", "completed", "abandoned"}

// IsValidStatus reports whether s is a legal task status.
func IsValidStatus(s string) bool { return slices.Contains(ValidStatuses, s) }

// ValidStages is the set of legal TDD stages, mirroring the CHECK constraint in
// migrations/0005_design.sql the same way ValidStatuses mirrors its own.
var ValidStages = []string{"plan", "design", "red", "green"}

// IsValidStage reports whether s is a legal task stage.
func IsValidStage(s string) bool { return slices.Contains(ValidStages, s) }

// stageAfter maps each stage to the single stage that may legally follow it:
// investigation first (plan→design), then failing tests (design→red), make
// them pass (red→green), and new failing tests open the next cycle (green→red
// — the design holds for the whole task, so later cycles skip it). Anything
// else is an illegal move.
var stageAfter = map[string]string{"plan": "design", "design": "red", "red": "green", "green": "red"}

// ErrIllegalTransition is returned by AdvanceStage for a stage move that skips
// the TDD order.
var ErrIllegalTransition = errors.New("illegal stage transition")

// ErrTaskClosed is returned by AdvanceStage when the task is completed or
// abandoned — closed tasks don't move through stages.
var ErrTaskClosed = errors.New("task is closed")

// ErrNoLane is returned by AdvanceStage when the task has no open lane — the
// worktree + dashboard link (task_start) are the enforced first step of every
// task, before any stage moves.
var ErrNoLane = errors.New("task has no open lane")

// ValidCheckers is the review roster, mirroring the CHECK constraint in
// migrations/0024_refuter_seat.sql: security, technical validity, coverage of
// the task's brief, and the refuter — the purely adversarial seat ("this code
// has a bug; find it") that joins every roster containing a code seat.
// Refuter comes LAST deliberately: order here is the order missing checkers
// are reported in, and the lens seats keep their places.
var ValidCheckers = []string{"security", "validity", "coverage", "refuter"}

// IsValidChecker reports whether s is a known review checker.
func IsValidChecker(s string) bool { return slices.Contains(ValidCheckers, s) }

// ValidVerdicts is the set of legal checker verdicts.
var ValidVerdicts = []string{"pass", "fail"}

// IsValidVerdict reports whether s is a legal checker verdict.
func IsValidVerdict(s string) bool { return slices.Contains(ValidVerdicts, s) }

// ValidDecisions is the set of legal review-round decisions.
var ValidDecisions = []string{"ship", "revise"}

// IsValidDecision reports whether s is a legal review decision.
func IsValidDecision(s string) bool { return slices.Contains(ValidDecisions, s) }

// ErrNotGreen is returned by the review writers when the task hasn't finished
// its TDD cycle — review starts after green.
var ErrNotGreen = errors.New("task is not at stage green")

// ErrAlreadyReported is returned by RecordReview when this checker already
// reported in the current round.
var ErrAlreadyReported = errors.New("checker already reported this round")

// ErrReviewIncomplete is returned by CloseReview while checker reports are
// still missing for the current round.
var ErrReviewIncomplete = errors.New("review round incomplete")

// ErrUnacknowledgedFail is returned by CloseReview when a 'ship' decision
// would silently override a fail verdict — shipping over a fail is closer
// discretion, but only with the acknowledgment on the record (notes).
var ErrUnacknowledgedFail = errors.New("round has fail verdicts and no acknowledging notes")

// ErrReroundCap is returned by CloseReview when a 'revise' decision would open
// a re-round past reroundCap. On the exact precedent of ErrUnacknowledgedFail
// it is a gate-with-acknowledgment: the close is refused only while notes is
// empty, so recording the human's decision in notes unblocks it (mago has no
// human channel; the non-empty notes is the attestation it can verify). The
// point is to stop a lead mechanically grinding a task through unbounded
// re-rounds — each one paying a full review panel.
var ErrReroundCap = errors.New("re-round cap reached: acknowledgment required in notes")

// reroundCap is how many 'revise' closes a task may accumulate before the next
// one is gated: the first two (opening rounds 2 and 3) are free; the third —
// the close that would open round 4 — needs the acknowledgment in notes.
const reroundCap = 2

// ReroundCapError carries the prior-revise count out past ErrReroundCap so the
// tools layer can name it in the refusal — the lead is told exactly how many
// revises are already on record. It satisfies errors.Is(err, ErrReroundCap),
// so the sibling gates' `errors.Is` matching keeps working unchanged.
type ReroundCapError struct {
	PriorRevise int // 'revise' closes already recorded on the task
	Cap         int // reroundCap — the threshold that was reached
}

func (e *ReroundCapError) Error() string {
	return fmt.Sprintf("re-round cap reached: %d prior revise closes (cap %d); acknowledgment required in notes", e.PriorRevise, e.Cap)
}

func (e *ReroundCapError) Is(target error) bool { return target == ErrReroundCap }

// Store owns the single database handle. Every tool talks to the DB through it.
type Store struct {
	db *sql.DB
}

// Task is one row of the tasks table. The json tags match the envelope field
// names so the tools layer can hand a Task straight to the caller. Branch,
// WorktreePath and RepoPath are empty until a lane is opened (see StartLane);
// omitempty keeps them out of the output for tasks that haven't been started.
//
// RepoPath is the key finding_list's cross-task scope groups on, so it is on the
// read surface for one reason: a repo scope nothing can tell you the value of is
// a scope no caller can use.
//
// RiskClass is "" (unset) unless somebody classified the task — which is what
// every row written before migration 0028 reads as, and unset gates nothing.
// omitempty, so an unclassed task's projection is byte-for-byte what it was
// before the column existed.
type Task struct {
	ID           int64  `json:"task_id"`
	Subject      string `json:"subject"`
	Name         string `json:"-"` // stored slug; readers emit DisplayName instead
	Brief        string `json:"brief,omitempty"`
	Status       string `json:"status"`
	Stage        string `json:"stage"`
	Branch       string `json:"branch,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
	RepoPath     string `json:"repo_path,omitempty"`
	RiskClass    string `json:"risk_class,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// DeriveName is THE slug derivation, shared by every surface: lowercase,
// alnum runs separated by single hyphens, capped at 25 chars with no
// trailing hyphen, "task" when nothing survives. Names must stay safe for
// branch names, paths, and URLs — one derivation, so they always agree.
func DeriveName(s string) string {
	var b strings.Builder
	prevHyphen := true // swallow leading separators
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevHyphen = false
		case !prevHyphen:
			b.WriteByte('-')
			prevHyphen = true
		}
	}
	name := truncateSlug(b.String(), 25)
	if name == "" {
		name = "task"
	}
	return name
}

// truncateSlug caps an already-normalized slug (lowercase ASCII alnum runs
// joined by single hyphens) at budget bytes, preferring a word boundary over a
// mid-word cut and never leaving a trailing hyphen. When the cut would land
// inside a word (the byte at budget is not a hyphen) it backs up to the last
// hyphen within budget; a single unbroken word longer than budget has no
// hyphen to back up to, so the hard cut stays. The slug is ASCII by
// construction (DeriveName writes only [a-z0-9] and '-'), so byte-indexing and
// LastIndexByte are sound — no rune can be split. Shared by DeriveName and the
// collision suffix builder so there is one truncation rule.
func truncateSlug(slug string, budget int) string {
	if len(slug) <= budget {
		return strings.Trim(slug, "-")
	}
	cut := slug[:budget]
	if slug[budget] != '-' { // cut lands mid-word
		if i := strings.LastIndexByte(cut, '-'); i >= 0 {
			cut = cut[:i] // back up to the last boundary in budget; else hard cut stays
		}
	}
	return strings.Trim(cut, "-")
}

// DisplayName is the task's obvious name: the stored slug when one was set
// at create, otherwise derived from the subject — which is how rows from
// before the name column render named without any backfill.
func (t Task) DisplayName() string {
	if t.Name != "" {
		return t.Name
	}
	return DeriveName(t.Subject)
}

// LaneOpen reports whether the task has an OPEN lane: a worktree AND still
// in_progress. It is the Go mirror of ListLanes' WHERE clause (see the SELECT
// in ListLanes), the same way ValidStatuses mirrors the status CHECK — one
// definition of "open lane" that every enumeration site shares. worktree_path
// is never cleared once StartLane writes it, so a completed/abandoned task
// keeps a non-empty WorktreePath; checking the path ALONE would leak lane
// affordances (task_list's lane fields, the dashboard's /#lane-N deep-link)
// onto tasks that no longer have a lane on the dashboard.
func (t Task) LaneOpen() bool {
	return t.WorktreePath != "" && t.Status == "in_progress"
}

// taskColumns is the SELECT list shared by GetTask and ListTasks, kept in one
// place so the column order always matches the Scan order below. It is also the
// reason a new task column reaches all seven SELECT sites in one edit — and why
// a desync between this list and scanTask fails LOUDLY (a Scan destination-count
// mismatch on every task read) rather than silently on one path.
const taskColumns = `id, subject, name, brief, status, stage, branch, worktree_path, repo_path, risk_class, created_at, updated_at`

// scanTask reads one row (in taskColumns order) into a Task.
func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	err := row.Scan(&t.ID, &t.Subject, &t.Name, &t.Brief, &t.Status, &t.Stage, &t.Branch, &t.WorktreePath, &t.RepoPath, &t.RiskClass, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

// ErrBadDBPath is returned by Open for a path that is not a filesystem path.
// The value (MAGO_DB, in both commands) is read by TWO parsers before it ever
// reaches the filesystem: the driver's, which splits the DSN at the FIRST '?'
// whoever wrote it, and SQLite's own URI parser, which truncates the filename
// at '#' and decodes percent-escapes inside it. Composing the DSN (dsn below)
// keeps our parameters out of the first parser's reach, but composition's answer
// to `store.db?_txlock=deferred` is to open a brand-new empty database at a file
// with that literal name, silently — and we cannot know whether that or a
// parameter was meant. So, as with ErrUnsafeBranch below, an ambiguous caller
// value is refused with the offending byte named rather than guessed at.
var ErrBadDBPath = errors.New("database path is not a filesystem path")

// checkDBPath refuses a path one of those two parsers would read as something
// other than a name on disk. It inspects the WHOLE path, not just the last
// element: SQLite decodes percent-escapes and honours '#' anywhere in a URI
// filename, so a directory component carries the same hazards as the basename.
func checkDBPath(path string) error {
	if strings.HasPrefix(path, "file:") {
		return fmt.Errorf("%w: %q starts with %q, which SQLite reads as a URI instead of a filename; give the path on its own", ErrBadDBPath, path, "file:")
	}
	if path == ":memory:" {
		return fmt.Errorf("%w: %q is SQLite's in-memory database, and every handle gets a PRIVATE one — the migrations would run on one database and the server would then serve another, empty one; give a file path", ErrBadDBPath, path)
	}
	if i := strings.IndexByte(path, '?'); i >= 0 {
		return fmt.Errorf("%w: %q contains %q at byte %d, which SQLite reads as the start of URI query parameters — the store's own (journal_mode, busy_timeout, _txlock) would be the ones replaced", ErrBadDBPath, path, path[i], i)
	}
	if i := strings.IndexByte(path, '#'); i >= 0 {
		return fmt.Errorf("%w: %q contains %q at byte %d, which SQLite reads as the start of a URI fragment — it truncates the filename there and opens a different file", ErrBadDBPath, path, path[i], i)
	}
	return nil
}

// ErrUnprotectedStore is returned by Open for a store file another local user
// can read and that mago cannot tighten. The store is not merely data: it holds
// the dashboard nonce (migration 0014) whose possession is the WHOLE of the
// proof /healthz serves, so reading it is enough to be adopted as the dashboard
// port-holder — verbatim the finding 0014 exists to close — and it holds the
// findings ledger, i.e. verified still-unfixed defects narrated with file:line
// citations and reproduction steps. A store mago cannot protect therefore fails
// Open closed rather than serving those to whoever else is on the machine.
var ErrUnprotectedStore = errors.New("store file is readable by other local users")

// chmodFile is os.Chmod behind a package-level seam, so a test can make the
// chmod fail without a foreign owner, a read-only mount or root: measured, a
// chmod of a file we own succeeds even inside an r-x directory, so the refusal
// below is not otherwise reachable from a `go test`. Same reasoning as diffFunc
// in internal/dashboard/git.go — an indirection tests can stub instead of
// invoking the real thing.
var chmodFile = os.Chmod

// protectStoreFile clears every group and other permission bit from the store
// file and from the two WAL sidecars beside it, and refuses with
// ErrUnprotectedStore if the store file is still readable by a non-owner
// afterwards. SQLite asks for 0644 when it creates a database, and that request
// is the driver's, not the umask's — measured identical under umask 022, 002 and
// 000 — so without this the store is world-readable wherever the caller's own
// directory does not happen to hide it.
//
// WHY THE CALL SITS BETWEEN Open's TWO HANDLES. SQLite propagates the database
// file's mode to the -wal and -shm it creates beside it, and the migration
// handle's clean close DELETES those two. Tightening the file after that close
// and before the live handle opens therefore gets the sidecars for free: the
// live handle recreates them at the file's new mode. Earlier is impossible — the
// file does not exist until the first handle creates it (chmod ENOENT). Later is
// worse than it looks: a chmod after Open returns leaves store.db at 0600 and
// both sidecars at 0644, and the nonce physically lives in the -wal (store.db
// does not contain its bytes until a checkpoint), so `strings store.db-wal`
// still hands over the secret. The explicit sidecar pass below covers the one
// residual propagation cannot reach: a second connection to the same database
// still open, whose sidecars the migration handle's close did not delete.
// Tightening files that connection has open is measured safe for it — the mode
// is checked at open, not per read.
//
// WHY THE SIDECAR NAMES COME FROM THE RESOLVED PATH. SQLite resolves symlinks
// before it names the files it creates beside the database, so when the final
// component of the path is a symlink — MAGO_DB=~/.mago-mcp/store.db pointing at
// /data/mago/target.db, the shape `ln -s` and dotfile management produce — the
// sidecars are target.db-wal and target.db-shm, names no concatenation onto the
// UNRESOLVED path can build. This is not a safe case, contrary to what task
// 98's design evidence claimed: round 1's loop concatenated onto the path as
// given, stat-ed two names nothing had created, skipped both, and left the
// nonce-bearing -wal at 0644 while Open reported success. Only the SIDECAR
// PREFIX is resolved. The db-file half deliberately keeps the path as given:
// os.Stat and os.Chmod follow symlinks, so the target is already the file whose
// mode is read and written, and the refusal should name the path the operator
// configured rather than one they never typed. EvalSymlinks fails only on a
// path component that does not exist, a dangling link, or a symlink loop, none
// of them reachable from this call site — SQLite has created the file and
// migrate() has written through it — so the fallback to the unresolved path is
// there to preserve exactly the old behaviour should that ever stop holding,
// not because an error is expected.
//
// WHY THE BITS ARE CLEARED RATHER THAN SET TO 0600. perm &^ 0o077 is exactly the
// invariant's repair and never GRANTS anything. Measured, Open succeeds on a
// 0444 store (nothing writes when no migration is pending), so a literal 0600
// would take a write permission mago demonstrably does not need and would
// silently un-freeze a deliberately read-only store; the mask leaves 0444 as
// 0400.
//
// WHY THE RE-STAT DECIDES AND NOT THE CHMOD'S ERROR. Some filesystems ignore or
// refuse a mode they cannot represent (FAT/exFAT mounted with fmask=, some FUSE
// mounts). Trusting a nil error there is a false accept, and failing on an error
// is a false refusal on a store that is not exposed at all; only the bits the
// filesystem reports back answer the question actually asked, and they answer it
// in both directions — a mount reporting 0600 despite an EPERM passes, one
// reporting 0644 is refused, correctly, because the nonce really is readable
// there. (On Windows, where os.Chmod only toggles the read-only bit, that same
// re-stat would refuse. Nothing in the repo targets Windows and the 0700
// literals in Open already commit this function to Unix mode semantics, so a
// build tag here would be speculative structure for a platform mago does not
// support.)
func protectStoreFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		// Error discarded on purpose: the re-stat below is the verdict.
		_ = chmodFile(path, perm&^0o077)
	}
	// Best effort, and only for sidecars already on disk: normally the migration
	// handle's close removed them and the live handle inherits the file's mode.
	// What keeps a loose pair alive across that close is a second CONNECTION to
	// the same inode — SQLite's unix VFS tracks the other connections and does
	// not unlink while one of them is open. In-process that is a second handle
	// on the same file (how the concurrent-holder tests reproduce it
	// hermetically); out of process it is a third-party C-SQLite client:
	// `sqlite3 $MAGO_DB` left open, a DB browser, python's sqlite3, a backup
	// script. It is NOT a second mago process — measured, that process's own
	// Close() unlinks the pair and the live handle recreates it at the tight
	// mode, with this loop present and with it removed alike. A sidecar that
	// cannot be tightened is not a refusal on its own — the file is the store's
	// identity, and the next open with no holder left recreates the pair from it.
	//
	// The names are built from the RESOLVED path (see above): SQLite names the
	// sidecars after the symlink's target, so concatenating onto the path as
	// given would stat two files that do not exist and skip the -wal the nonce
	// is in. The fallback keeps the pre-resolution behaviour if EvalSymlinks
	// ever fails here, which at this call site it cannot.
	sidecarPrefix := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		sidecarPrefix = resolved
	}
	for _, sidecar := range []string{sidecarPrefix + "-wal", sidecarPrefix + "-shm"} {
		sfi, err := os.Stat(sidecar)
		if err != nil {
			continue
		}
		if perm := sfi.Mode().Perm(); perm&0o077 != 0 {
			_ = chmodFile(sidecar, perm&^0o077)
		}
	}
	fi, err = os.Stat(path)
	if err != nil {
		return fmt.Errorf("re-stat %s: %w", path, err)
	}
	// The message has to stand on its own: Open does not know whether the path
	// came from MAGO_DB or from the default branch, so it names the absolute path
	// (unambiguous either way) instead of blaming the environment variable. %q
	// rather than %s, like the checkDBPath refusal this one models itself on: the
	// path is an operator-supplied value being written to a terminal, and
	// quoting it keeps a newline or an ANSI escape inside MAGO_DB from splitting
	// the log line or colouring the operator's screen.
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%w: %q is mode %04o and could not be tightened to %04o — another local user can read it, and it carries the dashboard nonce that authenticates the dashboard port-holder as well as the findings ledger. mago could not change the mode: most likely the file belongs to another user, or it sits on a filesystem that does not keep Unix modes. Either chmod it to 0600 as its owner, or point the store at a path you own (set MAGO_DB, or unset it for ~/.mago-mcp/store.db)",
			ErrUnprotectedStore, path, perm, perm&^0o077)
	}
	return nil
}

// dsn composes the DSN for one handle: the store's own parameters, plus
// extraPragmas applied after them (see Open for what each buys).
//
// Composed rather than concatenated, because a DSN is read by two parsers and
// the caller's path is the first thing in it. The driver splits at the FIRST '?'
// (conn.go:62), reads _txlock with url.Values.Get (sqlite.go:266, first-wins)
// and re-keys anything glued onto a path's own '?' — which is how a path ending
// in '?' turned our leading "_pragma" into "?_pragma" and dropped
// journal_mode(WAL) with no message at all. Composing means our parameters are
// the only ones after the '?', for every path and for every parameter added
// here in future; _pragma in particular is last-applied-wins (the driver sorts
// the values, busy_timeout first), so an injected busy_timeout would beat ours.
//
// NOT (&url.URL{Scheme: "file", Path: path}).String(): for a relative path that
// emits file://relative.db, where "relative.db" reads as a URI authority and the
// driver refuses it with "invalid uri authority". EscapedPath escapes the
// filename alone, so both parsers see the name the caller gave.
func dsn(path string, extraPragmas ...string) string {
	q := make(url.Values)
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	for _, p := range extraPragmas {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

// Open opens (creating if needed) the SQLite database at path and applies any
// pending migrations. An empty path defaults to ~/.mago-mcp/store.db. Returns
// ErrBadDBPath for a path that is not a filesystem path.
func Open(path string) (*Store, error) {
	return open(path)
}

// OpenForTest is Open for a TEST FIXTURE: identical in every respect except
// that both handles run with synchronous(OFF), so commits stop fsyncing. A
// fresh store applies every migration, and at SQLite's default
// synchronous=FULL those commits are ~40ms of a ~64ms open (measured, task
// 149) — durability bought for a database the test's temp dir deletes moments
// later. The pragma rides the same composed DSN as everything else, so a
// DSN-shaped path is refused here exactly as in Open, and production
// durability lives in Open alone: dsn_test.go pins its DSNs verbatim, and
// TestOpenSynchronousStaysFull pins the effect.
func OpenForTest(path string) (*Store, error) {
	return open(path, "synchronous(OFF)")
}

// open is the shared body of Open and OpenForTest. extraPragmas land after
// each handle's own foreign_keys(...) in the composed DSN (see dsn), so the
// migration handle and the live handle both carry them.
func open(path string, extraPragmas ...string) (*Store, error) {
	// Before the default branch, and before anything touches the filesystem:
	// only the CALLER's value is ambiguous (a $HOME that happens to contain '?'
	// must not make the server unstartable), and a refusal must not leave a
	// half-created database behind at a path nobody named.
	if err := checkDBPath(path); err != nil {
		return nil, err
	}
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("locate home dir: %w", err)
		}
		dir := filepath.Join(home, ".mago-mcp")
		// 0700: the store carries the dashboard nonce (migration 0014) that
		// authenticates the local dashboard port-holder — a different local
		// user must not be able to read it and impersonate the dashboard.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create %s: %w", dir, err)
		}
		// MkdirAll only sets the mode on dirs it CREATES; chmod so an existing
		// dir from an older 0755 install is tightened on upgrade too.
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("chmod %s: %w", dir, err)
		}
		path = filepath.Join(dir, "store.db")
	}
	// After the branch, not before: Clean("") == ".", so an empty path has to
	// have been defaulted first. It normalizes the one form that is legal on
	// disk but not in a URI — "//tmp/x.db", whose leading "//" the driver reads
	// as an authority ("invalid uri authority: tmp").
	//
	// Checked again afterwards, because normalizing can turn a path that is not
	// one of the refused forms INTO one: "./:memory:", "x/../:memory:" and
	// ":memory:/" all clean to exactly ":memory:", which the check above (an
	// exact match, since that is the only form SQLite reads as in-memory) lets
	// through. Only the file: prefix and :memory: are reachable this way —
	// Clean never introduces a '?' or a '#'. The message names BOTH values: the
	// caller's, so the operator recognizes what they set in MAGO_DB, and the
	// normalized one, which is what the refusal is actually about. The guard is
	// not an optimization: if Clean changed nothing, the check above already
	// inspected this exact string.
	given := path
	path = filepath.Clean(path)
	if path != given {
		if err := checkDBPath(path); err != nil {
			return nil, fmt.Errorf("%w (%q normalizes to %q)", err, given, path)
		}
	}

	// DSN pragmas apply to every connection the pool opens:
	//   journal_mode(WAL) — readers don't block the writer (persisted in the file)
	//   busy_timeout(5000) — wait up to 5s for a lock instead of erroring instantly
	//
	// _txlock=immediate is what makes that busy_timeout mean anything for a
	// writer: it makes the driver emit BEGIN IMMEDIATE, taking the write lock up
	// front. Every writer in this package reads before it writes, and a DEFERRED
	// transaction that has already read holds a WAL snapshot — when it then asks
	// to write, SQLite refuses the snapshot upgrade WITHOUT invoking the busy
	// handler (in the retry loop the handler is the third conjunct of a
	// short-circuiting condition whose second, inTransaction == TRANS_NONE, is
	// already false after the first SELECT). So the timeout was never consulted
	// and the write was dropped in tens of microseconds: 60 of 90
	// barrier-synchronised writes lost. Locking at BEGIN keeps inTransaction ==
	// TRANS_NONE, the handler is reached, and a contending writer queues instead.
	//
	// What it reaches: every transaction the DRIVER begins, db.Begin() in
	// migrate() below included. What it does NOT reach: a hand-written `BEGIN`
	// issued through ExecContext, since the driver rewrites only the BEGIN it
	// emits itself — such a writer would silently keep the defect — and no
	// autocommit statement, which already gets its own implicit immediate
	// transaction and so already reaches the handler.
	//
	// The cost is paid at the read sites, not here: the driver skips the
	// IMMEDIATE keyword only for sql.TxOptions{ReadOnly: true}, so a read-only
	// transaction that does not declare itself would hold the write lock for its
	// whole duration and starve the dashboard's 2s poll. The eight read-only
	// sites declare it; TestReadPathDoesNotRegress is the guard.
	//
	// None of that survives being appended to a path the caller chose, which is
	// why the DSN is COMPOSED (dsn above) rather than concatenated: the path goes
	// in as an escaped filename, our parameters are the only ones in the query
	// string, and a path that could not be served as a filename at all was
	// already refused above.

	// Migrations run on their own handle with foreign_keys OFF — SQLite's
	// procedure for table rebuilds, where DROP TABLE on the old copy would
	// otherwise trip the references pointing at it. (The pragma can't just be
	// flipped inside migrate: it is a no-op within a transaction.) The handle
	// is closed before the real one opens, so no connection with enforcement
	// off outlives the migrations; foreign_key_check inside each migration's
	// transaction backstops what enforcement would have caught.
	mdb, err := sql.Open("sqlite", dsn(path, append([]string{"foreign_keys(OFF)"}, extraPragmas...)...))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if err := (&Store{db: mdb}).migrate(); err != nil {
		mdb.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := mdb.Close(); err != nil {
		return nil, fmt.Errorf("close migration handle: %w", err)
	}

	// Here and nowhere else: the migration handle's close has just deleted the
	// -wal and -shm, and the live handle below will recreate them at whatever mode
	// the file has when it does. See protectStoreFile for why neither side of this
	// line works, and why a refusal is the right answer when it cannot be done.
	if err := protectStoreFile(path); err != nil {
		return nil, err
	}

	// foreign_keys(ON) — enforce FK constraints (off by default in SQLite).
	db, err := sql.Open("sqlite", dsn(path, append([]string{"foreign_keys(ON)"}, extraPragmas...)...))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("ping %s: %w", path, err)
	}
	return &Store{db: db}, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// failNextReadBack is a package-level fault seam: nil in production, so the
// readBackFault check below is a no-op. A test sets it to force the NEXT
// in-transaction read-back to fail exactly once. That window — write committed,
// read-back failed — is otherwise unreachable from a hermetic `go test`: WAL
// readers do not block on writers (measured, task 94: a read under a held write
// lock completes in ~42µs), so ordinary contention never provokes it. Same
// precedent as chmodFile above: an indirection tests can stub instead of
// invoking the real thing. Each folded read-back calls readBackFault first and,
// when it returns non-nil, returns that error INSIDE the transaction, so the
// deferred Rollback undoes the write — which is the whole property this seam
// exists to pin: a failed read-back must never leave a durable-but-unreported
// write.
var failNextReadBack error

// readBackFault returns the injected read-back error once and clears the seam,
// so a retry succeeds (fail-once). In production failNextReadBack is nil and
// this always returns nil.
func readBackFault() error {
	if failNextReadBack != nil {
		err := failNextReadBack
		failNextReadBack = nil
		return err
	}
	return nil
}

// CreateTask inserts a new task (status 'pending') and returns the full row,
// including the DB-assigned id and timestamps. brief is the initial ask or
// ticket text the coverage checker later reviews against; "" if none given.
// name is the optional explicit obvious name — normalized through DeriveName
// so whatever was passed lands slug-safe; "" stores empty and readers derive
// from the subject instead. repo is the task's target repo path stored in
// repo_path (task 113) — the caller validates/canonicalises it; "" means none.
// riskClass is the optional risk class (task 145) — "" means unset, which is what
// every task carried before migration 0028 and what gates nothing; the caller
// validates it against ValidRiskClasses, and the column CHECK is the backstop.
//
// The INSERT and the read-back of the new row share ONE transaction, so a
// read-back failure rolls the INSERT back rather than leaving a durable task
// the caller is told did not land. Without that, a retry after a failed
// read-back would insert a SECOND row (tasks has no uniqueness on subject).
func (s *Store) CreateTask(ctx context.Context, subject, brief, name, repo, riskClass string) (Task, error) {
	// base is the effective derived name this task would carry: from the
	// explicit name when one was passed, else from the subject. An explicit
	// name is STORED (storeName = base); an auto-named task stores '' and
	// derives at read — unless it collides below, where the suffix must persist.
	explicit := name != ""
	base := DeriveName(subject)
	if explicit {
		base = DeriveName(name)
	}
	storeName := ""
	if explicit {
		storeName = base
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	// Collision pass: enumerate existing EFFECTIVE names — the same rule
	// DisplayName applies at read (stored name when set, else the
	// subject-derived slug), so the taken-set never drifts from what readers
	// show — and, if base is already taken, disambiguate with a numeric suffix
	// that is then stored. This runs in-tx BEFORE the INSERT, and BEGIN
	// IMMEDIATE (_txlock=immediate) holds the write lock across the
	// enumerate→insert window, so two concurrent creates cannot both claim the
	// same suffix (no TOCTOU). Existing rows are only READ, never rewritten.
	taken, err := takenNames(ctx, tx)
	if err != nil {
		return Task{}, err
	}
	if taken[base] {
		storeName = disambiguate(base, taken)
	}

	// repo_path carries the task's TARGET repo from creation, so a still-pending
	// task shows its project on /tasks instead of "unassigned" (task 113). It is
	// the SAME column task_start later writes with the lane's repo — a pending
	// task's target IS its future lane repo — so nothing new has to be read: the
	// dashboard's projectLabel and finding_list's cross-task scope already key on
	// it. Empty ('') stays the "unknown repo" value it was before this feature.
	//
	// risk_class rides the same INSERT (task 145). Naming the column here rather
	// than letting it default is what makes a classification survive the create;
	// '' is the column's own default, so an unclassed create writes exactly the
	// value the migration would have given it.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO tasks (subject, brief, name, repo_path, risk_class) VALUES (?, ?, ?, ?, ?)`,
		subject, brief, storeName, repo, riskClass)
	if err != nil {
		return Task{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Task{}, err
	}
	if err := readBackFault(); err != nil {
		return Task{}, err
	}
	t, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id))
	if err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return t, nil
}

// takenNames returns the set of EFFECTIVE names already in use, computed the
// same way DisplayName renders one: the stored name when non-empty, else the
// subject-derived slug. DeriveName is not SQL-expressible, so the auto-named
// (empty-name) rows cannot be filtered in SQL — a full scan plus a DeriveName
// per unnamed row is unavoidable, but task creation is a rare human event and n
// is small, so the O(n) cost is fine. Runs on the caller's tx so the read sits
// inside CreateTask's write-locked window.
func takenNames(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name, subject FROM tasks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	taken := make(map[string]bool)
	for rows.Next() {
		var name, subject string
		if err := rows.Scan(&name, &subject); err != nil {
			return nil, err
		}
		effective := name
		if effective == "" {
			effective = DeriveName(subject)
		}
		taken[effective] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return taken, nil
}

// disambiguate returns a unique name derived from base by appending a numeric
// suffix (-2, -3, …), trimming base via truncateSlug so the assembled name
// stays within the 25-char budget, and checking the FULL candidate against
// taken (incrementing until free). Called only when taken[base] already holds,
// so the counter starts at 2 — the un-suffixed base belongs to the first task.
func disambiguate(base string, taken map[string]bool) string {
	for n := 2; ; n++ {
		suffix := "-" + strconv.Itoa(n)
		candidate := base
		if len(base)+len(suffix) > 25 {
			candidate = truncateSlug(base, 25-len(suffix))
		}
		candidate += suffix
		if !taken[candidate] {
			return candidate
		}
	}
}

// GetTask returns one task by id, or ErrNotFound if there is no such task.
func (s *Store) GetTask(ctx context.Context, id int64) (Task, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

// ListTasks returns all tasks ordered by id. If status is non-empty, only tasks
// with that status are returned.
func (s *Store) ListTasks(ctx context.Context, status string) ([]Task, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks`
	var args []any
	if status != "" {
		query += ` WHERE status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY id`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tasks := []Task{} // non-nil so it serializes as [] not null when empty
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// TaskFilter bounds a task_list read (task 157). Zero value reads every task,
// unbounded. ONE enumerable axis — status — unlike FindingFilter's multi-axis
// apparatus: task_list has no repo scope and no required flag, and its own
// order (ORDER BY id, already a total order on the primary key) needs only a
// single-column keyset cursor, simpler than finding_list's composite
// (task_id, id) anchor.
type TaskFilter struct {
	Status string
	// AfterID is the keyset cursor: the id of the LAST row of the previous
	// page. A forward anchor in id order — the read resumes after that row.
	// 0 means "no cursor" (ids start at 1, AUTOINCREMENT).
	AfterID int64
	// Limit is the row cap (0 = none).
	Limit int
}

// where builds the filter's WHERE clause and its arguments, shared by the
// verbatim reader and its COUNT — the same discipline FindingFilter.where()
// follows (findings.go), so a lean read and its total never disagree about
// which rows match.
func (f TaskFilter) where() (string, []any) {
	clauses := []string{}
	args := []any{}
	if f.Status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, f.Status)
	}
	if f.AfterID > 0 {
		clauses = append(clauses, "id > ?")
		args = append(args, f.AfterID)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// limitClause is the row cap, appended after the order so the rows dropped
// are the tail of a stated order rather than an arbitrary sample.
func (f TaskFilter) limitClause() (string, []any) {
	if f.Limit <= 0 {
		return "", nil
	}
	return ` LIMIT ?`, []any{f.Limit}
}

// ListTasksFiltered returns the tasks matching f in id order, plus the TOTAL
// number that matched (AFTER the cursor, if one is set) — mirroring
// ListFindings' one-transaction total+rows pattern (findings.go), so the
// count and the rows are one observation and `total > count` stays the exact
// "more remains" signal on every page, not just the first.
func (s *Store) ListTasksFiltered(ctx context.Context, f TaskFilter) ([]Task, int, error) {
	// ReadOnly for the same reason ListFindings uses it: this stays DEFERRED
	// under the DSN's _txlock=immediate, so a read never takes the write lock.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	where, args := f.where()
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit, limitArgs := f.limitClause()
	rows, err := tx.QueryContext(ctx,
		`SELECT `+taskColumns+` FROM tasks`+where+` ORDER BY id`+limit, append(args, limitArgs...)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	tasks := []Task{} // non-nil so it serializes as [] not null when empty
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, 0, err
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return tasks, total, nil
}

// CountTasks is the unfiltered task count — every row regardless of status.
// It is what tells "the store is truly empty" apart from "no task matches
// this filter", mirroring TasksInRepo's own "asked only when needed" pattern
// (findings.go): task_list calls this ONLY when a status filter's total is
// zero, so the answering path pays for it never in the common case.
func (s *Store) CountTasks(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&n)
	return n, err
}

// UpdateTask changes the subject, status, target repo and/or risk class of a
// task and bumps updated_at. A nil pointer means "leave this field unchanged".
// repo sets the repo_path column (task 113) — the same column task_start writes
// — so an existing pending task can be tagged with its project; the caller
// validates and canonicalises it. Returns ErrNotFound if no task has the given
// id. Callers should validate status (IsValidStatus) first; the DB CHECK
// constraint is the backstop.
//
// riskClass is a POINTER for the same tri-state reason subject and status are,
// and it uses all three states: nil leaves the class alone, a pointer to a named
// class sets it, and a pointer to "" CLEARS it. The clear is load-bearing — it is
// the escape hatch the matrix gate's refusal points at, and mago has no human
// channel, so a mis-classified task must never be a dead end. Validated by the
// caller against ValidRiskClasses (which excludes ""), with the column CHECK
// (which admits it) as the backstop.
func (s *Store) UpdateTask(ctx context.Context, id int64, subject, status, repo, riskClass *string) (Task, error) {
	// Column names are hard-coded (never user input); values are parameterized.
	sets := []string{}
	var args []any
	if subject != nil {
		sets = append(sets, "subject = ?")
		args = append(args, *subject)
	}
	if status != nil {
		sets = append(sets, "status = ?")
		args = append(args, *status)
	}
	if repo != nil {
		sets = append(sets, "repo_path = ?")
		args = append(args, *repo)
	}
	if riskClass != nil {
		sets = append(sets, "risk_class = ?")
		args = append(args, *riskClass)
	}
	sets = append(sets, "updated_at = datetime('now')")

	args = append(args, id)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	res, err := tx.ExecContext(ctx,
		`UPDATE tasks SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return Task{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Task{}, err
	}
	if n == 0 {
		return Task{}, ErrNotFound
	}
	if err := readBackFault(); err != nil {
		return Task{}, err
	}
	t, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id))
	if err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return t, nil
}

// ErrUnsafeBranch is returned by StartLane for a branch that is not ref-safe.
// The composed worktree_add_command interpolates the branch unquoted (it is
// ref-safe by construction today — DeriveName output behind a numeric id) —
// this write-side guard keeps that true against any future name writer or
// out-of-band edit, refusing instead of quoting around a hostile value.
var ErrUnsafeBranch = errors.New("branch is not ref-safe")

// safeBranch matches the branch alphabet StartLane accepts — the same set
// the tools layer enforces for caller-supplied refs (safeRef in lane.go).
// The first char must be alphanumeric: a leading '-' would read as a git
// flag at the unquoted -b position in worktreeAddCommand (e.g. `--force`,
// a silent ref-reset primitive), so it is refused, not stored.
var safeBranch = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// StartLane records a task's lane (repo + branch + worktree path) and flips it to
// 'in_progress'. Returns ErrNotFound if no task has the given id, and
// ErrUnsafeBranch for a branch outside the ref-safe alphabet. The caller is
// responsible for not clobbering an already-open lane (task_start checks first).
//
// repo is the repository the lane is cut in — the key a findings list scopes by
// ("what is still outstanding on THIS repo?", across tasks). It is stored HERE,
// where task_start already has it, precisely so nothing has to derive it back out
// of worktree_path later: that would be a second, inverted copy of the worktree
// composition rule in tools/lane.go. Empty is legal and means unknown.
func (s *Store) StartLane(ctx context.Context, id int64, branch, worktree, repo string) (Task, error) {
	if !safeBranch.MatchString(branch) {
		return Task{}, fmt.Errorf("%w: %q", ErrUnsafeBranch, branch)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	// Closed-task gate (task 154): StartLane was the one writer to the tasks
	// table with no completed/abandoned guard — AdvanceStage, reviewOpenTask,
	// OpenDispatch and AmendBrief all refuse ErrTaskClosed first. Same idiom
	// as AdvanceStage above: SELECT status, then gate, before the write.
	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	if status == "completed" || status == "abandoned" {
		return Task{}, ErrTaskClosed
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE tasks SET branch = ?, worktree_path = ?, repo_path = ?, status = 'in_progress', updated_at = datetime('now') WHERE id = ?`,
		branch, worktree, repo, id); err != nil {
		return Task{}, err
	}
	if err := readBackFault(); err != nil {
		return Task{}, err
	}
	t, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id))
	if err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return t, nil
}

// StageEvent is one row of the stage_log audit trail. ID is the row id — the
// value StageHead reports for the newest row, returned so a reader can VERIFY
// the head instead of inferring it: task_advance moves the head before any
// evidence row references it, so "the largest stage_log_id I can see" is wrong
// in exactly the window the drift gate guards. Nothing here is ever superseded
// — the stage log IS the head — so it carries no freshness flag.
type StageEvent struct {
	ID        int64  `json:"id"`
	FromStage string `json:"from_stage"`
	ToStage   string `json:"to_stage"`
	Evidence  string `json:"evidence"`
	CreatedAt string `json:"created_at"`
}

// AdvanceStage moves a task to its next TDD stage and records the evidence in
// stage_log, both in one transaction. It refuses a task with no open lane
// (ErrNoLane), a closed task (ErrTaskClosed), any move that skips the
// plan→design→red→green(→red) order (ErrIllegalTransition), and a design advance
// whose evidence owes a matrix section and has none (ErrNoMatrix). Callers
// validate the stage NAME (IsValidStage); this enforces the ORDER.
func (s *Store) AdvanceStage(ctx context.Context, id int64, to, evidence string) (Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	// risk_class rides this same SELECT rather than a second read (task 145), so
	// the gate below decides on the class as it stood at the instant the head and
	// the stage were read — a concurrent task_update cannot land between them.
	var status, cur, worktree, riskClass string
	err = tx.QueryRowContext(ctx, `SELECT status, stage, worktree_path, risk_class FROM tasks WHERE id = ?`, id).
		Scan(&status, &cur, &worktree, &riskClass)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	if status == "completed" || status == "abandoned" {
		return Task{}, ErrTaskClosed
	}
	// The lane gate: stage moves happen in a worktree, and task_start (which
	// records it) is what hands out the dashboard link — the enforced first
	// step. The 0007 trigger backstops this at the write itself.
	if worktree == "" {
		return Task{}, ErrNoLane
	}
	if stageAfter[cur] != to {
		return Task{}, fmt.Errorf("%w: %s -> %s", ErrIllegalTransition, cur, to)
	}

	// The matrix gate (task 145): a concurrent- or destructive-classed task owes a
	// state/interleaving-matrix SECTION in its design evidence. Task 139 shipped a
	// design with no matrix (stage_log 523) and then spent rounds 2-5 on cells of
	// the one matrix nobody had enumerated — every post-round-1 defect (findings
	// 221-224) a missed cell, and when round 5's validity seat finally walked the
	// whole thing every cell checked out immediately.
	//
	// Presence only, never content: the server records and gates on SHAPE, and
	// enumerating the cells is the lead's job. See HasMatrixSection for the THREE
	// accepted shapes (ATX heading / "LABEL: content" / bare ALL-CAPS label), each
	// gated by a structural marker rather than a length bound, and for what the
	// recognizer still tolerates.
	//
	// AFTER the transition check, so a stage skip is still reported as a stage
	// skip rather than sending the caller to fix the wrong thing. `to == "design"`
	// is load-bearing and not decoration: a classed task's design→red, red→green
	// and green→red advances carry TEST OUTPUT, which has no matrix in it and needs
	// none — a gate that ignored `to` would deadlock every classed task at its
	// second advance. Since to == "design" is reachable only from cur == "plan"
	// (stageAfter), this and the pre-mortem gate below can never both fire.
	//
	// The class is re-read on every advance (above), never remembered from create,
	// which is what makes the refusal's escape hatch real: task_update to 'pure'
	// or to '' clears the obligation, and a task classified AFTER its design
	// advance is not retroactively refused anything — the gate keys on the ADVANCE,
	// not on a stored debt.
	//
	// No trigger backstops this one. SQLite has no regex, so a trigger could only
	// encode a strictly weaker mention-test, and a DB predicate weaker than the Go
	// one is the divergence 0026's comment names as its own defect class.
	// ErrIllegalTransition, four lines up, is the precedent for a Go-only gate.
	if to == "design" && RequiresMatrix(riskClass) && !HasMatrixSection(evidence) {
		return Task{}, fmt.Errorf("%w (risk_class %q)", ErrNoMatrix, riskClass)
	}

	// The pre-mortem gate (task 142): a green→red loop-back that implements a fix
	// the review just asked for needs someone to have attacked the PROPOSED fix
	// first — as a sketch, before the code exists. Task 139's round-3 and round-4
	// defects were each a control-flow consequence of the preceding round's
	// blessed fix, visible in a ten-line sketch and found only after a full
	// four-seat round had been spent on the implementation.
	//
	// Armed by reviseCurrent — the newest decision is a 'revise' still at the
	// current head — so it never fires on an ordinary second TDD cycle, a
	// drift-fix cycle, or after a ship. cur == "green" is redundant with
	// stageAfter above and stated anyway, so the Go predicate reads
	// character-for-character like the tasks_red_needs_premortem trigger that
	// backstops it.
	//
	// It fires once per REVISE, not once per head: a revise close writes no
	// stage_log row, so two consecutive revises share a head and each still owes
	// its own pre-mortem. That is what the round key in premortemAtHead is for,
	// and getting it wrong is what round 1 of this task shipped.
	if to == "red" && cur == "green" {
		pending, err := reviseCurrent(ctx, tx, id)
		if err != nil {
			return Task{}, err
		}
		if pending {
			head, err := stageHead(ctx, tx, id)
			if err != nil {
				return Task{}, err
			}
			// One derivation of the round, shared with RecordPremortem, so the
			// write and the gate can never disagree about which round is pending.
			round, err := currentRound(ctx, tx, id)
			if err != nil {
				return Task{}, err
			}
			attacked, err := premortemAtHead(ctx, tx, id, head, round)
			if err != nil {
				return Task{}, err
			}
			if !attacked {
				return Task{}, ErrNoPremortem
			}
		}
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE tasks SET stage = ?, updated_at = datetime('now') WHERE id = ?`, to, id); err != nil {
		return Task{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (?, ?, ?, ?)`,
		id, cur, to, evidence); err != nil {
		return Task{}, err
	}
	// Read the row back inside the transaction, BEFORE the commit — so a
	// read-back failure rolls the advance back instead of returning an error
	// for a stage move that already committed.
	if err := readBackFault(); err != nil {
		return Task{}, err
	}
	t, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id))
	if err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return t, nil
}

// StageLog returns a task's stage transitions in the order they happened.
func (s *Store) StageLog(ctx context.Context, id int64) ([]StageEvent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, from_stage, to_stage, evidence, created_at FROM stage_log WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := []StageEvent{}
	for rows.Next() {
		var e StageEvent
		if err := rows.Scan(&e.ID, &e.FromStage, &e.ToStage, &e.Evidence, &e.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// ListLanes returns every task with an open lane (a worktree path) that is
// still being worked (in_progress), ordered by id. Completing or abandoning a
// task therefore clears it from the dashboard even before any lane teardown.
func (s *Store) ListLanes(ctx context.Context) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+taskColumns+` FROM tasks WHERE worktree_path <> '' AND status = 'in_progress' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	lanes := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		lanes = append(lanes, t)
	}
	return lanes, rows.Err()
}

// ErrStoreVersionAhead is returned by migrate (and so by Open) when
// schema_migrations contains one or more versions this binary does not
// embed — a store a NEWER binary already migrated, opened by an OLDER one.
// Without this check, migrate() only ever asks "have I applied what I
// embed": it walks its own compiled-in files set and checks each one
// individually, so it never notices an extra row outside that set and falls
// through with a nil error, opening a live handle against a schema it may
// not fully model. Task 152 / findings 73 (task 114) and 248 (task 142).
var ErrStoreVersionAhead = errors.New("store contains migrations this binary does not recognize")

// StoreVersionAheadError carries the offending versions out past
// ErrStoreVersionAhead so the caller can name them in the refusal. It
// satisfies errors.Is(err, ErrStoreVersionAhead), on the same precedent as
// ReroundCapError above.
type StoreVersionAheadError struct {
	Unknown  []string // versions present in schema_migrations but not in this binary's embedded set, sorted
	MaxKnown string   // this binary's newest embedded migration filename ("" if it embeds none)
}

func (e *StoreVersionAheadError) Error() string {
	return fmt.Sprintf("store contains %d migration(s) this binary does not recognize (%q); this binary's newest known migration is %s — rebuild this binary against the current source",
		len(e.Unknown), strings.Join(e.Unknown, ", "), e.MaxKnown)
}

func (e *StoreVersionAheadError) Is(target error) bool { return target == ErrStoreVersionAhead }

// beginRetryBudget bounds how long beginRetrying will retry a Begin() call
// against SQLITE_BUSY from a peer's own concurrent activity.
//
// This exists because of a WAL-conversion race at connection-open, not
// because busy_timeout(5000) (see dsn) is unset: converting a non-WAL file to
// WAL mode requires SQLite to take an exclusive lock, and two connections
// racing that one-time conversion at a store's first-ever Open() can hand the
// losing side an immediate SQLITE_BUSY that the busy handler is never
// consulted for (the handler only runs once a connection is already past this
// conversion). This is specific to a store's first Open() against a fresh
// file, not a general property of BEGIN IMMEDIATE.
//
// Measured empirically (an isolated two-goroutine repro racing bare
// db.Begin() calls against a fresh SQLite file, modernc.org/sqlite v1.54.0,
// this DSN's exact pragmas, 100 trials): roughly 1-3% of races return an
// immediate (sub-millisecond) SQLITE_BUSY from Begin() itself — confirmed
// against TestMigrateConcurrentOpenAppliesExactlyOnce, which hit exactly this
// failure at a similar rate before beginRetrying existed. The fix applied
// here is the one SQLite's own documentation recommends for busy handling in
// general: retry the Begin() call at the application level. The budget (5s)
// is a backstop, not a tight bound on beginRetrying's own worst case: the
// deadline check only runs AFTER a failed Begin() call returns, and that call
// can itself block for the full busy_timeout(5000) before returning
// SQLITE_BUSY — so the real worst case observed by a caller is closer to ~2x
// this budget (~10s), not exactly this budget. In practice the peer holds the
// write lock only for one migration file's few DDL statements, so a retry
// succeeds within microseconds.
const beginRetryBudget = 5 * time.Second

// Task 152 round 2's test-only synchronization seams. Both are nil in
// production, so every call below is a no-op nil check — same shape as
// failNextReadBack above (store.go:604-616): an indirection a test can stub
// instead of trying to provoke the real timing, which is otherwise
// unreachable deterministically from a hermetic `go test`.
//
//   - migrateAfterBootstrapHook fires once per migrate() call, right after
//     the bootstrap section finishes (its transaction committed, or —
//     post-fix — skipped) and before migrate() does anything else. A test
//     that wants to land a peer's write exactly between the bootstrap and
//     whatever comes next (the version-ceiling check, in either its round-1
//     unlocked position or its round-2 locked one) blocks migrate() here
//     until it has taken the write lock itself and made its own uncommitted
//     write — see migrate_version_ceiling_test.go's
//     TestMigrateVersionCeilingWaitsForConcurrentPeer for why a naive
//     "hold a lock, sleep, release" design is NOT sufficient here (round 1's
//     OWN separate bug, the bootstrap's unconditional lock, would otherwise
//     silently mask the very TOCTOU this hook exists to let a test pin).
//   - migrateBootstrapLockHook fires once each time migrate() is ABOUT to
//     attempt the write lock for its bootstrap step — only when the
//     lock-free existence pre-check finds schema_migrations missing; see
//     migrate_bootstrap_lock_test.go for why a test cannot tell "took 1
//     lock" apart from "took 2 sequential locks against the same single peer
//     release" by wall-clock alone, which is what makes a direct call-count
//     seam necessary rather than a timing measurement.
var migrateAfterBootstrapHook func()
var migrateBootstrapLockHook func()

// Task 152 round 3's test-only injection seams, added alongside the two
// above (same file, same nil-in-production shape, same additive-overlay
// discipline as failNextReadBack/readBackFault above: a hook can only ever
// replace a nil result with a synthetic failure, never suppress or downgrade
// a genuine production error into success).
//
//   - migrateBootstrapPrecheckErrorHook overlays a synthetic error on top of
//     the bootstrap existence pre-check's REAL result (see its call site
//     below): `err := s.db.QueryRow(...).Scan(&bootstrapped); if hook != nil
//     { if injected := hook(); injected != nil { err = injected } }`. A test
//     sets it to a *codedError (contended_test.go's reusable stand-in) so the
//     injected error routes through the real IsContended for genuine
//     classification, deterministically pinning the pre-check's contended
//     vs. non-contended handling instead of racing a real cross-process
//     WAL-conversion race for it (see beginRetryBudget's doc comment for
//     that race). Nil in production.
//   - migrateEarlyCeilingErrorHook is the same shape, wired into design fix
//     B's early, unlocked, side-effect-free version-ceiling check (see that
//     check, right after the bootstrap section, for its call site): an
//     additive overlay on that check's real read, so a test can inject a
//     synthetic failure — contended or not — without suppressing a genuine
//     one. See migrate_version_ceiling_test.go's TestMigrateEarlyCeilingHook*
//     tests.
var migrateBootstrapPrecheckErrorHook func() error
var migrateEarlyCeilingErrorHook func() error

// beginRetrying is db.Begin(), retried while the immediate SQLITE_BUSY from a
// peer's own concurrent BEGIN IMMEDIATE persists (see beginRetryBudget). Any
// other error, or SQLITE_BUSY past the budget, returns immediately.
func beginRetrying(db *sql.DB) (*sql.Tx, error) {
	deadline := time.Now().Add(beginRetryBudget)
	for attempt := 0; ; attempt++ {
		tx, err := db.Begin()
		if err == nil {
			return tx, nil
		}
		if !IsContended(err) || time.Now().After(deadline) {
			return nil, err
		}
		backoff := time.Duration(attempt+1) * 2 * time.Millisecond
		if backoff > 50*time.Millisecond {
			backoff = 50 * time.Millisecond
		}
		time.Sleep(backoff)
	}
}

// migrate applies every migration file not yet recorded in schema_migrations,
// in filename order, each in its own transaction. Idempotent: already-applied
// files are skipped, so it's safe to run on every startup.
func (s *Store) migrate() error {
	// Bootstrap: create schema_migrations if it doesn't exist yet. A cheap,
	// non-transactional, lock-free existence check runs first, on the pool
	// (s.db), not a tx — table existence is monotonic (false→true, never
	// reverses), so a lock-free "true" reading is always safe to trust,
	// exactly like the per-file applied pre-check below. Only when the table
	// is actually missing does this take the write lock at all: CREATE TABLE
	// IF NOT EXISTS is a guaranteed no-op on an already-current store, and
	// taking the write lock for a guaranteed no-op only needlessly contends
	// against a concurrent peer's own migrate().
	var bootstrapped bool
	err := s.db.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations')`,
	).Scan(&bootstrapped)
	// Task 152 round 3, additive overlay only (see migrateBootstrapPrecheckErrorHook's
	// doc comment above): a test can inject a synthetic failure on top of this
	// read's real result, but never suppress a genuine one.
	if migrateBootstrapPrecheckErrorHook != nil {
		if injected := migrateBootstrapPrecheckErrorHook(); injected != nil {
			err = injected
		}
	}
	if err != nil {
		// Fix A (design task 152 round 3, closing Regression A / finding
		// 302): a CONTENDED error here means "couldn't tell", not "broken" —
		// this lock-free pre-check is migrate()'s first DB operation on a
		// store's first-ever Open(), exposed to the real WAL-conversion race
		// beginRetryBudget's doc comment describes. Fall through with
		// bootstrapped left at its already-false zero value (Scan never wrote
		// to it when this read failed) to the beginRetrying-guarded CREATE
		// TABLE IF NOT EXISTS below, which is safe either way since that
		// statement is idempotent. Any OTHER (non-contention) error still
		// fails hard, exactly as before this fix.
		if !IsContended(err) {
			return fmt.Errorf("check schema_migrations exists: %w", err)
		}
	}
	if !bootstrapped {
		// Explicit tx.Begin()/Commit rather than a bare s.db.Exec: db.Begin()
		// always issues BEGIN IMMEDIATE (dsn's _txlock=immediate), taking the
		// write lock up front. beginRetrying (not a bare s.db.Begin()) is what
		// actually makes this reliable under a concurrent peer — see
		// beginRetryBudget for why busy_timeout(5000) alone does not cover
		// this specific race. This is the very first lock attempt of a
		// store's first-ever Open(), so it is what a peer's own concurrent
		// first-ever migrate() contends against first.
		if migrateBootstrapLockHook != nil {
			migrateBootstrapLockHook()
		}
		createTx, err := beginRetrying(s.db)
		if err != nil {
			return fmt.Errorf("begin create schema_migrations: %w", err)
		}
		if _, err := createTx.Exec(`
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version    TEXT PRIMARY KEY,
				applied_at TEXT NOT NULL DEFAULT (datetime('now'))
			)`); err != nil {
			createTx.Rollback()
			return fmt.Errorf("create schema_migrations: %w", err)
		}
		if err := createTx.Commit(); err != nil {
			return fmt.Errorf("commit create schema_migrations: %w", err)
		}
	}
	if migrateAfterBootstrapHook != nil {
		migrateAfterBootstrapHook()
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read migrations dir: %w", err)
	}

	// Collect and sort by filename so 0001, 0002, ... apply in order.
	var files []string
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".sql" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	// known backs both version ceiling checks below (this early one, and the
	// unconditional late one after the per-file loop) — derived from the same
	// files list above (one fs.ReadDir call, one filter, one loop), never a
	// second independent scan of the embedded FS.
	known := make(map[string]bool, len(files))
	for _, name := range files {
		known[name] = true
	}

	// Early version ceiling check (design fix B, task 152 round 3, closing
	// Regression B / finding 303): unlocked, side-effect-free, and run here —
	// after the bootstrap section but BEFORE the per-file loop applies
	// anything — so a store that is simultaneously behind (missing an
	// embedded migration) and ahead (carrying a version this binary does not
	// recognize) is refused before the loop below commits the pending apply.
	// Round 2 regressed this: its only ceiling check ran after the loop, so
	// the loop's apply already landed by the time the refusal fired.
	//
	// Deliberately NOT authoritative — a bare s.db.Query, no transaction, so
	// it can race ahead of an in-flight peer's commit the same way the
	// pre-round-2 ceiling check could. That's fine: this check only ever
	// refuses early (a positive "unknown version" reading is real, since a
	// row cannot un-commit itself), it never certifies the store as safe. The
	// late, beginRetrying-guarded check after the per-file loop stays the
	// unconditional, authoritative backstop (fix C, unchanged) and will
	// re-verify regardless of what this one saw.
	//
	// One consequence of that worth stating plainly: in the rare case this
	// read itself is contended, the per-file loop below may still commit
	// migrations this binary already trusts before the late check's refusal
	// eventually fires — bounded (only already-trusted migrations can land,
	// never an unknown one slipping through unrefused) and near-unreachable
	// in practice (this read runs after the bootstrap section's own write has
	// already settled the store's WAL state), but real; see the punt branch
	// below and its own test.
	earlyRows, earlyErr := s.db.Query(`SELECT version FROM schema_migrations`)
	// Additive overlay only, same discipline as migrateBootstrapPrecheckErrorHook
	// above: a test can inject a synthetic failure on top of this read's real
	// result, never suppress a genuine one.
	if migrateEarlyCeilingErrorHook != nil {
		if injected := migrateEarlyCeilingErrorHook(); injected != nil {
			if earlyRows != nil {
				earlyRows.Close()
			}
			earlyRows = nil
			earlyErr = injected
		}
	}
	switch {
	case earlyErr != nil && !IsContended(earlyErr):
		// Non-contention error: hard-fail immediately, mirroring fix A's own
		// non-contention treatment.
		return fmt.Errorf("early version ceiling check: %w", earlyErr)
	case earlyErr != nil:
		// Contended: skip the early refusal only. Fall through silently to
		// the per-file loop — this is NOT "no unknown versions", it is
		// "couldn't tell"; the late check remains authoritative and will
		// re-verify regardless.
	default:
		var earlyUnknown []string
		for earlyRows.Next() {
			var version string
			if err := earlyRows.Scan(&version); err != nil {
				earlyRows.Close()
				return fmt.Errorf("early version ceiling check: scan schema_migrations: %w", err)
			}
			if !known[version] {
				earlyUnknown = append(earlyUnknown, version)
			}
		}
		if err := earlyRows.Err(); err != nil {
			earlyRows.Close()
			return fmt.Errorf("early version ceiling check: list schema_migrations: %w", err)
		}
		earlyRows.Close()
		if len(earlyUnknown) > 0 {
			// Nothing has been written to schema_migrations by this point —
			// the bootstrap's CREATE TABLE is schema DDL, not migration data
			// — so this refusal is still side-effect-free.
			sort.Strings(earlyUnknown)
			maxKnown := ""
			if len(files) > 0 {
				maxKnown = files[len(files)-1]
			}
			return &StoreVersionAheadError{Unknown: earlyUnknown, MaxKnown: maxKnown}
		}
	}

	for _, name := range files {
		// Fast, lock-free pre-check on the pool (s.db, not a tx): most files
		// on most Opens are already applied, and this read never blocks a
		// concurrent writer under WAL. It is deliberately NOT authoritative —
		// skip on the strength of this read alone, since "applied" only ever
		// goes false→true (never reverses), so a true reading here is always
		// safe to trust; a false reading might be stale (a peer mid-apply)
		// and is never trusted to APPLY, only to decide whether to bother
		// opening a transaction at all. Without it, every Open() would take
		// the write lock once per embedded migration file (Begin+Rollback)
		// even on an already-current store, which measurably raised
		// SQLITE_BUSY contention against a peer's own migrate() during
		// concurrency testing — this keeps the write lock reserved for files
		// that might actually need it.
		var maybeApplied bool
		if err := s.db.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)`, name,
		).Scan(&maybeApplied); err != nil {
			return fmt.Errorf("check %s: %w", name, err)
		}
		if maybeApplied {
			continue
		}

		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}

		// One transaction per migration: the schema change, its
		// applied-check, and its bookkeeping row all commit together, or
		// none does. The applied-check runs FIRST inside this transaction
		// (tx.QueryRow, not s.db.QueryRow) — by the time Begin() returns,
		// this handle already holds the write lock (dsn's _txlock=immediate
		// makes Begin() issue BEGIN IMMEDIATE), so no peer can be mid-apply,
		// and a losing peer blocked on its own Begin() re-checks against the
		// now-current state once granted the lock. This is what closes the
		// TOCTOU: the pre-fix code checked on s.db, outside any transaction,
		// so two racing Opens could both read exists=false before either
		// committed. The pre-check above is only an optimization to avoid
		// needless locking — this is the check that is actually trusted.
		// beginRetrying, not a bare s.db.Begin(): see beginRetryBudget for
		// why a peer's own concurrent BEGIN IMMEDIATE can hand this call an
		// immediate SQLITE_BUSY that busy_timeout does not cover.
		tx, err := beginRetrying(s.db)
		if err != nil {
			return fmt.Errorf("begin %s: %w", name, err)
		}
		var exists bool
		if err := tx.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)`, name,
		).Scan(&exists); err != nil {
			tx.Rollback()
			return fmt.Errorf("check %s: %w", name, err)
		}
		if exists {
			tx.Rollback() // already applied (by a peer that won the race, or an earlier run)
			continue
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, name); err != nil {
			tx.Rollback()
			return fmt.Errorf("record %s: %w", name, err)
		}
		// Enforcement is off on this handle (see Open), so verify the
		// migration left every reference intact before committing it.
		var bad int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&bad); err != nil {
			tx.Rollback()
			return fmt.Errorf("foreign_key_check %s: %w", name, err)
		}
		if bad != 0 {
			tx.Rollback()
			return fmt.Errorf("apply %s: %d rows violate foreign keys", name, bad)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit %s: %w", name, err)
		}
	}

	// Version ceiling: refuse a store that contains any version this
	// binary's embedded set does not know about, rather than silently
	// opening against a schema it may not fully model. Deliberately run here
	// — its own final, separate transaction, AFTER the per-file loop above
	// has already applied everything this binary knows how to apply — and
	// deliberately beginRetrying-guarded (BEGIN IMMEDIATE) rather than a bare
	// pool read. That is what closes the TOCTOU: a plain read on s.db would
	// not block behind an in-flight peer's write and could observe a stale
	// pre-commit snapshot showing no unknown versions while a peer's commit
	// of a version this binary doesn't recognize is still in flight — the
	// exact defect round 1 shipped (design fix 2). BEGIN IMMEDIATE forces
	// this check to queue behind that peer and only proceed once it commits
	// (or rolls back), so by the time this reads schema_migrations, any
	// concurrent peer's write has already landed or been abandoned.
	ceilingTx, err := beginRetrying(s.db)
	if err != nil {
		return fmt.Errorf("begin version ceiling check: %w", err)
	}
	rows, err := ceilingTx.Query(`SELECT version FROM schema_migrations`)
	if err != nil {
		ceilingTx.Rollback()
		return fmt.Errorf("list schema_migrations: %w", err)
	}
	defer rows.Close()
	var unknown []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			ceilingTx.Rollback()
			return fmt.Errorf("scan schema_migrations: %w", err)
		}
		if !known[version] {
			unknown = append(unknown, version)
		}
	}
	if err := rows.Err(); err != nil {
		ceilingTx.Rollback()
		return fmt.Errorf("list schema_migrations: %w", err)
	}
	if len(unknown) > 0 {
		ceilingTx.Rollback()
		sort.Strings(unknown)
		maxKnown := ""
		if len(files) > 0 {
			maxKnown = files[len(files)-1]
		}
		return &StoreVersionAheadError{Unknown: unknown, MaxKnown: maxKnown}
	}
	if err := ceilingTx.Commit(); err != nil {
		return fmt.Errorf("commit version ceiling check: %w", err)
	}
	return nil
}
