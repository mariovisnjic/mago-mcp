-- 0008_scope: the risk-scaled checker roster. The closing step declares the
-- lane's diff shape (verbatim `git diff --numstat` — the server stays
-- git-blind, it receives facts and derives from them), the server records
-- the derived roster, and a round then needs exactly that roster's reports.
-- The roster is STORED, not recomputed at close, so a later change to the
-- derivation rules can never rewrite what a recorded round required. The
-- newest declaration at the task's CURRENT head wins (the drift_checks
-- precedent); no declaration — or a stale one after the head moved — means
-- the full three-checker roster, the fail-safe.

CREATE TABLE review_scopes (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    stage_log_id INTEGER NOT NULL,
    class        TEXT NOT NULL CHECK (class IN ('docs-only', 'small', 'full')),
    why          TEXT NOT NULL,
    declared     TEXT NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE review_scope_checkers (
    scope_id INTEGER NOT NULL REFERENCES review_scopes(id),
    checker  TEXT NOT NULL CHECK (checker IN ('security', 'validity', 'coverage')),
    PRIMARY KEY (scope_id, checker)
);

-- Swap the decision-freshness trigger from the hard-coded three to the
-- recorded roster. With a scope declared at the decision's head, every one
-- of ITS checkers must have reported at that head; without one, the original
-- rule (all three) holds. The stale-head refusal is unchanged.
DROP TRIGGER review_decisions_fresh_reports;
CREATE TRIGGER review_decisions_fresh_reports
BEFORE INSERT ON review_decisions
FOR EACH ROW
WHEN NEW.stage_log_id <> (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.task_id)
  OR CASE WHEN EXISTS (SELECT 1 FROM review_scopes s
                       WHERE s.task_id = NEW.task_id AND s.stage_log_id = NEW.stage_log_id)
     THEN EXISTS (
         SELECT 1 FROM review_scope_checkers sc
         WHERE sc.scope_id = (SELECT MAX(id) FROM review_scopes s
                              WHERE s.task_id = NEW.task_id AND s.stage_log_id = NEW.stage_log_id)
           AND sc.checker NOT IN (SELECT checker FROM review_reports r
                                  WHERE r.task_id = NEW.task_id AND r.round = NEW.round
                                    AND r.stage_log_id = NEW.stage_log_id))
     ELSE (SELECT COUNT(DISTINCT checker) FROM review_reports
           WHERE task_id = NEW.task_id AND round = NEW.round
             AND stage_log_id = NEW.stage_log_id) < 3
     END
BEGIN
    SELECT RAISE(ABORT, 'review gate: a decision needs every required checker''s report on the current code');
END;
