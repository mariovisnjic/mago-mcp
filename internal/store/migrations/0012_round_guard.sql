-- 0012_round_guard: the round is derived at the write, never trusted from
-- the caller. Every round-scoped trigger (0008's roster gate, 0009's
-- consolidation gates) keys on NEW.round as declared by the INSERT — safe
-- through the app layer, which computes the current round in-transaction,
-- but raw SQL could replay an already-closed round: a revise-closed round 1
-- still has its reports, a watermark-matching consolidation, and a drift
-- pass at the unchanged head, so a raw round-1 'ship' decision passed every
-- older trigger, became the latest decision, and unlocked completion
-- (task 16's round-2 security finding). These additive guards make a
-- non-current round unrepresentable at both round-scoped writers; the
-- current round is COUNT(closed rounds) + 1, the same derivation
-- currentRound uses in Go. Reports deliberately keep no guard — a forged
-- report unlocks nothing by itself, and the decision path is sealed against
-- replayed rounds here.

CREATE TRIGGER review_decisions_current_round
BEFORE INSERT ON review_decisions
FOR EACH ROW
WHEN NEW.round <> (SELECT COUNT(*) + 1 FROM review_decisions WHERE task_id = NEW.task_id)
BEGIN
    SELECT RAISE(ABORT, 'review gate: a decision must belong to the task''s current round — the round is derived, not declared');
END;

CREATE TRIGGER review_consolidations_current_round
BEFORE INSERT ON review_consolidations
FOR EACH ROW
WHEN NEW.round <> (SELECT COUNT(*) + 1 FROM review_decisions WHERE task_id = NEW.task_id)
BEGIN
    SELECT RAISE(ABORT, 'consolidation gate: a consolidation must belong to the task''s current round — the round is derived, not declared');
END;
