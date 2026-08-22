package store

import (
	"context"
	"database/sql"
	"strings"
)

// This file is task_read's MANIFEST projection: for every history, the same
// query minus its heaviest column, plus that column's size in bytes. It
// follows ConsolidationStates (consolidation.go) — the dashboard's
// body-omitting read, which keeps the report text out of the per-poll query —
// and generalises it, so a caller can see the SHAPE of a task (counts, ids,
// rounds, checkers, verdicts, sizes) and then fetch only the bodies it needs.
//
// Each projection is a SEPARATE struct rather than the verbatim one with its
// body left empty, because the verbatim structs cannot say "absent":
// ReviewConsolidation.Report has no omitempty and ReviewScope.Roster is a nil
// slice, so a reused struct serialises "report": "" — indistinguishable from a
// genuinely empty body, which review_scopes.name_status routinely is. A
// missing key plus <body>_bytes cannot lie.
//
// Sizes are LENGTH(CAST(col AS BLOB)): SQLite's LENGTH() over TEXT counts
// CHARACTERS, and a brief full of em-dashes would then under-report what the
// caller has to budget for. Cast to BLOB it counts bytes, matching what the
// verbatim reply would cost.
//
// A history added later (findings, mutation runs, dispatch rows) is one struct
// and one reader here, plus one entry in the tools layer's section list.

// Freshness is the read-path annotation task_read adds to a gate-bearing row:
// whether the gates still consult it at the task's CURRENT stage head. The
// pointer is what makes omission possible — task_read sets it under
// detail=full and detail=manifest only, because under detail=operative every
// returned row is operative by construction and a uniformly-true flag would be
// noise and bytes.
//
// Embedded in the five gate-bearing histories ONLY. stage_log has no such
// field because nothing in it is ever superseded — it IS the head;
// review_decisions has none because the ship gate is over
// MAX(review_decisions.id), reported once as the envelope's shipped_at_head; and
// findings have none because NO gate consults a finding at all, so the flag would
// be uniformly false — and on the five histories that do carry it, false means
// "superseded, ignore it", which said of an outstanding finding is the inverse of
// what the record is for. That section is keyed on `status` instead
// (findings.go).
type Freshness struct {
	Operative *bool `json:"operative,omitempty"`
}

// StageEventManifest is one stage_log row without its evidence.
type StageEventManifest struct {
	ID            int64  `json:"id"`
	FromStage     string `json:"from_stage"`
	ToStage       string `json:"to_stage"`
	EvidenceBytes int    `json:"evidence_bytes"`
	CreatedAt     string `json:"created_at"`
}

// scanStageEventManifest reads one row (id, from_stage, to_stage,
// evidence_bytes, created_at order) into a StageEventManifest.
func scanStageEventManifest(row rowScanner) (StageEventManifest, error) {
	var e StageEventManifest
	err := row.Scan(&e.ID, &e.FromStage, &e.ToStage, &e.EvidenceBytes, &e.CreatedAt)
	return e, err
}

// StageLogManifest is StageLog without the evidence bodies.
func (s *Store) StageLogManifest(ctx context.Context, id int64) ([]StageEventManifest, error) {
	return queryAll(ctx, s.db,
		`SELECT id, from_stage, to_stage, LENGTH(CAST(evidence AS BLOB)), created_at
		 FROM stage_log WHERE task_id = ? ORDER BY id`, []any{id}, scanStageEventManifest)
}

// DriftCheckManifest is one drift check without its report.
type DriftCheckManifest struct {
	Verdict     string `json:"verdict"`
	ReportBytes int    `json:"report_bytes"`
	StageLogID  int64  `json:"stage_log_id"`
	CreatedAt   string `json:"created_at"`
	Freshness
}

// scanDriftCheckManifest reads one row (verdict, report_bytes, stage_log_id,
// created_at order) into a DriftCheckManifest.
func scanDriftCheckManifest(row rowScanner) (DriftCheckManifest, error) {
	var c DriftCheckManifest
	err := row.Scan(&c.Verdict, &c.ReportBytes, &c.StageLogID, &c.CreatedAt)
	return c, err
}

