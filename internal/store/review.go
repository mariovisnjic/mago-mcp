package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ReviewReport is one checker's report in one review round. StageLogID is the
// stage head the checker reviewed — only reports at the task's CURRENT head
// count toward closing the round, so code that moves after a report simply
// un-counts it (the stale row stays for audit; the checker re-reports). ID is
// the row id — the pile watermark consolidations sign (reports_head).
type ReviewReport struct {
	ID         int64  `json:"id"`
	Round      int    `json:"round"`
	Checker    string `json:"checker"`
	Verdict    string `json:"verdict"`
	Report     string `json:"report"`
	StageLogID int64  `json:"stage_log_id"`
	CreatedAt  string `json:"created_at"`
	// The read-path freshness flag (manifest.go): task_read sets it, nothing else does.
	Freshness
}

// ReviewDecision is the closing step's verdict on one review round.
// StageLogID is the stage_log head the decision was made at — the completion
// gate honors a ship only while that head is still the task's latest.
//
// TerminationRule and RoundCommit are the round's CONTEXT (task 148, migration
// 0029), each "" when this close declared none. Neither carries omitempty,
// unlike Notes above: the manifest twin's key set is compared against this shape
// (tests/manifest_parity_test.go), so a key that vanishes on an empty value
// would break parity on exactly the rows where both are empty — the common case.
// It is also Dispatch.Tokens' reasoning, that an absence is better made visible
// than inferred from a missing key.
type ReviewDecision struct {
	Round           int    `json:"round"`
	Decision        string `json:"decision"`
	Notes           string `json:"notes,omitempty"`
	TerminationRule string `json:"termination_rule"`
	RoundCommit     string `json:"round_commit"`
	StageLogID      int64  `json:"stage_log_id"`
	CreatedAt       string `json:"created_at"`
}

// DefaultTerminationRule is the severity floor a review chain runs under until a
// review_close records one of its own. Task 139 ran five rounds because its floor
// was invented ad hoc by the round-4 consolidator; stated from round 1, each
// round's consolidator judges new findings against it instead of re-deriving
// ship/revise philosophy from scratch.
//
// ONE constant, substituted in ONE place (RoundMeta.EffectiveRule below) and
// consumed by review_scope's reply, review_close's revise hint and task_read's
// anchor. Restated in a jsonschema tag or a tool description it would drift from
// the text actually returned — tools.greenCloseProtocol is the same constant for
// the same reason.
// The wording avoids naming a round NUMBER and avoids the phrase "this/that
// round". That is not stylistic: the text is appended to review_close's revise
// hint, and tests/findings_test.go's TestReviseCloseDescribesTheQueryItActually
// Names scans that whole string for a round-scoping claim, because the
// finding_list pointer beside it is NOT round-scoped and must never read as if
// it were. Prose added to a shared `next` inherits its guards.
const DefaultTerminationRule = "No termination rule was recorded for this task; this default floor applies until " +
	"review_close(termination_rule=...) records one. Once a first review round has closed, a NEW finding is " +
	"recorded as a latent note (finding_record) rather than fixed when it is pessimistic-direction (it fails " +
	"safe — more review, a wider roster, a refusal where a pass was possible), cosmetic (naming, comment " +
	"wording, a style the sibling code does not follow either), or requires a NARROWER interleaving than the " +
	"last confirmed defect on this task. Everything else keeps the standing triage line: reachable by input " +
	"that honours the contract -> revise; reachable only by input that contradicts it -> latent note, ship."

// RoundMeta is the per-round context a close may carry: free (rule) and opaque
// (commit) text the server records verbatim, never parses, and never gates on.
//
// A STRUCT rather than two more positional strings on CloseReview, which already
// takes two adjacent free-text ones: four in a row is a silent-swap hazard, and a
// swapped pair here would store a paragraph of prose as the commit hash and then
// interpolate it into a git command suggested to a human. Named at every call
// site, the swap is unrepresentable.
//
// This is the WRITE shape — one close's declarations. The READ of the same two
// fields resolves differently: see activeRoundMeta, which returns the newest
// NON-EMPTY value of each column rather than any single row's pair.
type RoundMeta struct {
	// TerminationRule is the severity floor for the rest of the chain; "" means
	// this close declared none, which KEEPS whatever is already on record.
	TerminationRule string
	// RoundCommit is the lane commit capturing this round's code state, recorded
	// by the LEAD — mago never runs git and never verifies it.
	RoundCommit string
}

