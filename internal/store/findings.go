package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// Finding is one recorded finding: a verified failure narrated as "X happens,
// then Y breaks" with its file:line citation, the seat that raised it and the
// round it was raised in, its triage class, and what became of it.
//
// It is the only history here that carries no Freshness embed. No gate consults a
// finding (migrations/0020_findings.sql says why), so there is no head at which it
// stops being consulted: Round and Seat are PROVENANCE that nothing filters on,
// and Status is the one key the read path keys the section on.
//
// No field carries omitempty. resolved_by and resolved_at are nullable columns
// read through COALESCE, so "not closed yet" is 0 and "" — the same values the
// FindingManifest projection returns, because the manifest is the verbatim shape
// minus its body plus that body's size, and a nullable column represented
// differently on one side breaks that equality.
type Finding struct {
	ID         int64  `json:"id"`
	TaskID     int64  `json:"task_id"`
	Round      int    `json:"round"`
	Seat       string `json:"seat"`
	Title      string `json:"title"`
	Narrative  string `json:"narrative"`
	Citation   string `json:"citation"`
	Class      string `json:"class"`
	Required   bool   `json:"required"`
	Status     string `json:"status"`
	Resolution string `json:"resolution"`
	ResolvedBy int64  `json:"resolved_by"`
	ResolvedAt string `json:"resolved_at"`
	CreatedAt  string `json:"created_at"`
	// Corrections is the append-only trail of better accounts of this finding's
	// close (0025_finding_corrections.sql) — never omitempty and never nil on a
	// read path: the key's presence is a property of the projection, not of the
	// data ([] when none), because the manifest-parity tests compare row key
	// sets and a key that appeared only on corrected rows would make two rows of
	// one projection disagree about their shape.
	Corrections []FindingCorrection `json:"corrections"`
}

