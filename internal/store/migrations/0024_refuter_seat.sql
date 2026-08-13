-- 0024_refuter_seat: the REFUTER — a fourth review-swarm checker (task 114),
-- spawned with a purely adversarial framing ("this code has a bug; find it")
-- alongside security / validity / coverage on every roster containing a code
-- seat. Three CHECKs enumerate the seat vocabulary — review_reports.checker
-- (0004), review_scope_checkers.checker (0008) and findings.seat (0020) —
-- and SQLite cannot ALTER a CHECK, so each table rebuilds per the 0005/0015
-- precedent: _new + copy + drop + rename, run with foreign_keys off and a
-- foreign_key_check before commit (see store.go: Open/migrate). Ids copy
-- explicitly, so the AUTOINCREMENT sequences continue where they were.
--
-- Trigger hazards, per 0015's documentation:
--   * review_reports_need_drift_pass (0006) is ON review_reports — DROP
--     TABLE takes it silently; recreate it verbatim after the swap.
--   * review_decisions_fresh_reports (0015), review_consolidations_
--     fresh_reports (0015) and review_decisions_need_consolidation (0009)
--     SELECT from review_reports / review_scope_checkers, and ALTER TABLE
--     RENAME reparses every trigger body — which fails while a table is
--     mid-swap ("no such table"). Drop all three before the swaps, recreate
--     them after.
--   * findings has no triggers on or reading it (0020's deliberate rule), so
--     its rebuild carries no trigger work.
--
-- One deliberate NON-verbatim recreation: both fresh_reports triggers carry
-- an ELSE fallback counting DISTINCT checkers when no scope was declared —
-- the DB mirror of "no declaration means the full roster". The full roster is
-- now four seats, so the fallback moves `< 3` → `< 4`; leaving either at 3
-- would let a raw three-seat consolidation or decision land while the Go
-- fail-safe (requiredRoster) demands four. With the CHECK widened to exactly
-- four names, COUNT(DISTINCT checker) < 4 is exact.

DROP TRIGGER review_decisions_fresh_reports;
DROP TRIGGER review_consolidations_fresh_reports;
DROP TRIGGER review_decisions_need_consolidation;

-- Rebuild 1: review_reports — the checker CHECK gains 'refuter' (0004 shape
-- otherwise unchanged, UNIQUE included).
CREATE TABLE review_reports_new (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    round        INTEGER NOT NULL,
    checker      TEXT NOT NULL CHECK (checker IN ('security', 'validity', 'coverage', 'refuter')),
    verdict      TEXT NOT NULL CHECK (verdict IN ('pass', 'fail')),
    report       TEXT NOT NULL,
    stage_log_id INTEGER NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (task_id, round, checker, stage_log_id)
);

INSERT INTO review_reports_new (id, task_id, round, checker, verdict, report, stage_log_id, created_at)
SELECT id, task_id, round, checker, verdict, report, stage_log_id, created_at
FROM review_reports;

DROP TABLE review_reports;
ALTER TABLE review_reports_new RENAME TO review_reports;

-- Rebuild 2: review_scope_checkers — the checker CHECK gains 'refuter' (0008
-- shape otherwise unchanged; the FK to review_scopes is held by name and
-- points at the same table after the rename).
CREATE TABLE review_scope_checkers_new (
    scope_id INTEGER NOT NULL REFERENCES review_scopes(id),
    checker  TEXT NOT NULL CHECK (checker IN ('security', 'validity', 'coverage', 'refuter')),
    PRIMARY KEY (scope_id, checker)
);

INSERT INTO review_scope_checkers_new (scope_id, checker)
SELECT scope_id, checker
FROM review_scope_checkers;

DROP TABLE review_scope_checkers;
ALTER TABLE review_scope_checkers_new RENAME TO review_scope_checkers;

-- Rebuild 3: findings — the seat CHECK gains 'refuter' (0020 shape otherwise
-- unchanged, all three table CHECKs included).
CREATE TABLE findings_new (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id     INTEGER NOT NULL REFERENCES tasks(id),
    round       INTEGER NOT NULL DEFAULT 0,   -- provenance; 0 = raised outside a round
    seat        TEXT NOT NULL CHECK (seat IN ('security', 'validity', 'coverage', 'refuter',
                                              'drift', 'consolidator', 'verify', 'author')),
    title       TEXT NOT NULL,
    narrative   TEXT NOT NULL,                -- the narrated failure: "X happens, then Y breaks"
    citation    TEXT NOT NULL,                -- file:line
    class       TEXT NOT NULL CHECK (class IN ('defect', 'latent-note')),
    required    INTEGER NOT NULL DEFAULT 0 CHECK (required IN (0, 1)),
    status      TEXT NOT NULL DEFAULT 'open'
                CHECK (status IN ('open', 'resolved', 'withdrawn')),
    resolution  TEXT NOT NULL DEFAULT '',     -- what closed it: a task id, a commit subject, or the withdrawal reason
    resolved_by INTEGER REFERENCES tasks(id),
    resolved_at TEXT,
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    -- No bare status flip: leaving 'open' carries the evidence that closed it.
    CHECK (status = 'open' OR resolution <> ''),
    -- A required item is what a review_close(revise) demanded, so it belongs to
    -- that round; round 0 would make it uncheckable by the next round's query.
    CHECK (required = 0 OR round > 0)
);

INSERT INTO findings_new (id, task_id, round, seat, title, narrative, citation, class,
                          required, status, resolution, resolved_by, resolved_at, created_at)
SELECT id, task_id, round, seat, title, narrative, citation, class,
       required, status, resolution, resolved_by, resolved_at, created_at
FROM findings;

DROP TABLE findings;
ALTER TABLE findings_new RENAME TO findings;

-- Verbatim from 0006 (dropped with the old review_reports above): a review
-- report may only land while the newest drift check at the task's CURRENT
-- stage head is a pass.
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

-- From 0015, with the fallback at four: with a scope declared at the
-- decision's head, every one of ITS checkers must have reported at that
-- head; without one, the original rule — now all FOUR seats — holds. The
-- stale-head refusal is unchanged.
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
             AND stage_log_id = NEW.stage_log_id) < 4
     END
BEGIN
    SELECT RAISE(ABORT, 'review gate: a decision needs every required checker''s report on the current code');
END;

-- From 0015, with the fallback at four: the consolidator may only record once
-- every required checker reported at the current head, and its reports_head
-- must equal the actual MAX(review_reports.id) for the round at that head.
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
             AND stage_log_id = NEW.stage_log_id) < 4
     END
BEGIN
    SELECT RAISE(ABORT, 'consolidation gate: the consolidator reads every required checker''s report on the current code first, and its watermark is computed, not declared');
END;

-- Verbatim from 0009 (dropped above for the reparse hazard): a decision needs
-- the consolidator's proposal to be the last word for its round — the newest
-- consolidation at (task, round, head) must carry a watermark equal to the
-- round's current MAX(review_reports.id) at that head.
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