// ActiveRoundMeta is the RESOLVED view of a task's round metadata — what
// activeRoundMeta reads back, as opposed to what one close wrote. It embeds
// RoundMeta so EffectiveRule serves both, and adds the one fact only a read can
// know: WHICH round's close recorded the commit.
//
// A distinct type rather than two more fields on RoundMeta, because RoundMeta is
// the WRITE shape passed into CloseReview: a resolved-only field sitting on it
// would be silently ignored by the INSERT, which is a trap for the next caller
// that sets it.
type ActiveRoundMeta struct {
	RoundMeta
	// RoundCommitRound is the round whose close recorded RoundCommit; 0 when no
	// close ever recorded one. It is what makes the round >= 2 guidance's
	// attribution TRUE on the sticky path — the sticky read can reach back past
	// the previous close, so the current round minus one is not the answer
	// (finding 258), and the gap is itself worth telling a lead: a boundary two
	// rounds back means the delta covers two rounds of work.
	RoundCommitRound int
}

// EffectiveRule is the ONE place the default substitutes for an undeclared rule.
// review_scope and task_read both resolve through it, so the two surfaces can
// never disagree about which floor is in force — which is the whole value of
// recording one. A thin wrapper over EffectiveRuleWithSource for callers that
// only need the resolved text.
func (m RoundMeta) EffectiveRule() string {
	rule, _ := m.EffectiveRuleWithSource()
	return rule
}

// EffectiveRuleWithSource is EffectiveRule plus the one fact its plain string
// return discards: whether TerminationRule was actually RECORDED by a close,
// as opposed to the returned text being the substituted default. A caller
// deciding the pointer-vs-full-echo branch (review_scope, task_read,
// review_close's revise `next`) needs this, not content equality against
// DefaultTerminationRule — that comparison misclassifies a caller who
// explicitly records a termination_rule byte-identical to the default text as
// "never recorded" (task 156 round 2, TestExplicitlyRecordedDefaultTextIsFencedNotPointered).
func (m RoundMeta) EffectiveRuleWithSource() (rule string, recorded bool) {
	if m.TerminationRule != "" {
		return m.TerminationRule, true
	}
	return DefaultTerminationRule, false
}

// reviewOpenTask loads the status/stage guards shared by the review writers:
// the task must exist, be open, and have finished its TDD cycle (green).
func reviewOpenTask(ctx context.Context, tx *sql.Tx, id int64) error {
	var status, stage string
	err := tx.QueryRowContext(ctx, `SELECT status, stage FROM tasks WHERE id = ?`, id).Scan(&status, &stage)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status == "completed" || status == "abandoned" {
		return ErrTaskClosed
	}
	if stage != "green" {
		return ErrNotGreen
	}
	return nil
}

// currentRound derives the round in progress: one more than the number of
// closed rounds. Nothing stores a "current round" — it is always computable.
func currentRound(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	var closed int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM review_decisions WHERE task_id = ?`, id).Scan(&closed); err != nil {
		return 0, err
	}
	return closed + 1, nil
}

// stageHead returns the id of the task's newest stage_log row (0 if none) —
// the freshness anchor reports and decisions are pinned to.
func stageHead(ctx context.Context, tx *sql.Tx, id int64) (int64, error) {
	var head int64
	err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = ?`, id).Scan(&head)
	return head, err
}