// DriftLogManifest is DriftLog without the report bodies.
func (s *Store) DriftLogManifest(ctx context.Context, id int64) ([]DriftCheckManifest, error) {
	return queryAll(ctx, s.db,
		`SELECT verdict, LENGTH(CAST(report AS BLOB)), stage_log_id, created_at
		 FROM drift_checks WHERE task_id = ? ORDER BY id`, []any{id}, scanDriftCheckManifest)
}

// PremortemManifest is one pre-mortem without its sketch or attack text — the
// two bodies, both replaced by their byte counts. It carries the Freshness embed
// because a gate DOES consult a pre-mortem (the green→red gate, at the current
// head), which is what separates it from findings and mutation runs.
type PremortemManifest struct {
	Round       int    `json:"round"`
	Verdict     string `json:"verdict"`
	SketchBytes int    `json:"sketch_bytes"`
	ReportBytes int    `json:"report_bytes"`
	StageLogID  int64  `json:"stage_log_id"`
	CreatedAt   string `json:"created_at"`
	Freshness
}

// PremortemLogManifest is PremortemLog without the two bodies. The dashboard
// reads it too — the chip renders only round/verdict/head, so the per-poll query
// never carries a sketch (ConsolidationStates' reason, served here by the
// manifest twin rather than by a third reader).
func (s *Store) PremortemLogManifest(ctx context.Context, id int64) ([]PremortemManifest, error) {
	return queryAll(ctx, s.db,
		`SELECT round, verdict, LENGTH(CAST(sketch AS BLOB)), LENGTH(CAST(report AS BLOB)), stage_log_id, created_at
		 FROM premortems WHERE task_id = ? ORDER BY id`, []any{id}, scanPremortemManifest)
}

// scanPremortemManifest reads one row (round, verdict, sketch_bytes,
// report_bytes, stage_log_id, created_at order) into a PremortemManifest.
func scanPremortemManifest(row rowScanner) (PremortemManifest, error) {
	var p PremortemManifest
	err := row.Scan(&p.Round, &p.Verdict, &p.SketchBytes, &p.ReportBytes, &p.StageLogID, &p.CreatedAt)
	return p, err
}

// VerifyRunManifest is one verify run without its evidence or residual.
type VerifyRunManifest struct {
	Tier          string `json:"tier"`
	EvidenceBytes int    `json:"evidence_bytes"`
	ResidualBytes int    `json:"residual_bytes"`
	Verdict       string `json:"verdict"`
	StageLogID    int64  `json:"stage_log_id"`
	CreatedAt     string `json:"created_at"`
	Freshness
}

// scanVerifyRunManifest reads one row (tier, evidence_bytes, residual_bytes,
// verdict, stage_log_id, created_at order) into a VerifyRunManifest.
func scanVerifyRunManifest(row rowScanner) (VerifyRunManifest, error) {
	var v VerifyRunManifest
	err := row.Scan(&v.Tier, &v.EvidenceBytes, &v.ResidualBytes, &v.Verdict, &v.StageLogID, &v.CreatedAt)
	return v, err
}

// VerifyLogManifest is VerifyLog without the evidence and residual bodies.
func (s *Store) VerifyLogManifest(ctx context.Context, id int64) ([]VerifyRunManifest, error) {
	return queryAll(ctx, s.db,
		`SELECT tier, LENGTH(CAST(evidence AS BLOB)), LENGTH(CAST(residual AS BLOB)), verdict, stage_log_id, created_at
		 FROM verify_runs WHERE task_id = ? ORDER BY id`, []any{id}, scanVerifyRunManifest)
}

// ReviewScopeManifest is one scope declaration without the declared numstat,
// name_status or round-delta text. The derived class, roster, why and round stay:
// they ARE the shape — what the declaration means for the round — and they are
// short.
type ReviewScopeManifest struct {
	Class  string   `json:"class"`
	Roster []string `json:"roster"`
	Why    string   `json:"why"`
	// OptionalRoster mirrors the verbatim shape (task 146): short like Roster,
	// so it stays — only bodies project to byte counts. omitempty on BOTH
	// shapes, so an untagged row drops the key on each side alike and the
	// verbatim/manifest key parity holds row by row.
	OptionalRoster       []string `json:"optional_roster,omitempty"`
	DeclaredBytes        int      `json:"declared_bytes"`
	NameStatusBytes      int      `json:"name_status_bytes"`
	DeltaBytes           int      `json:"delta_bytes"`
	DeltaNameStatusBytes int      `json:"delta_name_status_bytes"`
	Round                int      `json:"round"`
	StageLogID           int64    `json:"stage_log_id"`
	CreatedAt            string   `json:"created_at"`
	Freshness
}

