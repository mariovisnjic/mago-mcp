-- 0015_leaf_scope: the leaf class (roadmap step 34). An additions-only code
-- diff — proven by a second declaration, verbatim `git diff --name-status
-- --no-renames` output, cross-checked against the numstat — touches no
-- existing file, so the security seat drops: class 'leaf', roster validity +
-- coverage. Widening the class CHECK and adding the name_status audit column
-- means rebuilding the table (0005 sets the rebuild precedent: _new + copy +
-- drop + rename, run with foreign_keys off and a foreign_key_check before
-- commit — see store.go: Open/migrate). Old rows copy over with '' — they
-- never declared a name_status.
--
-- References that must survive the swap:
--   * review_scope_checkers holds a FK to review_scopes(id). It is held by
--     name, so it points at the rebuilt table after the rename; the
--     harness's foreign_key_check proves no row was orphaned.
--   * No trigger is ON review_scopes, but the review_decisions_fresh_reports
--     (0008) and review_consolidations_fresh_reports (0009) triggers SELECT
--     from it — and ALTER TABLE RENAME reparses every trigger body, which
--     fails while review_scopes is mid-swap ("no such table"). So, per the
--     0005 precedent for tasks_review_gate: drop both triggers before the
--     swap and recreate them verbatim after it.

DROP TRIGGER review_decisions_fresh_reports;
DROP TRIGGER review_consolidations_fresh_reports;

CREATE TABLE review_scopes_new (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    stage_log_id INTEGER NOT NULL,
    class        TEXT NOT NULL CHECK (class IN ('docs-only', 'small', 'full', 'leaf')),
    why          TEXT NOT NULL,
    declared     TEXT NOT NULL,
    name_status  TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT INTO review_scopes_new (id, task_id, stage_log_id, class, why, declared, created_at)
SELECT id, task_id, stage_log_id, class, why, declared, created_at
FROM review_scopes;

DROP TABLE review_scopes;
ALTER TABLE review_scopes_new RENAME TO review_scopes;

-- Verbatim from 0008: with a scope declared at the decision's head, every
-- one of ITS checkers must have reported at that head; without one, the
-- original rule (all three) holds. The stale-head refusal is unchanged.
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

-- Verbatim from 0009: the consolidator may only record once every required
-- checker reported at the current head, and its reports_head must equal the
-- actual MAX(review_reports.id) for the round at that head.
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