// missingCheckers returns the REQUIRED checkers (in roster order) without a
// report in the given round AT the given stage head — a report on
// since-changed code counts as missing, which is what forces re-review. The
// required roster is the newest review_scope declaration at the head, or all
// of ValidCheckers when none was declared (the fail-safe).
func missingCheckers(ctx context.Context, tx *sql.Tx, id int64, round int, head int64) ([]string, error) {
	roster, err := requiredRoster(ctx, tx, id, head)
	if err != nil {
		return nil, err
	}

	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT checker FROM review_reports WHERE task_id = ? AND round = ? AND stage_log_id = ?`, id, round, head)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	reported := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		reported[c] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	missing := []string{}
	for _, c := range roster {
		if !reported[c] {
			missing = append(missing, c)
		}
	}
	return missing, nil
}

// RecordReview stores one checker's report for the current round. It returns
// the round it landed in and which checkers are still missing from that round.
// Refused when the task is closed (ErrTaskClosed), not yet green (ErrNotGreen),
// still awaiting a passing drift check at the current head (ErrNoDriftPass),
// or on a true duplicate — same checker, same round, same stage head
// (ErrAlreadyReported). After the code moves, the same checker re-reports in
// the SAME round at the new head (superseding the stale row); a new round
// opens after each decision.
func (s *Store) RecordReview(ctx context.Context, id int64, checker, verdict, report string) (round int, missing []string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	if err := reviewOpenTask(ctx, tx, id); err != nil {
		return 0, nil, err
	}
	round, err = currentRound(ctx, tx, id)
	if err != nil {
		return 0, nil, err
	}
	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return 0, nil, err
	}

	// The drift gate: checker effort is only spent once the cheap pass
	// (criteria coverage vs the brief, scope, test fidelity) confirmed the
	// code at THIS head — the review_reports trigger backstops the same rule.
	passed, err := driftPassAt(ctx, tx, id, head)
	if err != nil {
		return 0, nil, err
	}
	if !passed {
		return 0, nil, ErrNoDriftPass
	}

	// Duplicate = same checker, same round, same head. A prior report at an
	// OLDER head is not a duplicate — it's stale, and this write supersedes it.
	var dup bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM review_reports WHERE task_id = ? AND round = ? AND checker = ? AND stage_log_id = ?)`,
		id, round, checker, head).Scan(&dup); err != nil {
		return 0, nil, err
	}
	if dup {
		return round, nil, fmt.Errorf("%w: %s in round %d", ErrAlreadyReported, checker, round)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO review_reports (task_id, round, checker, verdict, report, stage_log_id) VALUES (?, ?, ?, ?, ?, ?)`,
		id, round, checker, verdict, report, head); err != nil {
		return 0, nil, err
	}
	if missing, err = missingCheckers(ctx, tx, id, round, head); err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return round, missing, nil
}

// CloseReview records the closing step's decision for the current round.
// Refused while checker reports are missing (ErrReviewIncomplete; the missing
// roster is returned so the caller can act on it), while the round has no
// consolidation at the current head (ErrNoConsolidation — the decision rests
// on the consolidator's synthesis, not on the raw reports), or while the
// current head has no passing drift check (ErrNoDriftPass — the drift gate
// stays required through the close). On success it returns the consolidator's
// proposal so the close reply carries it. A 'ship' decision is what the
// completion gate in the DB looks for; 'revise' leaves the task open and the
// next report starts a fresh round.
//
// meta is the round's CONTEXT, written verbatim to this round's decision row and
// consulted by NO gate (task 148) — every refusal above is reached, or not,
// exactly as it was before the fields existed. activeRule comes back so the
// revise reply can state the floor now in force, which is not necessarily what
// this close passed: a close that omits the rule keeps the one already on record
// (activeRoundMeta), and the revise reply is the one message the next round's
// reader is guaranteed to see. It comes back as the RESOLVED ActiveRoundMeta,
// not a pre-resolved string, so a caller that needs to know whether the floor
// was actually recorded (vs. defaulted) can call its EffectiveRuleWithSource
// method rather than content-comparing the text against DefaultTerminationRule.
func (s *Store) CloseReview(ctx context.Context, id int64, decision, notes string, meta RoundMeta) (round int, missing []string, proposal string, activeRule ActiveRoundMeta, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}
	defer tx.Rollback() // no-op once Commit has succeeded

	if err := reviewOpenTask(ctx, tx, id); err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}
	round, err = currentRound(ctx, tx, id)
	if err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}
	head, err := stageHead(ctx, tx, id)
	if err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}

	// Only reports at the current head count — a report on since-changed code
	// reads as missing here, so the close is refused until the checker
	// re-reviews the code as it is now.
	if missing, err = missingCheckers(ctx, tx, id, round, head); err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}
	if len(missing) > 0 {
		return round, missing, "", ActiveRoundMeta{}, ErrReviewIncomplete
	}

	// The drift gate extends to the decision (task 18): a drift FAIL
	// re-recorded after the reports — or after the consolidation — blocks
	// the close until a re-run passes; the newest verdict at the head wins.
	// The review_decisions_need_drift_pass trigger backstops this.
	passed, err := driftPassAt(ctx, tx, id, head)
	if err != nil {
		return round, nil, "", ActiveRoundMeta{}, err
	}
	if !passed {
		return round, nil, "", ActiveRoundMeta{}, ErrNoDriftPass
	}

	// The consolidator seat: the newest proposal for this round at this head.
	// A consolidation from before the code last moved reads as missing, same
	// as a stale report — the seat re-runs on the code as it is now.
	proposal, err = consolidationAt(ctx, tx, id, round, head)
	if err != nil {
		return round, nil, "", ActiveRoundMeta{}, err
	}

	// Shipping over a fail verdict requires the acknowledgment on the record.
	// Only current-head reports are operative for the round's verdicts.
	if decision == "ship" && notes == "" {
		var anyFail bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM review_reports WHERE task_id = ? AND round = ? AND verdict = 'fail' AND stage_log_id = ?)`,
			id, round, head).Scan(&anyFail); err != nil {
			return 0, nil, "", ActiveRoundMeta{}, err
		}
		if anyFail {
			return round, nil, "", ActiveRoundMeta{}, ErrUnacknowledgedFail
		}
	}

	// The verify gate (task 52): a ship needs a passing verify run on the
	// current code — the observation, not just the reasoned review. Only 'ship'
	// is gated; revise means more work, no observation required. The
	// review_decisions_need_verify trigger backstops this.
	if decision == "ship" {
		verified, err := verifyPassAt(ctx, tx, id, head)
		if err != nil {
			return round, nil, "", ActiveRoundMeta{}, err
		}
		if !verified {
			return round, nil, "", ActiveRoundMeta{}, ErrNoVerifyPass
		}
	}

	// The re-round cap (task 108): review_close(revise) may not repeat without
	// limit. After reroundCap revise closes, the next 'revise' — the one that
	// would open another round — is refused unless notes record the human's
	// decision, mirroring the ship-only fail-ack gate above (app-level, no DB
	// trigger). Placed after the ship-only gates: 'ship' and 'revise' are
	// mutually exclusive, so this never fires on a ship, operative or later
	// voided. The count is task-global (every historical revise paid a full
	// panel) and filters decision='revise', so a ship — which persists but is
	// never a re-round — can never inflate it and trip the cap early. The count
	// is carried out typed so the tool layer can name it in the refusal.
	if decision == "revise" && notes == "" {
		var priorRevise int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM review_decisions WHERE task_id = ? AND decision = 'revise'`, id).Scan(&priorRevise); err != nil {
			return round, nil, "", ActiveRoundMeta{}, err
		}
		if priorRevise >= reroundCap {
			return round, nil, "", ActiveRoundMeta{}, &ReroundCapError{PriorRevise: priorRevise, Cap: reroundCap}
		}
	}

	// Pin the decision to the same head; the completion trigger honors a ship
	// only while this is still the task's latest stage_log row, and the
	// review_decisions_fresh_reports / review_decisions_need_consolidation
	// triggers backstop the checks above at the insert itself.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO review_decisions (task_id, round, decision, notes, stage_log_id, termination_rule, round_commit)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, round, decision, notes, head, meta.TerminationRule, meta.RoundCommit); err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}

	// Read AFTER the insert, so a close that declared a rule reports its own and
	// one that omitted it reports the rule it inherited — the reply states what
	// is in force from here, not what this call happened to pass.
	active, err := activeRoundMeta(ctx, tx, id)
	if err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, "", ActiveRoundMeta{}, err
	}
	return round, nil, proposal, active, nil
}

// activeRoundMeta is the task's ACTIVE round metadata: the newest NON-EMPTY
// value of each column, resolved independently per column. "" for a column no
// close has ever declared.
//
// STICKY, not last-row-wins, and that is the load-bearing choice. The obvious
// implementation reads the newest decision row and returns its pair — under which
// a close that merely OMITS the rule deletes it, invisibly, and the next
// consolidator cannot tell "no rule was ever set" from "a rule was set and
// dropped". That forgetting is precisely what the field exists to survive: task
// 139's floor was lost to exactly this, re-invented ad hoc in round 4 after four
// rounds had already been judged without it.
//
// The cost — a rule is REPLACED, never cleared — falls the safe way. Nothing
// gates on either field, so a stale floor is one the consolidator reads and can
// disagree with, where a vanished one is nothing at all. Nothing is overwritten
// either: each close's own value stays on its own row, so task_read's decision
// history still answers "when did the floor change, and to what".
//
// For round_commit "newest non-empty" IS "the previous round's snapshot" only
// when the previous close actually recorded one; otherwise it reaches further
// back, which yields a LARGER delta and therefore a WIDER roster — the direction
// DeriveScope already commits to. That reach is why RoundCommitRound exists: the
// hash alone cannot say WHICH close recorded it, and a message that guesses gets
// it wrong on exactly the sticky path the field exists to serve (finding 258).
//
// Two queries rather than one row: the columns are independent declarations, and
// a close that recorded a commit but no rule must not shadow an earlier rule.
func activeRoundMeta(ctx context.Context, tx *sql.Tx, id int64) (ActiveRoundMeta, error) {
	var a ActiveRoundMeta
	err := tx.QueryRowContext(ctx, `SELECT termination_rule FROM review_decisions
		 WHERE task_id = ? AND termination_rule <> '' ORDER BY id DESC LIMIT 1`, id).Scan(&a.TerminationRule)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ActiveRoundMeta{}, err
	}
	// The commit carries its ROUND out with it, from the same row — derived, never
	// guessed from the current round (0012's rule applied to a message).
	err = tx.QueryRowContext(ctx, `SELECT round_commit, round FROM review_decisions
		 WHERE task_id = ? AND round_commit <> '' ORDER BY id DESC LIMIT 1`, id).Scan(&a.RoundCommit, &a.RoundCommitRound)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ActiveRoundMeta{}, err
	}
	return a, nil // sql.ErrNoRows leaves the zero value, which already says "never declared"
}

// StageHead returns the id of the task's newest stage_log row (0 if none) —
// the freshness anchor reviews are pinned to. The dashboard uses it to tell
// current-round reports from stale ones; the in-transaction twin above serves
// the review writers.
func (s *Store) StageHead(ctx context.Context, id int64) (int64, error) {
	var head int64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = ?`, id).Scan(&head)
	return head, err
}

