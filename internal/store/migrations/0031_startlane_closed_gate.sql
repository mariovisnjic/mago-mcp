-- 0031_startlane_closed_gate: the closed-task backstop for StartLane (task
-- 154), mirroring 0007_lane_gate's two-layer shape — a friendly Go-side
-- refusal (StartLane now returns ErrTaskClosed for a completed/abandoned
-- task) backstopped by a trigger, so the illegal write is unrepresentable
-- even bypassing the Go layer. StartLane is the one writer that opens a new
-- lane on a task, so the column to guard is worktree_path, not stage: a
-- closed task reopening via task_start has no lane yet, and this trigger is
-- what makes that first write refuse instead of silently resurrecting the
-- task to in_progress.

CREATE TRIGGER tasks_lane_needs_open_task
BEFORE UPDATE OF worktree_path ON tasks
FOR EACH ROW
WHEN OLD.status IN ('completed', 'abandoned')
BEGIN
    SELECT RAISE(ABORT, 'closed-task gate: a closed task does not open a new lane — task_update status=pending first (deliberately), then task_start');
END;
