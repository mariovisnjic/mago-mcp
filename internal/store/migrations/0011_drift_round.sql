-- 0011_drift_round: the drift verdict joins the round's freshness. Step 10
-- gated review REPORTS on a passing drift check (0006), but a drift FAIL
-- re-recorded at the same head AFTER the reports left the consolidation and
-- the decision unguarded — a round could ship while its operative drift
-- verdict said the code drifted from the brief (task 16's round-2 security
-- finding). These two triggers extend 0006's exact predicate to the other
-- round writers: the NEWEST drift check at the task's CURRENT head must be
-- a pass. A superseding pass re-run unblocks (newest verdict wins, the
-- drift_checks contract); the report pile is unchanged by drift re-runs, so
-- an existing consolidation becomes operative again — its watermark still
-- matches. RecordConsolidation and CloseReview check first for a friendly
-- refusal; these make the writes unrepresentable.

CREATE TRIGGER review_consolidations_need_drift_pass
BEFORE INSERT ON review_consolidations
FOR EACH ROW
WHEN COALESCE((SELECT verdict FROM drift_checks
               WHERE task_id = NEW.task_id
                 AND stage_log_id = (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.task_id)
               ORDER BY id DESC LIMIT 1), '') <> 'pass'
BEGIN
    SELECT RAISE(ABORT, 'drift gate: a consolidation needs a passing drift check on the current code (drift_check, then re-run the seat)');
END;

CREATE TRIGGER review_decisions_need_drift_pass
BEFORE INSERT ON review_decisions
FOR EACH ROW
WHEN COALESCE((SELECT verdict FROM drift_checks
               WHERE task_id = NEW.task_id
                 AND stage_log_id = (SELECT COALESCE(MAX(id), 0) FROM stage_log WHERE task_id = NEW.task_id)
               ORDER BY id DESC LIMIT 1), '') <> 'pass'
BEGIN
    SELECT RAISE(ABORT, 'drift gate: a decision needs a passing drift check on the current code (drift_check before review_close)');
END;