// ShipCurrent reports whether the task's latest review decision is a 'ship'
// pinned to the current stage head — the exact condition the completion
// trigger enforces; the tools layer asks first for a friendly refusal. The
// in-transaction twin below serves ReadAnchors, so the read path's ship anchor
// comes from the same snapshot as the head it is pinned to.
func (s *Store) ShipCurrent(ctx context.Context, id int64) (bool, error) {
	// ReadOnly is what keeps this DEFERRED under the DSN's _txlock=immediate, so a
	// read never takes the write lock. The flag is purely ADVISORY, verified: a
	// ReadOnly transaction accepted an INSERT, committed, and wrote the row, with no
	// error at any step. So a write added inside here would compile, run, and
	// silently reinstate the deferred read-then-write defect — move any writer added
	// here to a non-ReadOnly transaction.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // read-only; rollback is the cheap close

	return shipCurrent(ctx, tx, id)
}

// shipCurrent is the in-transaction twin of ShipCurrent — one expression, read in
// the caller's snapshot.
func shipCurrent(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	return decisionCurrent(ctx, tx, id, "ship")
}

// reviseCurrent reports whether the task's latest review decision is a 'revise'
// still pinned to the current stage head — the between-rounds window: the round
// closed asking for changes, and the loop-back to 'red' that implements them has
// not happened yet. It ARMS the pre-mortem gate in AdvanceStage and it is the
// window RecordPremortem accepts a write in, so the two can never disagree about
// when a pre-mortem is owed.
//
// It ARMS the gate; it does not IDENTIFY the revise. This predicate is true of
// the second consecutive revise exactly as it was of the first, because a revise
// close writes no stage_log row and both therefore stand at one head. Which
// revise is pending is the round's job (premortemAtHead), and conflating the two
// is what round 1 of task 142 shipped.
func reviseCurrent(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	return decisionCurrent(ctx, tx, id, "revise")
}

