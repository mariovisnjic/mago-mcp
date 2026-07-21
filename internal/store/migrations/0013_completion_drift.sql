-- 0013_completion_drift: the drift verdict joins completion freshness. Task
-- 18 made a drift fail block review_consolidate and review_close (the newest
-- drift verdict at the current head is operative); this closes the symmetric
-- window one step later — the completion gate (tasks_review_gate) accepted a
-- ship-at-current-head but never consulted drift, so a drift fail re-recorded
-- AFTER a legitimate ship (no stage move) still let task_update complete the
-- task while its operative drift verdict said the code drifted from the brief
-- (task 18's round-1 security finding). One additive BEFORE UPDATE trigger —
-- the 0011 guard-trigger precedent, so tasks_review_gate stays untouched and
-- this refusal names its own missing piece: completion is refused while the
-- newest drift check at the task's current head is not a pass. A superseding
-- drift pass re-run unblocks it (newest verdict wins).
--
-- SINGLE-SOURCE CONSTRAINT: the drift-pass predicate now lives in SIX
-- expressions — 0006's review_reports_need_drift_pass, 0011's two triggers,
-- driftPassAt and DriftPassCurrent (Go), and this trigger. Any change to the
-- drift contract must replace ALL of them in one migration + one Go change;
-- a partial update silently splits the gate.

CREATE TRIGGER tasks_completion_drift_gate
BEFORE UPDATE OF status ON tasks
FOR EACH ROW
WHEN NEW.status = 'completed' AND OLD.status <> 'completed'
 AND COALESCE((SELECT verdict FROM drift_checks
               WHERE task_id = NEW.id
                 AND stage_log_id = (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.id)
               ORDER BY id DESC LIMIT 1), '') <> 'pass'
BEGIN
    SELECT RAISE(ABORT, 'drift gate: completion requires a passing drift check on the current code (drift_check after the last stage change)');
END;
