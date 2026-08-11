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
	"strings"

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
// migrations/0004_review.sql: security, technical validity, and coverage of
// the task's brief. Order here is the order missing checkers are reported in.
var ValidCheckers = []string{"security", "validity", "coverage"}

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
	name := strings.Trim(b.String(), "-")
	if len(name) > 25 {
		name = strings.Trim(name[:25], "-")
	}
	if name == "" {
		name = "task"
	}
	return name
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

// taskColumns is the SELECT list shared by GetTask and ListTasks, kept in one
// place so the column order always matches the Scan order below.
const taskColumns = `id, subject, name, brief, status, stage, branch, worktree_path, repo_path, created_at, updated_at`

// scanTask reads one row (in taskColumns order) into a Task.
func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	err := row.Scan(&t.ID, &t.Subject, &t.Name, &t.Brief, &t.Status, &t.Stage, &t.Branch, &t.WorktreePath, &t.RepoPath, &t.CreatedAt, &t.UpdatedAt)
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
	mdb, err := sql.Open("sqlite", dsn(path, "foreign_keys(OFF)"))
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

	// foreign_keys(ON) — enforce FK constraints (off by default in SQLite).
	db, err := sql.Open("sqlite", dsn(path, "foreign_keys(ON)"))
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

// CreateTask inserts a new task (status 'pending') and returns the full row,
// including the DB-assigned id and timestamps. brief is the initial ask or
// ticket text the coverage checker later reviews against; "" if none given.
// name is the optional explicit obvious name — normalized through DeriveName
// so whatever was passed lands slug-safe; "" stores empty and readers derive
// from the subject instead.
func (s *Store) CreateTask(ctx context.Context, subject, brief, name string) (Task, error) {
	if name != "" {
		name = DeriveName(name)
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO tasks (subject, brief, name) VALUES (?, ?, ?)`, subject, brief, name)
	if err != nil {
		return Task{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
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

// UpdateTask changes the subject and/or status of a task and bumps updated_at.
// A nil pointer means "leave this field unchanged". Returns ErrNotFound if no
// task has the given id. Callers should validate status (IsValidStatus) first;
// the DB CHECK constraint is the backstop.
func (s *Store) UpdateTask(ctx context.Context, id int64, subject, status *string) (Task, error) {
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
	sets = append(sets, "updated_at = datetime('now')")

	args = append(args, id)
	res, err := s.db.ExecContext(ctx,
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
	return s.GetTask(ctx, id)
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
	res, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET branch = ?, worktree_path = ?, repo_path = ?, status = 'in_progress', updated_at = datetime('now') WHERE id = ?`,
		branch, worktree, repo, id)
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
	return s.GetTask(ctx, id)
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
// (ErrNoLane), a closed task (ErrTaskClosed), and any move that skips the
// plan→design→red→green(→red) order (ErrIllegalTransition). Callers validate
// the stage NAME (IsValidStage); this enforces the ORDER.
func (s *Store) AdvanceStage(ctx context.Context, id int64, to, evidence string) (Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	var status, cur, worktree string
	err = tx.QueryRowContext(ctx, `SELECT status, stage, worktree_path FROM tasks WHERE id = ?`, id).Scan(&status, &cur, &worktree)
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

	if _, err := tx.ExecContext(ctx,
		`UPDATE tasks SET stage = ?, updated_at = datetime('now') WHERE id = ?`, to, id); err != nil {
		return Task{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO stage_log (task_id, from_stage, to_stage, evidence) VALUES (?, ?, ?, ?)`,
		id, cur, to, evidence); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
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

// migrate applies every migration file not yet recorded in schema_migrations,
// in filename order, each in its own transaction. Idempotent: already-applied
// files are skipped, so it's safe to run on every startup.
func (s *Store) migrate() error {
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL DEFAULT (datetime('now'))
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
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

	for _, name := range files {
		var exists bool
		if err := s.db.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)`, name,
		).Scan(&exists); err != nil {
			return fmt.Errorf("check %s: %w", name, err)
		}
		if exists {
			continue // already applied
		}

		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}

		// One transaction per migration: the schema change and its bookkeeping
		// row commit together, or neither does.
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("begin %s: %w", name, err)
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
	return nil
}
