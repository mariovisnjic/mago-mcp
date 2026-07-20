-- 0004_review: the review gate that closes a task. After green, a closing
-- step gathers three checker reports — security, validity, and coverage
-- (checked against the task's brief: the initial ask or ticket text) — and
-- records a ship/revise decision. Completion requires the latest decision to
-- be 'ship'. That rule spans tables, which a column CHECK cannot express, so
-- it lives in a trigger — still enforced by the database, not by convention.

-- The initial ask / ticket text the coverage checker reviews against.
ALTER TABLE tasks ADD COLUMN brief TEXT NOT NULL DEFAULT '';

-- stage_log_id pins each report to the stage head it reviewed: only reports
-- at the CURRENT head count toward closing a round, so code that moves after
-- a report simply un-counts it (the checker re-reports on the new code; the
-- stale row stays for audit). One report per checker per round PER HEAD; the
-- superseding re-report is a new row, a true duplicate is refused.
CREATE TABLE review_reports (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    round        INTEGER NOT NULL,
    checker      TEXT NOT NULL CHECK (checker IN ('security', 'validity', 'coverage')),
    verdict      TEXT NOT NULL CHECK (verdict IN ('pass', 'fail')),
    report       TEXT NOT NULL,
    stage_log_id INTEGER NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (task_id, round, checker, stage_log_id)
);

-- stage_log_id pins a decision to the stage_log head it was made at: the
-- completion gate below accepts a ship only while that head is still current,
-- so any task_advance AFTER a ship voids it — new code needs a fresh round.
CREATE TABLE review_decisions (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    round        INTEGER NOT NULL,
    decision     TEXT NOT NULL CHECK (decision IN ('ship', 'revise')),
    notes        TEXT NOT NULL DEFAULT '',
    stage_log_id INTEGER NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

-- The gate itself: flipping a task to completed requires its latest review
-- decision to be a 'ship' made at the CURRENT stage head. BEFORE UPDATE, so
-- an illegal write never lands. Tasks completed before this migration keep
-- their status untouched (the trigger only fires on new completions).
CREATE TRIGGER tasks_review_gate
BEFORE UPDATE OF status ON tasks
FOR EACH ROW
WHEN NEW.status = 'completed' AND OLD.status <> 'completed'
 AND NOT EXISTS (
     SELECT 1 FROM review_decisions d
     WHERE d.task_id = NEW.id
       AND d.id = (SELECT MAX(id) FROM review_decisions WHERE task_id = NEW.id)
       AND d.decision = 'ship'
       AND d.stage_log_id = COALESCE((SELECT MAX(id) FROM stage_log WHERE task_id = NEW.id), 0)
 )
BEGIN
    SELECT RAISE(ABORT, 'review gate: completion requires a ship decision on the current code (review_close after the last stage change)');
END;

-- Backstop for the close path itself: a decision must be pinned to the
-- CURRENT stage head and rest on all three checkers' reports at that same
-- head. CloseReview checks this first for a friendly refusal; this trigger
-- makes a decision over stale (or missing) reports unrepresentable. The 3
-- mirrors the checker roster in the review_reports CHECK above.
CREATE TRIGGER review_decisions_fresh_reports
BEFORE INSERT ON review_decisions
FOR EACH ROW
WHEN NEW.stage_log_id <> (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.task_id)
  OR (SELECT COUNT(DISTINCT checker) FROM review_reports
      WHERE task_id = NEW.task_id AND round = NEW.round
        AND stage_log_id = NEW.stage_log_id) < 3
BEGIN
    SELECT RAISE(ABORT, 'review gate: a decision needs all three checker reports on the current code');
END;
