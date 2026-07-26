-- 0019_verify: the verify gate — mago's first OBSERVED-evidence gate. Every
-- prior gate (the drift check + the security/validity/coverage checkers) only
-- REASONS about code; none require the built artifact to be RUN, so a 'pass'
-- conflates "read it, looks right" with "ran it, observed it work" (the
-- minesweeper file:// escape: a game broken on open shipped through a clean
-- 3/3 review because no seat launched it). A verify run records the observation
-- the author performed at a declared TIER, with verbatim evidence and a
-- residual of what was NOT observed; a passing verify at the task's CURRENT
-- stage head is required to ship and to complete.
--
-- Head-pinned exactly like the drift check (0006): the NEWEST verify at
-- MAX(stage_log.id) is what gates — a re-run at the same head supersedes, and
-- any stage move makes the old run stale by moving the head. Plain CREATE TABLE
-- + CREATE TRIGGER, no table rebuild, so none of 0005's rebuild hazards apply.
--
-- Increment 1 scope: a passing verify is REQUIRED to ship/complete; the tier is
-- free-declared. The scope-derived tier FLOOR (which tier a diff class requires)
-- and per-criterion provenance are deliberately later increments.
--
-- SINGLE-SOURCE CONSTRAINT (the 0013 precedent): the verify-pass predicate now
-- lives in FOUR expressions — the two triggers below, and verifyPassAt +
-- VerifyPassCurrent (Go). Any change to the verify contract must replace ALL
-- four in one migration + one Go change; a partial update silently splits the
-- gate.

CREATE TABLE verify_runs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    stage_log_id INTEGER NOT NULL,
    tier         TEXT NOT NULL CHECK (tier IN ('delivery', 'slice', 'static', 'na')),
    evidence     TEXT NOT NULL,
    residual     TEXT NOT NULL,
    verdict      TEXT NOT NULL CHECK (verdict IN ('pass', 'fail')),
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

-- The ship gate: a ship decision may only land while the newest verify at the
-- task's CURRENT stage head is a pass. CloseReview checks this first for a
-- friendly refusal; this trigger makes ship-before-verify unrepresentable
-- (0006's review_reports_need_drift_pass is the precedent). Only 'ship' is
-- gated — a 'revise' decision means more work, no observation required.
CREATE TRIGGER review_decisions_need_verify
BEFORE INSERT ON review_decisions
FOR EACH ROW
WHEN NEW.decision = 'ship'
 AND COALESCE((SELECT verdict FROM verify_runs
               WHERE task_id = NEW.task_id
                 AND stage_log_id = (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.task_id)
               ORDER BY id DESC LIMIT 1), '') <> 'pass'
BEGIN
    SELECT RAISE(ABORT, 'verify gate: shipping needs a passing verify run on the current code (verify after green)');
END;

-- The completion gate: the sibling of tasks_completion_drift_gate (0013). A
-- verify fail re-recorded after a legitimate ship (no stage move) blocks task
-- completion until a superseding pass; the newest verdict at the current head
-- wins. One additive BEFORE UPDATE trigger — tasks_review_gate stays untouched.
CREATE TRIGGER tasks_completion_verify_gate
BEFORE UPDATE OF status ON tasks
FOR EACH ROW
WHEN NEW.status = 'completed' AND OLD.status <> 'completed'
 AND COALESCE((SELECT verdict FROM verify_runs
               WHERE task_id = NEW.id
                 AND stage_log_id = (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.id)
               ORDER BY id DESC LIMIT 1), '') <> 'pass'
BEGIN
    SELECT RAISE(ABORT, 'verify gate: completion needs a passing verify run on the current code (verify after the last stage change)');
END;