// scopeLogManifestRow is one ScopeLogManifest row paired with its own id —
// the FK the roster fetch below needs but ReviewScopeManifest itself does not
// carry.
type scopeLogManifestRow struct {
	sc ReviewScopeManifest
	id int64
}

// scanScopeLogManifestRow reads one row (id, class, why, optional_roster,
// declared_bytes, name_status_bytes, delta_bytes, delta_name_status_bytes,
// round, stage_log_id, created_at order) into a scopeLogManifestRow.
func scanScopeLogManifestRow(row rowScanner) (scopeLogManifestRow, error) {
	var r scopeLogManifestRow
	var optional string
	if err := row.Scan(&r.id, &r.sc.Class, &r.sc.Why, &optional, &r.sc.DeclaredBytes, &r.sc.NameStatusBytes,
		&r.sc.DeltaBytes, &r.sc.DeltaNameStatusBytes, &r.sc.Round,
		&r.sc.StageLogID, &r.sc.CreatedAt); err != nil {
		return scopeLogManifestRow{}, err
	}
	r.sc.OptionalRoster = strings.Fields(optional)
	return r, nil
}

// ScopeLogManifest is ScopeLog without the declaration bodies. Like ScopeLog it
// reads each row's roster in a second pass, since the checkers live in their own
// table.
func (s *Store) ScopeLogManifest(ctx context.Context, id int64) ([]ReviewScopeManifest, error) {
	rows, err := queryAll(ctx, s.db, `
		SELECT s.id, s.class, s.why, s.optional_roster, LENGTH(CAST(s.declared AS BLOB)), LENGTH(CAST(s.name_status AS BLOB)),
		       LENGTH(CAST(s.delta AS BLOB)), LENGTH(CAST(s.delta_name_status AS BLOB)), s.round,
		       s.stage_log_id, s.created_at
		FROM review_scopes s WHERE s.task_id = ? ORDER BY s.id`, []any{id}, scanScopeLogManifestRow)
	if err != nil {
		return nil, err
	}

	scopes := make([]ReviewScopeManifest, len(rows))
	for i, r := range rows {
		scopes[i] = r.sc
		roster, err := s.scopeRoster(ctx, r.id)
		if err != nil {
			return nil, err
		}
		scopes[i].Roster = roster
	}
	return scopes, nil
}

