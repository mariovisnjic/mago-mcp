-- 0006_drift: the drift check between green and the verifiers — a cheap pass
-- (criteria coverage vs the brief, scope, test fidelity) recorded per stage
-- head, so checker effort is never spent on code that drifted from the brief.
-- The NEWEST check at the task's CURRENT head is what gates: a re-run at the
-- same head supersedes (a wrong verdict never wedges the task into a fake TDD
-- cycle), and any stage move makes the old check stale by moving the head.
-- Plain CREATE TABLE + CREATE TRIGGER — no table rebuild, so none of 0005's
-- rebuild hazards apply here.

CREATE TABLE drift_checks (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    stage_log_id INTEGER NOT NULL,
    verdict      TEXT NOT NULL CHECK (verdict IN ('pass', 'fail')),
    report       TEXT NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

-- The gate: a review report may only land while the newest drift check at the
-- task's CURRENT stage head is a pass. RecordReview checks this first for a
-- friendly refusal; this trigger makes review-before-drift unrepresentable
-- (0004's review_decisions_fresh_reports is the precedent).
CREATE TRIGGER review_reports_need_drift_pass
BEFORE INSERT ON review_reports
FOR EACH ROW
WHEN COALESCE((SELECT verdict FROM drift_checks
               WHERE task_id = NEW.task_id
                 AND stage_log_id = (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.task_id)
               ORDER BY id DESC LIMIT 1), '') <> 'pass'
BEGIN
    SELECT RAISE(ABORT, 'drift gate: a review report needs a passing drift check on the current code (drift_check after green)');
END;