// decisionCurrent is the ONE expression both of the above read: the task's
// newest review decision, matching `decision`, and only while it still stands at
// the current stage head. Parameterised rather than copied — the drift predicate
// already lives in six copies and verify in four, and the 0013/0019 migration
// headers warn that updating one copy and not the rest silently splits the gate.
// A second hand-written EXISTS for 'revise' would have been the next instance of
// exactly that. The DB-side twin is the tasks_red_needs_premortem trigger
// (migrations/0026_premortem.sql), which restates it once more only because a
// trigger cannot call Go.
func decisionCurrent(ctx context.Context, tx *sql.Tx, id int64, decision string) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM review_decisions d
			WHERE d.task_id = ?1
			  AND d.id = (SELECT MAX(id) FROM review_decisions WHERE task_id = ?1)
			  AND d.decision = ?2
			  AND d.stage_log_id = COALESCE((SELECT MAX(id) FROM stage_log WHERE task_id = ?1), 0)
		)`, id, decision).Scan(&ok)
	return ok, err
}

// ReviewLog returns a task's review history — every report and every decision,
// each in the order they happened. The out-of-transaction sibling of reviewLog
// below, in the ShipCurrent / ReviewLogManifest shape: it opens the read
// transaction and CALLS the expression rather than restating it, so the signature
// the dashboard holds is untouched while ReadAnchors can read the same two queries
// inside its own snapshot.
func (s *Store) ReviewLog(ctx context.Context, id int64) ([]ReviewReport, []ReviewDecision, error) {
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

	return reviewLog(ctx, tx, id)
}

// scanReviewReport reads one row (id, round, checker, verdict, report,
// stage_log_id, created_at order) into a ReviewReport.
func scanReviewReport(row rowScanner) (ReviewReport, error) {
	var r ReviewReport
	err := row.Scan(&r.ID, &r.Round, &r.Checker, &r.Verdict, &r.Report, &r.StageLogID, &r.CreatedAt)
	return r, err
}

// scanReviewDecision reads one row (round, decision, notes, termination_rule,
// round_commit, stage_log_id, created_at order) into a ReviewDecision.
func scanReviewDecision(row rowScanner) (ReviewDecision, error) {
	var d ReviewDecision
	err := row.Scan(&d.Round, &d.Decision, &d.Notes, &d.TerminationRule, &d.RoundCommit, &d.StageLogID, &d.CreatedAt)
	return d, err
}

// reviewLog is the in-transaction twin: every report and every decision, read in
// the caller's snapshot. Reading the decisions HERE is what keeps the read path's
// `round` (COUNT of decisions + 1) from being a different observation than the
// decision rows returned beside it — the same reason reviewLogManifest exists.
func reviewLog(ctx context.Context, tx *sql.Tx, id int64) ([]ReviewReport, []ReviewDecision, error) {
	reports, err := queryAll(ctx, tx,
		`SELECT id, round, checker, verdict, report, stage_log_id, created_at FROM review_reports WHERE task_id = ? ORDER BY id`,
		[]any{id}, scanReviewReport)
	if err != nil {
		return nil, nil, err
	}

	decisions, err := queryAll(ctx, tx,
		`SELECT round, decision, notes, termination_rule, round_commit, stage_log_id, created_at
		 FROM review_decisions WHERE task_id = ? ORDER BY id`, []any{id}, scanReviewDecision)
	if err != nil {
		return nil, nil, err
	}
	return reports, decisions, nil
}