// scopeRoster returns one scope declaration's recorded checkers in
// ValidCheckers order.
func (s *Store) scopeRoster(ctx context.Context, scopeID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT checker FROM review_scope_checkers WHERE scope_id = ?`, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	member := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		member[c] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	roster := []string{}
	for _, c := range ValidCheckers {
		if member[c] {
			roster = append(roster, c)
		}
	}
	return roster, nil
}

// ReviewReportManifest is one checker report without its report text. ID stays:
// it is the pile watermark a consolidation signs.
type ReviewReportManifest struct {
	ID          int64  `json:"id"`
	Round       int    `json:"round"`
	Checker     string `json:"checker"`
	Verdict     string `json:"verdict"`
	ReportBytes int    `json:"report_bytes"`
	StageLogID  int64  `json:"stage_log_id"`
	CreatedAt   string `json:"created_at"`
	Freshness
}

// ReviewDecisionManifest is one round decision without its notes.
//
// termination_rule and round_commit ride this projection VERBATIM — `notes`
// stays the section's only manifested body. They are short shape-class values,
// the treatment ReviewScopeManifest gives class/why/round ("they ARE the shape
// … and they are short") and FindingManifest gives Resolution: a byte count
// would answer nothing, since reading the rule back IS the point of the column.
type ReviewDecisionManifest struct {
	Round           int    `json:"round"`
	Decision        string `json:"decision"`
	NotesBytes      int    `json:"notes_bytes"`
	TerminationRule string `json:"termination_rule"`
	RoundCommit     string `json:"round_commit"`
	StageLogID      int64  `json:"stage_log_id"`
	CreatedAt       string `json:"created_at"`
}

// ReviewLogManifest is ReviewLog without the report and notes bodies. task_read
// reads it at EVERY detail level, not just manifest: the round arithmetic needs
// each report's (round, stage head) pair and the number of closed rounds even
// when the caller asked for neither section, and this projection carries no
// bodies to pay for.
//
// The out-of-transaction sibling of reviewLogManifest, in the RequiredRosterCurrent
// / ReportsHeadAt shape: it opens the read transaction and CALLS the expression
// below rather than restating it, so the signature the dashboard-era callers hold
// is unchanged while ReadAnchors can read the same two queries inside its own
// snapshot.
func (s *Store) ReviewLogManifest(ctx context.Context, id int64) ([]ReviewReportManifest, []ReviewDecisionManifest, error) {
	// ReadOnly is what keeps this DEFERRED under the DSN's _txlock=immediate, so a
	// read never takes the write lock. The flag is purely ADVISORY, verified: a
	// ReadOnly transaction accepted an INSERT, committed, and wrote the row, with no
	// error at any step. So a write added inside here would compile, run, and
	// silently reinstate the deferred read-then-write defect — move any writer added
	// here to a non-ReadOnly transaction.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	return reviewLogManifest(ctx, tx, id)
}

// scanReviewReportManifest reads one row (id, round, checker, verdict,
// report_bytes, stage_log_id, created_at order) into a ReviewReportManifest.
func scanReviewReportManifest(row rowScanner) (ReviewReportManifest, error) {
	var r ReviewReportManifest
	err := row.Scan(&r.ID, &r.Round, &r.Checker, &r.Verdict, &r.ReportBytes, &r.StageLogID, &r.CreatedAt)
	return r, err
}

// scanReviewDecisionManifest reads one row (round, decision, notes_bytes,
// termination_rule, round_commit, stage_log_id, created_at order) into a
// ReviewDecisionManifest.
func scanReviewDecisionManifest(row rowScanner) (ReviewDecisionManifest, error) {
	var d ReviewDecisionManifest
	err := row.Scan(&d.Round, &d.Decision, &d.NotesBytes, &d.TerminationRule, &d.RoundCommit, &d.StageLogID, &d.CreatedAt)
	return d, err
}

// reviewLogManifest is the in-transaction twin: every report's and decision's
// shape, read in the caller's snapshot. Reading both here is what makes `round`
// (COUNT of decisions + 1) agree with the decision rows returned beside it.
func reviewLogManifest(ctx context.Context, tx *sql.Tx, id int64) ([]ReviewReportManifest, []ReviewDecisionManifest, error) {
	reports, err := queryAll(ctx, tx,
		`SELECT id, round, checker, verdict, LENGTH(CAST(report AS BLOB)), stage_log_id, created_at
		 FROM review_reports WHERE task_id = ? ORDER BY id`, []any{id}, scanReviewReportManifest)
	if err != nil {
		return nil, nil, err
	}

	decisions, err := queryAll(ctx, tx,
		`SELECT round, decision, LENGTH(CAST(notes AS BLOB)), termination_rule, round_commit,
		        stage_log_id, created_at
		 FROM review_decisions WHERE task_id = ? ORDER BY id`, []any{id}, scanReviewDecisionManifest)
	if err != nil {
		return nil, nil, err
	}
	return reports, decisions, nil
}

// ReviewConsolidationManifest is one consolidation without its synthesis text.
// ReportsHead stays: it is the watermark that says whether the row still speaks
// for the round's report pile.
type ReviewConsolidationManifest struct {
	Round       int    `json:"round"`
	Proposal    string `json:"proposal"`
	ReportBytes int    `json:"report_bytes"`
	StageLogID  int64  `json:"stage_log_id"`
	ReportsHead int64  `json:"reports_head"`
	CreatedAt   string `json:"created_at"`
	Freshness
}

// ConsolidationLogManifest is ConsolidationLog without the report bodies — the
// same shape ConsolidationStates gives the dashboard, plus the byte count and
// the freshness field, and without the empty "report" that struct emits.
func (s *Store) ConsolidationLogManifest(ctx context.Context, id int64) ([]ReviewConsolidationManifest, error) {
	return queryAll(ctx, s.db,
		`SELECT round, proposal, LENGTH(CAST(report AS BLOB)), stage_log_id, reports_head, created_at
		 FROM review_consolidations WHERE task_id = ? ORDER BY id`, []any{id}, scanReviewConsolidationManifest)
}

// scanReviewConsolidationManifest reads one row (round, proposal,
// report_bytes, stage_log_id, reports_head, created_at order) into a
// ReviewConsolidationManifest.
func scanReviewConsolidationManifest(row rowScanner) (ReviewConsolidationManifest, error) {
	var c ReviewConsolidationManifest
	err := row.Scan(&c.Round, &c.Proposal, &c.ReportBytes, &c.StageLogID, &c.ReportsHead, &c.CreatedAt)
	return c, err
}

// BriefAddendumManifest is one brief addendum without its text.
type BriefAddendumManifest struct {
	Seq       int64  `json:"seq"`
	TextBytes int    `json:"text_bytes"`
	CreatedAt string `json:"created_at"`
}

// FindingManifest is one finding without its narrative — and the shape
// finding_list's LEAN projection returns too, so the cheap read of a finding is
// ONE shape wherever it is read. The narrative is the whole difference and it is
// the heavy column; the per-row rates, the frame they were measured in and the
// fixture they were measured at are stated once, at
// internal/tools/finding_list.go:22-51, and deliberately not restated here.
//
// It carries no Freshness embed, the only projection here that does not: see the
// Freshness comment above and migrations/0020_findings.sql. resolved_by and
// resolved_at carry the same 0 / "" representation Finding does — the manifest is
// the verbatim shape minus its body plus that body's size, so a nullable column
// rendered one way here and another there breaks that equality.
type FindingManifest struct {
	ID             int64  `json:"id"`
	TaskID         int64  `json:"task_id"`
	Round          int    `json:"round"`
	Seat           string `json:"seat"`
	Title          string `json:"title"`
	NarrativeBytes int    `json:"narrative_bytes"`
	Citation       string `json:"citation"`
	Class          string `json:"class"`
	Required       bool   `json:"required"`
	Status         string `json:"status"`
	Resolution     string `json:"resolution"`
	ResolvedBy     int64  `json:"resolved_by"`
	ResolvedAt     string `json:"resolved_at"`
	CreatedAt      string `json:"created_at"`
	// Corrections rides VERBATIM here too — resolution-class text, the same
	// treatment Resolution gets two fields up (a correction exists to be read
	// back; a manifested trail would reopen the finding-12 discoverability gap
	// one level down). Always non-nil: [] when none, so the manifest and
	// verbatim row shapes stay key-set-equal on every row. The narrative stays
	// this projection's ONLY manifested body.
	Corrections []FindingCorrection `json:"corrections"`
}

// scanFindingManifest reads one row (id, task_id, round, seat, title,
// narrative_bytes, citation, class, required, status, resolution,
// resolved_by, resolved_at, created_at order) into a FindingManifest.
// Corrections is left unset — attached by the caller in a second pass, the
// same as the verbatim scanFinding leaves it for getFinding to fill.
func scanFindingManifest(row rowScanner) (FindingManifest, error) {
	var fi FindingManifest
	err := row.Scan(&fi.ID, &fi.TaskID, &fi.Round, &fi.Seat, &fi.Title, &fi.NarrativeBytes,
		&fi.Citation, &fi.Class, &fi.Required, &fi.Status, &fi.Resolution,
		&fi.ResolvedBy, &fi.ResolvedAt, &fi.CreatedAt)
	return fi, err
}

// ListFindingsManifest is ListFindings without the narrative bodies — same
// filter, same order, same total, so the lean and the full list can never
// disagree about which rows match.
func (s *Store) ListFindingsManifest(ctx context.Context, f FindingFilter) ([]FindingManifest, int, error) {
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
	findings, err := queryAll(ctx, tx, `
		SELECT f.id, f.task_id, f.round, f.seat, f.title, LENGTH(CAST(f.narrative AS BLOB)),
		       f.citation, f.class, f.required, f.status, f.resolution,
		       COALESCE(f.resolved_by, 0), COALESCE(f.resolved_at, ''), f.created_at`+
		findingsFrom+where+findingsOrder+limit, append(args, limitArgs...), scanFindingManifest)
	if err != nil {
		return nil, 0, err
	}

	// The correction trails, in the SAME snapshot — one query for the page,
	// SELECT-only (the ReadOnly note above holds for this addition too).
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

// MutationRunManifest is one mutation run without its evidence — the tenth
// verbatim/manifest pair. Like FindingManifest it carries no Freshness embed (no
// gate consults a mutation run, migrations/0023_mutation_runs.sql), and it has no
// nullable columns, so it is the verbatim MutationRun shape minus the evidence body
// plus that body's byte count — the equality the manifest-parity test pins.
type MutationRunManifest struct {
	ID            int64  `json:"id"`
	TaskID        int64  `json:"task_id"`
	Round         int    `json:"round"`
	Mutant        string `json:"mutant"`
	Location      string `json:"location"`
	Edit          string `json:"edit"`
	Verdict       string `json:"verdict"`
	EvidenceBytes int    `json:"evidence_bytes"`
	CreatedAt     string `json:"created_at"`
}

// ListMutationRunsManifest is ListMutationRuns without the evidence bodies — same
// WHERE, same order, same total, so the lean and the full section can never
// disagree about which rows match. Sizes are LENGTH(CAST(evidence AS BLOB)): SQLite's
// LENGTH() over TEXT counts CHARACTERS, and the count has to be BYTES to match what
// the verbatim reply would cost (manifest.go's header says so).
func (s *Store) ListMutationRunsManifest(ctx context.Context, taskID int64, currentRoundOnly bool, limit int) ([]MutationRunManifest, int, error) {
	// ReadOnly keeps this DEFERRED under the DSN's _txlock=immediate, so a read
	// never takes the write lock (see ListFindingsManifest). No writer belongs here.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	where, args := mutationSectionWhere(taskID, currentRoundOnly)
	total, err := countMutationRuns(ctx, tx, where, args)
	if err != nil {
		return nil, 0, err
	}

	lim, limArgs := mutationLimitClause(limit)
	runs, err := queryAll(ctx, tx, `
		SELECT id, task_id, round, mutant, location, edit, verdict, LENGTH(CAST(evidence AS BLOB)), created_at
		FROM mutation_runs`+where+mutationRunsOrder+lim, append(args, limArgs...), scanMutationRunManifest)
	if err != nil {
		return nil, 0, err
	}
	return runs, total, nil
}

// scanMutationRunManifest reads one row (id, task_id, round, mutant,
// location, edit, verdict, evidence_bytes, created_at order) into a
// MutationRunManifest.
func scanMutationRunManifest(row rowScanner) (MutationRunManifest, error) {
	var m MutationRunManifest
	err := row.Scan(&m.ID, &m.TaskID, &m.Round, &m.Mutant, &m.Location, &m.Edit, &m.Verdict,
		&m.EvidenceBytes, &m.CreatedAt)
	return m, err
}

// scanBriefAddendumManifest reads one row (seq, text_bytes, created_at
// order) into a BriefAddendumManifest.
func scanBriefAddendumManifest(row rowScanner) (BriefAddendumManifest, error) {
	var a BriefAddendumManifest
	err := row.Scan(&a.Seq, &a.TextBytes, &a.CreatedAt)
	return a, err
}

// BriefAddendaManifest is BriefAddenda without the addendum text.
func (s *Store) BriefAddendaManifest(ctx context.Context, id int64) ([]BriefAddendumManifest, error) {
	return queryAll(ctx, s.db,
		`SELECT seq, LENGTH(CAST(text AS BLOB)), created_at
		 FROM brief_addenda WHERE task_id = ? ORDER BY seq`, []any{id}, scanBriefAddendumManifest)
}