// FindingCorrection is one appended better account of a finding's close: who
// said it (a seat from ValidFindingSeats), what they said, and when. It never
// touches the close it corrects — findings.status/resolution/resolved_by/
// resolved_at stay exactly as the one close wrote them.
//
// The wire shape is EXACTLY {seq, author, text, created_at} — FindingID is the
// attach key, not a caller-facing column (the row already rides inside its
// finding). `text` is verbatim in EVERY projection, the same treatment
// `resolution` gets (manifest.go): a correction exists to be read back, and a
// projection that manifested it away would reopen the finding-12 gap one
// level down.
type FindingCorrection struct {
	FindingID int64  `json:"-"`
	Seq       int64  `json:"seq"`
	Author    string `json:"author"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// NewFinding is the writable half of a Finding — what finding_record supplies.
// The rest (status, resolution, resolved_by/at, created_at) is the store's: a
// finding is born open and only ResolveFinding closes it.
type NewFinding struct {
	TaskID    int64
	Round     int
	Seat      string
	Title     string
	Narrative string
	Citation  string
	Class     string
	Required  bool
}

// ValidFindingSeats is the set of seats a finding can be raised by, mirroring the
// CHECK constraint in migrations/0024_refuter_seat.sql the way ValidCheckers
// mirrors its own. Deliberately WIDER than ValidCheckers: 6 of task 83's 21 notes
// came from the consolidator's own analysis and 2 from the drift seat, and
// 'author' is the seat of a note raised outside any review round at all. The
// refuter (task 114) is a checker seat, so its findings carry its own name.
var ValidFindingSeats = []string{"security", "validity", "coverage", "refuter", "drift", "consolidator", "verify", "author"}

// IsValidFindingSeat reports whether s is a seat a finding can be raised by.
func IsValidFindingSeat(s string) bool { return slices.Contains(ValidFindingSeats, s) }

// ValidFindingClasses is the triage vocabulary CLAUDE.md's latent-finding rule
// defines: a failure reachable by VALID input (input honouring the task's
// contract) is a 'defect'; one that fails only on input contradicting the
// contract or the trusted-input model is a documented 'latent-note'. Two classes,
// mirroring the CHECK in migrations/0020_findings.sql — process learnings and
// errata are deliberately NOT in it, since widening the vocabulary to hold them
// would stop it discriminating the ship-vs-revise line it exists for.
var ValidFindingClasses = []string{"defect", "latent-note"}

// IsValidFindingClass reports whether s is a legal triage class.
func IsValidFindingClass(s string) bool { return slices.Contains(ValidFindingClasses, s) }

// ValidFindingStatuses is a finding's lifecycle, mirroring the CHECK in
// migrations/0020_findings.sql. This is the section's only bounding key: it is an
// author's explicit act, not derived staleness.
var ValidFindingStatuses = []string{"open", "resolved", "withdrawn"}

// IsValidFindingStatus reports whether s is a legal finding status.
func IsValidFindingStatus(s string) bool { return slices.Contains(ValidFindingStatuses, s) }

// ValidFindingClosings are the two statuses ResolveFinding may set — a finding
// leaves 'open' by being resolved (the failure is gone) or withdrawn (it was not
// a real failure after all). Going back to 'open' is not offered: it would have
// to erase the resolution the table's CHECK requires.
var ValidFindingClosings = []string{"resolved", "withdrawn"}

// IsValidFindingClosing reports whether s is a status ResolveFinding may set.
func IsValidFindingClosing(s string) bool { return slices.Contains(ValidFindingClosings, s) }

// ErrRequiredNeedsRound is returned by RecordFinding for a required item with no
// round, mirroring CHECK (required = 0 OR round > 0): a required item is what a
// review_close(revise) demanded, so it belongs to that round — round 0 would make
// it invisible to the next round's WHERE required = 1 AND status = 'open'.
var ErrRequiredNeedsRound = errors.New("a required item must name the round that required it")

// ErrNoResolution is returned by ResolveFinding for an empty resolution,
// mirroring the table's CHECK that a non-open row has a non-empty resolution:
// closing a finding carries the evidence that closed it — a task id, a commit
// subject, or the stated reason for withdrawal — never a bare status flip.
var ErrNoResolution = errors.New("closing a finding needs the evidence that closed it")

// ErrFindingClosed is returned by ResolveFinding for a finding that is not open.
// The two closings are terminal — ValidFindingClosings are what a finding can
// move TO and there is no move back — so a second close does not correct a state,
// it OVERWRITES the first one's evidence: the record of why it closed, and at a
// resolved -> withdrawn flip the record of whether it was ever a real failure.
// The existing row is returned alongside this error so the refusal is composed
// from what is on the row rather than from what the caller assumed.
var ErrFindingClosed = errors.New("the finding is already closed")

// ErrNoResolvingTask is returned by ResolveFinding when resolvedBy names a task
// that does not exist — the friendly mirror of resolved_by's foreign key, the way
// ErrNotFound is of task_id's in RecordFinding. Distinct from ErrNotFound so the
// refusal can name WHICH id was wrong: the finding's or the resolving task's.
var ErrNoResolvingTask = errors.New("no task with that id to resolve the finding")

// ErrFindingOpen is returned by RecordFindingCorrection for a finding that has
// not closed yet: a correction is a better account of a CLOSE, and an open
// finding has no close to account for — its account is written by resolving it.
// The dual of ErrFindingClosed, guarding the same line from the other side.
var ErrFindingOpen = errors.New("the finding is still open — nothing to correct yet")

// ErrNoCorrectionText is returned by RecordFindingCorrection for an empty text,
// mirroring the table's CHECK the way ErrNoResolution mirrors findings' own: a
// correction with no text corrects nothing.
var ErrNoCorrectionText = errors.New("a correction needs the better account it appends")

// maxCorrectionsPerFinding caps one finding's trail at the WRITE. The reply
// budget already bounds what a read ships, but an append-only trail on a
// terminal row has a failure mode paging cannot fix: a correction-bloated row
// can neither leave its status set nor shed weight, so past the rows budget it
// becomes a PERMANENT byte-trim blocker whose only remedy is the elected skip
// — the finding-67 dead end with no finding_resolve way out. Twenty corrections
// on one finding is a process failure long before it is a payload problem.
const maxCorrectionsPerFinding = 20

// ErrCorrectionLimit is returned by RecordFindingCorrection at that cap.
var ErrCorrectionLimit = errors.New("the finding already carries the maximum number of corrections")

// FindingFilter bounds a findings read. Every field is optional; the zero value
// reads every finding of every task, uncapped. Limit is the row cap (0 = none),
// which is why ListFindings returns the TOTAL matching count alongside the capped
// rows: a caller can always tell what it did not get.
type FindingFilter struct {
	// ID scopes to exactly one finding by its primary key — task 158's
	// pasteable-true fix: finding_resolve's and finding_correct's own
	// not-found remedies point a caller here, and unlike every other axis a
	// point lookup by id needs no `status` guess to land on the right row.
	// Deliberately NOT a findingAxis (the same reasoning AfterTaskID/AfterID
	// gets below): a findingAxis is a PARTITION a caller narrows BETWEEN when
	// a cap drops rows, and "narrow by id" is not a real remedy — a caller
	// does not already hold the id it would narrow to, that is what it is
	// looking UP. So it is applied directly in where(), never through
	// findingAxes/Axes(), which keeps it out of the narrowing/route prose
	// entirely rather than surfacing as a nonsensical "split the read by
	// `id`" suggestion.
	ID       int64
	TaskID   int64
	RepoPath string
	Status   string
	Required bool
	Limit    int
	// AfterTaskID / AfterID are the keyset cursor: the (task_id, id) of the LAST row
	// of the previous page. Set TOGETHER (hasCursor) as a forward anchor in the
	// (task_id, id) order, they are the pagination mechanism — the read RESUMES after
	// that row. They are deliberately NOT a findingAxis: an axis partitions the answer
	// into subsets a caller narrows between (which is what Axes() reports and what a
	// remedy offers), and a cursor does neither. So where() applies them alongside the
	// filters but Axes() never reports them, and no caller-facing clause offers them.
	AfterTaskID int64
	AfterID     int64
}

// hasCursor reports whether an after cursor is set — both halves present. The
// finding_list handler validates that the two are passed together and non-negative
// before ever reaching here; a zero half means "no cursor", because task and
// finding ids both start at 1 (AUTOINCREMENT), so 0 is never a real anchor.
func (f FindingFilter) hasCursor() bool { return f.AfterTaskID > 0 && f.AfterID > 0 }

// FindingAxisReach is where the rows ANOTHER value of an axis would return sit
// relative to the answer a filter is reading now. It is the difference between a
// remedy and a dead end, and it is a property of the COLUMN rather than of any
// one reply — so it lives beside the WHERE clause that implements it, and a tool
// that tells a caller "this returns the rows you did not get" reads it from here
// instead of remembering which axis was which.
type FindingAxisReach int

const (
	// ReachEnumerable: setting the axis returns a SUBSET of the current answer,
	// and every row it leaves out is reachable through another value of the SAME
	// axis — a finding has exactly one task, and its task exactly one repo. So a
	// caller can walk the values and cover rows a row cap dropped.
	ReachEnumerable FindingAxisReach = iota
	// ReachOneWay: setting it returns a subset whose COMPLEMENT is not
	// expressible. `required` is a bool with omitempty, so "false" and "not
	// passed" are one wire value: the rows it drops can never be asked for, and a
	// subset nobody can complete is not a route to a tail.
	ReachOneWay
	// ReachDisjoint: every row has exactly one value and a read has already fixed
	// it, so another value returns a set DISJOINT from this one — never its tail.
	// `status` is this, which is why offering it as a narrowing is false.
	ReachDisjoint
)

// FindingAxis is one axis of a findings read as a CALLER names it: the argument,
// whether THIS filter set it, where another value would land, and — for the
// enumerable ones — how fine its partition is.
type FindingAxis struct {
	Name  string
	Set   bool
	Reach FindingAxisReach
	// Grain orders the ENUMERABLE axes from coarse to fine (0 for the others,
	// which do not nest). They are nested rather than independent: a finding has
	// exactly one task and its task exactly one repo, so once a caller has set a
	// fine axis every coarser one is already DETERMINED by it — passing repo_path
	// beside task_id returns the same rows or none. Only an axis finer than
	// everything already set narrows anything, which is what makes offering it a
	// remedy rather than a no-op.
	Grain int
}

// findingAxis is the internal form: the description above plus the WHERE clause
// the axis contributes. ONE list drives both the query and Axes(), so an axis
// cannot be filtered on without being describable, nor described without being
// filtered on — a second, hand-kept list is exactly how prose and query drift.
type findingAxis struct {
	name   string
	reach  FindingAxisReach
	grain  int
	set    func(FindingFilter) bool
	clause func(FindingFilter) (string, []any)
}

var findingAxes = []findingAxis{
	{
		name: "task_id", reach: ReachEnumerable, grain: 2,
		set:    func(f FindingFilter) bool { return f.TaskID != 0 },
		clause: func(f FindingFilter) (string, []any) { return "f.task_id = ?", []any{f.TaskID} },
	},
	{
		name: "repo_path", reach: ReachEnumerable, grain: 1,
		set:    func(f FindingFilter) bool { return f.RepoPath != "" },
		clause: func(f FindingFilter) (string, []any) { return "t.repo_path = ?", []any{f.RepoPath} },
	},
	{
		name: "status", reach: ReachDisjoint,
		set:    func(f FindingFilter) bool { return f.Status != "" },
		clause: func(f FindingFilter) (string, []any) { return "f.status = ?", []any{f.Status} },
	},
	{
		name: "required", reach: ReachOneWay,
		set:    func(f FindingFilter) bool { return f.Required },
		clause: func(FindingFilter) (string, []any) { return "f.required = 1", nil },
	},
}

// Axes reports every axis a findings read has, in the order where() applies
// them, each with whether THIS caller set it and where another value would land.
// It is the read side of the same list the WHERE clause is built from, so a
// sentence composed out of it is composed out of the query the caller actually
// got — the property finding_list's declarations key on.
func (f FindingFilter) Axes() []FindingAxis {
	out := make([]FindingAxis, 0, len(findingAxes))
	for _, a := range findingAxes {
		out = append(out, FindingAxis{Name: a.name, Set: a.set(f), Reach: a.reach, Grain: a.grain})
	}
	return out
}

// findingsFrom is the one FROM clause every findings read uses. The join to tasks
// is unconditional so the repo scope — a finding's repo is a property of its task
// — is one WHERE clause rather than a second, inverted copy of the worktree
// composition rule (see 0020_findings.sql).
const findingsFrom = ` FROM findings f JOIN tasks t ON t.id = f.task_id`

// findingsOrder is the deterministic order every findings read returns rows in:
// grouped by the task they were raised on, oldest first within a task. f.id alone
// is unique, so the order is total — which is what makes finding_list's `limit`
// mean the same thing across calls. Stated in that tool's description.
const findingsOrder = ` ORDER BY f.task_id, f.id`

// findingColumns is the verbatim SELECT list, kept in one place so the column
// order always matches scanFinding below. resolved_by/resolved_at are COALESCEd
// to 0 and the empty string — see Finding.
const findingColumns = `f.id, f.task_id, f.round, f.seat, f.title, f.narrative, f.citation, f.class,
	f.required, f.status, f.resolution, COALESCE(f.resolved_by, 0), COALESCE(f.resolved_at, ''), f.created_at`

// scanFinding reads one row (in findingColumns order) into a Finding.
func scanFinding(row interface{ Scan(...any) error }) (Finding, error) {
	var f Finding
	err := row.Scan(&f.ID, &f.TaskID, &f.Round, &f.Seat, &f.Title, &f.Narrative, &f.Citation, &f.Class,
		&f.Required, &f.Status, &f.Resolution, &f.ResolvedBy, &f.ResolvedAt, &f.CreatedAt)
	return f, err
}

// where builds the filter's WHERE clause and its arguments. Stated ONCE and
// shared by the verbatim reader, the manifest reader and the COUNT: a second copy
// is how a lean list, a full list and the total they report start disagreeing
// about which rows match. Walked out of findingAxes, the same list Axes() reports
// — so "which axes did this caller set" is answered by the code that filters on
// them rather than by a copy kept in step by hand.
func (f FindingFilter) where() (string, []any) {
	clauses := []string{}
	args := []any{}
	// The id point-lookup, applied in the SAME conjunction as the axes but not
	// as one of them (see FindingFilter.ID's own comment) — a single-row scope
	// that bypasses the whole partition-and-narrow machinery below it.
	if f.ID != 0 {
		clauses = append(clauses, "f.id = ?")
		args = append(args, f.ID)
	}
	for _, a := range findingAxes {
		if !a.set(f) {
			continue
		}
		clause, clauseArgs := a.clause(f)
		clauses = append(clauses, clause)
		args = append(args, clauseArgs...)
	}
	// The keyset anchor, applied in the SAME conjunction as the filters but not as a
	// findingAxis (see FindingFilter): it names the row the forward scan resumes
	// after, not a subset. Decomposed as `(task_id > ?) OR (task_id = ? AND id > ?)`
	// — the row-value comparison (f.task_id, f.id) > (?, ?) written out, so it does
	// not depend on the driver's row-value support. Because countFindings walks
	// where() too, `total` is the rows remaining AFTER the cursor, which is what keeps
	// `total > count` the exact "more remains" signal on every page rather than only
	// the first.
	if f.hasCursor() {
		clauses = append(clauses, "((f.task_id > ?) OR (f.task_id = ? AND f.id > ?))")
		args = append(args, f.AfterTaskID, f.AfterTaskID, f.AfterID)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// limitClause is the row cap, appended after the order so the rows dropped are
// the tail of a stated order rather than an arbitrary sample.
func (f FindingFilter) limitClause() (string, []any) {
	if f.Limit <= 0 {
		return "", nil
	}
	return ` LIMIT ?`, []any{f.Limit}
}

// RecordFinding stores one finding and returns its id, in one transaction. It
// refuses a missing task (ErrNotFound) and a required item with no round
// (ErrRequiredNeedsRound, the friendly mirror of the table's CHECK).
//
// It deliberately does NOT call reviewOpenTask. That guard refuses a task that is
// closed OR not green and six review writers share it, but a finding is neither
// review evidence nor gated work: criterion 5 needs a finding recorded against a
// shipped task to survive its completion, and a new one to land AFTER it — the
// carry-forward case the feature exists for — and a note can be raised before the
// task ever reaches green. The precedent is CloseDispatch, the only other writer
// with no status check ("works regardless of the task's status", tools.go:107).
func (s *Store) RecordFinding(ctx context.Context, n NewFinding) (int64, error) {
	if n.Required && n.Round <= 0 {
		return 0, ErrRequiredNeedsRound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	// The FK would refuse an unknown task anyway; asking first turns a raw
	// constraint error into the repo's one not-found envelope.
	var exists bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM tasks WHERE id = ?)`, n.TaskID).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, ErrNotFound
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO findings (task_id, round, seat, title, narrative, citation, class, required)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		n.TaskID, n.Round, n.Seat, n.Title, n.Narrative, n.Citation, n.Class, n.Required)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// ResolveFinding closes one finding with the evidence that closed it and returns
// the updated row, in ONE transaction: the UPDATE and the read-back are one
// observation, so the row a caller is told it wrote is the row it wrote — the same
// property ListFindings' single snapshot gives its rows and its total.
//
// Refused for an unknown finding id (ErrNotFound), an empty resolution
// (ErrNoResolution), a finding that is already closed (ErrFindingClosed, with the
// row it collided with) and a resolvedBy naming no task (ErrNoResolvingTask) — the
// caller validates the status (IsValidFindingClosing) first; the CHECK constraints
// are the backstop. resolvedBy is the optional task id that closed it, stored NULL
// when 0.
//
// Like RecordFinding it has no task-status guard: a carried note is normally
// closed long after the task it was raised on shipped.
//
// The close this writes is WRITE-ONCE and stays a mutable column rather than a
// trail row — deliberately, the same idiom as CloseDispatch's one guarded
// `ended_at` transition: every history here is append-only by having no UPDATE
// writer, this one appends at birth and transitions once under the guard above,
// and a later better account of the close is APPENDED beside it
// (RecordFindingCorrection), never written over it. The full rationale is the
// header of migrations/0025_finding_corrections.sql.
func (s *Store) ResolveFinding(ctx context.Context, id int64, status, resolution string, resolvedBy int64) (Finding, error) {
	if resolution == "" {
		return Finding{}, ErrNoResolution
	}
	// NULL, not 0: resolved_by references tasks(id) and there is no task 0.
	var by any
	if resolvedBy != 0 {
		by = resolvedBy
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Finding{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	// READ BEFORE WRITING. The UPDATE below carries no status in its WHERE, so
	// without this a second finding_resolve on a closed row silently replaces the
	// first close's evidence — reachable on valid input, which is what a second
	// agent picking up a carried note does. In the SAME transaction as the write,
	// so the row refused is the row that would have been overwritten, and it is
	// also where an unknown id becomes ErrNotFound.
	existing, err := getFinding(ctx, tx, id)
	if err != nil {
		return Finding{}, err
	}
	if IsValidFindingClosing(existing.Status) {
		return existing, ErrFindingClosed
	}

	// The same pre-check RecordFinding makes for task_id, for resolved_by's own
	// foreign key: the FK would refuse an unknown task anyway, but as a raw
	// `FOREIGN KEY constraint failed (787)` under "check server logs, then retry" —
	// untrue twice, since nothing is wrong with the server and a retry sends the
	// same id. Asking first names the argument the caller has to fix.
	if resolvedBy != 0 {
		var exists bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM tasks WHERE id = ?)`, resolvedBy).Scan(&exists); err != nil {
			return Finding{}, err
		}
		if !exists {
			return Finding{}, ErrNoResolvingTask
		}
	}

	// The row is known to exist and to be open — read above, in this transaction —
	// so RowsAffected has nothing left to discriminate.
	if _, err := tx.ExecContext(ctx,
		`UPDATE findings SET status = ?, resolution = ?, resolved_by = ?, resolved_at = datetime('now')
		 WHERE id = ?`, status, resolution, by, id); err != nil {
		return Finding{}, err
	}
	f, err := getFinding(ctx, tx, id)
	if err != nil {
		return Finding{}, err
	}
	if err := tx.Commit(); err != nil {
		return Finding{}, err
	}
	return f, nil
}

// getFinding returns one finding by id in the caller's snapshot — its correction
// trail attached — or ErrNotFound if there is no such row. Unexported and
// in-transaction only: ResolveFinding and RecordFindingCorrection are its
// callers, and reading the row back outside the transaction that wrote it is
// the second observation this function exists to avoid.
func getFinding(ctx context.Context, tx *sql.Tx, id int64) (Finding, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+findingColumns+findingsFrom+` WHERE f.id = ?`, id)
	f, err := scanFinding(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Finding{}, ErrNotFound
	}
	if err != nil {
		return Finding{}, err
	}
	trails, err := correctionsFor(ctx, tx, []int64{f.ID})
	if err != nil {
		return Finding{}, err
	}
	f.Corrections = trails[f.ID]
	if f.Corrections == nil {
		f.Corrections = []FindingCorrection{} // non-nil: [] on the wire, never null
	}
	return f, nil
}

// RecordFindingCorrection appends one better account to a CLOSED finding's
// trail and returns the finding with the full trail attached (the new row is
// its last element), in ONE transaction: the read that guards, the seq that
// orders and the INSERT commit or roll back together, so two racing correctors
// serialize under the immediate lock instead of forking a seq (UNIQUE is the
// backstop).
//
// Refused for an unknown finding id (ErrNotFound), a finding still open
// (ErrFindingOpen — a correction is a better account of a close, and the close
// has to exist first; terminality's dual: this path can no more write a close
// than ResolveFinding can write a second one), an empty text
// (ErrNoCorrectionText) and a trail at maxCorrectionsPerFinding
// (ErrCorrectionLimit). The caller validates author against ValidFindingSeats
// first, the same split ResolveFinding uses for status; the table's CHECK is
// deliberately only the non-empty backstop (see 0025's header — task 114
// widens the Go list, not a second CHECK).
//
// Like the other findings writers it has no task-status guard: a carried
// note's account is normally improved long after its task shipped
// (CloseDispatch precedent).
func (s *Store) RecordFindingCorrection(ctx context.Context, id int64, author, text string) (Finding, error) {
	if text == "" {
		return Finding{}, ErrNoCorrectionText
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Finding{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	existing, err := getFinding(ctx, tx, id)
	if err != nil {
		return Finding{}, err
	}
	if !IsValidFindingClosing(existing.Status) {
		return existing, ErrFindingOpen
	}
	if len(existing.Corrections) >= maxCorrectionsPerFinding {
		return existing, ErrCorrectionLimit
	}

	// Dense 1-based seq: the trail was read IN THIS transaction, so its last
	// element's Seq is MAX(seq) under the immediate write lock.
	seq := int64(1)
	if n := len(existing.Corrections); n > 0 {
		seq = existing.Corrections[n-1].Seq + 1
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO finding_corrections (finding_id, seq, author, text) VALUES (?, ?, ?, ?)`,
		id, seq, author, text); err != nil {
		return Finding{}, err
	}

	f, err := getFinding(ctx, tx, id)
	if err != nil {
		return Finding{}, err
	}
	if err := tx.Commit(); err != nil {
		return Finding{}, err
	}
	return f, nil
}

// correctionsFor reads the correction trails for the given finding ids in the
// caller's transaction — ONE query however many rows a page carries, ordered
// (finding_id, seq) so each trail comes back in seq order. Rows for ids not in
// the map simply have no trail; every attach site turns that into the
// non-nil empty slice the wire shape requires.
func correctionsFor(ctx context.Context, tx *sql.Tx, ids []int64) (map[int64][]FindingCorrection, error) {
	out := map[int64][]FindingCorrection{}
	if len(ids) == 0 {
		return out, nil
	}
	marks := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		marks[i] = "?"
		args[i] = id
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT finding_id, seq, author, text, created_at FROM finding_corrections
		 WHERE finding_id IN (`+strings.Join(marks, ", ")+`) ORDER BY finding_id, seq`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c FindingCorrection
		if err := rows.Scan(&c.FindingID, &c.Seq, &c.Author, &c.Text, &c.CreatedAt); err != nil {
			return nil, err
		}
		out[c.FindingID] = append(out[c.FindingID], c)
	}
	return out, rows.Err()
}

// ListFindings returns the findings matching the filter, in findingsOrder, plus
// the TOTAL number that matched — which is larger than the slice whenever the
// filter's Limit capped it, and is what lets the caller declare the cap instead
// of hiding rows silently.
//
// Both reads happen in ONE read transaction, so the total and the rows are one
// observation: a count that disagrees with the rows it is reported beside is the
// same defect ReadAnchors exists to remove from task_read.
func (s *Store) ListFindings(ctx context.Context, f FindingFilter) ([]Finding, int, error) {
	// ReadOnly is what keeps this DEFERRED under the DSN's _txlock=immediate, so a
	// read never takes the write lock. The flag is purely ADVISORY, verified: a
	// ReadOnly transaction accepted an INSERT, committed, and wrote the row, with no
	// error at any step. So a write added inside here would compile, run, and
	// silently reinstate the deferred read-then-write defect — move any writer added
	// here to a non-ReadOnly transaction.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	total, err := countFindings(ctx, tx, f)
	if err != nil {
		return nil, 0, err
	}

	where, args := f.where()
	limit, limitArgs := f.limitClause()
	rows, err := tx.QueryContext(ctx,
		`SELECT `+findingColumns+findingsFrom+where+findingsOrder+limit, append(args, limitArgs...)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	findings := []Finding{} // non-nil so it serializes as [] not null when empty
	for rows.Next() {
		fi, err := scanFinding(rows)
		if err != nil {
			return nil, 0, err
		}
		findings = append(findings, fi)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	// The correction trails, attached in the SAME snapshot as the rows and the
	// total — one query for the whole page. READ-ONLY, like everything in this
	// transaction (see the ReadOnly note above): a writer does not belong here.
	ids := make([]int64, len(findings))
	for i := range findings {
		ids[i] = findings[i].ID
	}
	trails, err := correctionsFor(ctx, tx, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range findings {
		findings[i].Corrections = trails[findings[i].ID]
		if findings[i].Corrections == nil {
			findings[i].Corrections = []FindingCorrection{} // non-nil: [] on the wire
		}
	}
	return findings, total, nil
}

// countFindings is how many rows the filter matches, ignoring its Limit — the
// `total` half of finding_list's two numbers, and the findings_open anchor.
func countFindings(ctx context.Context, tx *sql.Tx, f FindingFilter) (int, error) {
	where, args := f.where()
	var total int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*)`+findingsFrom+where, args...).Scan(&total)
	return total, err
}

// TasksInRepo is how many tasks ever opened a lane in this repo — the difference
// between "this repo is clean" and "no task here at all", which finding_list has to
// report distinctly: a repo scope matching zero tasks (a symlinked realpath, a
// typo'd absolute path, a repo whose tasks all sit at the empty string) otherwise
// reads exactly like a repo with nothing outstanding.
//
// Asked ONLY when a repo-scoped read found nothing, so the answering path pays for
// it never.
func (s *Store) TasksInRepo(ctx context.Context, repo string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE repo_path = ?`, repo).Scan(&n)
	return n, err
}

// openFindingCount is the findings_open envelope anchor: how many of a task's
// findings are still outstanding. A count, not the rows — the section is not in
// task_read's default selection, so ~20 bytes are what tell a reader whether
// asking for it is worth the payload. It goes through the same filter the section
// itself uses, so "open" means one thing.
func openFindingCount(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	return countFindings(ctx, tx, FindingFilter{TaskID: id, Status: "open"})
}
