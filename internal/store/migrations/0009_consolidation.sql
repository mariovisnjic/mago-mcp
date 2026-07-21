-- 0009_consolidation: the consolidator seat. Once every required checker of
-- the round has reported, a fourth agent reads the verbatim reports, applies
-- the false-positive screen, and records a proposed decision (ship|revise)
-- with its synthesis. review_close is then refused until the current round
-- has a consolidation that is the LAST WORD on the round — recorded at the
-- current stage head AND after every report it synthesized. Freshness is
-- therefore double-keyed, unlike the drift_checks precedent: a drift check's
-- input (the code) is fully keyed by the stage head, but the consolidator's
-- input (the report pile) can grow within one head — so the row carries a
-- reports_head watermark (MAX(review_reports.id) for the round at that head,
-- computed by the server in the same transaction), and a consolidation whose
-- watermark trails the pile is superseded exactly like one whose head moved
-- (the round-1 validity finding on this very feature). A re-run at the same
-- head supersedes; any stage move or later report voids.

CREATE TABLE review_consolidations (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    round        INTEGER NOT NULL,
    proposal     TEXT NOT NULL CHECK (proposal IN ('ship', 'revise')),
    report       TEXT NOT NULL,
    stage_log_id INTEGER NOT NULL,
    reports_head INTEGER NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (datetime('now')),
    CHECK (reports_head > 0)
);

-- Ordering gate: the consolidator reads the reports, so it may only record
-- once every required checker reported at the current head, and its
-- reports_head must equal the actual MAX(review_reports.id) for the round at
-- that head — the watermark is computed, never trusted from the caller. The
-- roster CASE mirrors 0008's review_decisions_fresh_reports — a scope
-- declared at the head reduces the roster, no declaration means all three
-- (the fail-safe). RecordConsolidation checks the roster first for a
-- friendly refusal; this trigger makes a premature or forged consolidation
-- unrepresentable.
CREATE TRIGGER review_consolidations_fresh_reports
BEFORE INSERT ON review_consolidations
FOR EACH ROW
WHEN NEW.stage_log_id <> (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.task_id)
  OR NEW.reports_head <> (SELECT COALESCE(MAX(id), 0) FROM review_reports
                          WHERE task_id = NEW.task_id AND round = NEW.round
                            AND stage_log_id = NEW.stage_log_id)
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
    SELECT RAISE(ABORT, 'consolidation gate: the consolidator reads every required checker''s report on the current code first, and its watermark is computed, not declared');
END;

-- Close gate: a decision needs the consolidator's proposal to be the last
-- word for its round — the newest consolidation at (task, round, head) must
-- carry a watermark equal to the round's current MAX(review_reports.id) at
-- that head; a report that landed after the synthesis (pass or fail, on- or
-- off-roster) supersedes it and forces a re-run. Separate from 0008's
-- review_decisions_fresh_reports so each refusal names its own missing
-- piece. CloseReview checks this first for a friendly refusal; this trigger
-- makes a decision over a missing or superseded consolidation
-- unrepresentable.
CREATE TRIGGER review_decisions_need_consolidation
BEFORE INSERT ON review_decisions
FOR EACH ROW
WHEN COALESCE((SELECT c.reports_head FROM review_consolidations c
               WHERE c.task_id = NEW.task_id AND c.round = NEW.round
                 AND c.stage_log_id = NEW.stage_log_id
               ORDER BY c.id DESC LIMIT 1), -1)
  <> (SELECT COALESCE(MAX(id), 0) FROM review_reports
      WHERE task_id = NEW.task_id AND round = NEW.round
        AND stage_log_id = NEW.stage_log_id)
BEGIN
    SELECT RAISE(ABORT, 'review gate: a decision needs the consolidator''s proposal over the round''s current reports (review_consolidate before review_close; a later report voids it)');
END;
