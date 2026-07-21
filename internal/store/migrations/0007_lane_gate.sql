-- 0007_lane_gate: the lane-first rule. The worktree + clickable dashboard
-- link are the enforced first step of every task: task_start records the
-- lane and hands out both, so no stage may move until it has. AdvanceStage
-- refuses first (ErrNoLane, a friendly envelope); this trigger makes a
-- laneless stage move unrepresentable at the write. Purely additive — no
-- table rebuild, and rows written before this rule (early tasks completed
-- without lanes) are untouched: triggers only fire on new writes, and a
-- pre-gate in-flight task simply needs task_start before its next move,
-- which is exactly the point.

CREATE TRIGGER tasks_stage_needs_lane
BEFORE UPDATE OF stage ON tasks
FOR EACH ROW
WHEN NEW.stage <> OLD.stage AND NEW.worktree_path = ''
BEGIN
    SELECT RAISE(ABORT, 'lane gate: stage moves happen in a lane — task_start first (it hands out the worktree command and the dashboard link)');
END;
