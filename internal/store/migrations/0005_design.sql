-- 0005_design: the design stage. A task now moves plan -> design (the
-- investigation, recorded as evidence: root cause with file:line facts,
-- alternatives considered, chosen approach, class sweep) -> red -> green;
-- later cycles loop green -> red directly, the design holds for the task.
-- Adding 'design' to the stage CHECK means rebuilding the table (0003 sets
-- the precedent). Existing rows keep their stage: every pre-design stage is
-- still legal, in-flight tasks simply continue from wherever they are.
--
-- Two hazards 0003 didn't have:
--   * stage_log / review_reports / review_decisions now reference tasks(id),
--     and DROP TABLE would trip those references — migrations therefore run
--     with foreign_keys off and a foreign_key_check before commit (see
--     store.go: Open/migrate), per SQLite's table-rebuild procedure.
--   * DROP TABLE silently drops the tasks_review_gate trigger — recreate it
--     verbatim from 0004 after the swap.

CREATE TABLE tasks_new (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    subject       TEXT NOT NULL,
    brief         TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'pending'
                  CHECK (status IN ('pending', 'in_progress', 'completed', 'abandoned')),
    stage         TEXT NOT NULL DEFAULT 'plan'
                  CHECK (stage IN ('plan', 'design', 'red', 'green')),
    branch        TEXT NOT NULL DEFAULT '',
    worktree_path TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at    TEXT NOT NULL DEFAULT (datetime('now')),
    -- The TDD gate: a task can only be completed from green.
    CHECK (status <> 'completed' OR stage = 'green')
);

INSERT INTO tasks_new (id, subject, brief, status, stage, branch, worktree_path, created_at, updated_at)
SELECT id, subject, brief, status, stage, branch, worktree_path, created_at, updated_at
FROM tasks;

DROP TABLE tasks;
ALTER TABLE tasks_new RENAME TO tasks;

-- Verbatim from 0004 (dropped with the old table above): flipping a task to
-- completed requires its latest review decision to be a 'ship' made at the
-- CURRENT stage head.
CREATE TRIGGER tasks_review_gate
BEFORE UPDATE OF status ON tasks
FOR EACH ROW
WHEN NEW.status = 'completed' AND OLD.status <> 'completed'
 AND NOT EXISTS (
     SELECT 1 FROM review_decisions d
     WHERE d.task_id = NEW.id
       AND d.id = (SELECT MAX(id) FROM review_decisions WHERE task_id = NEW.id)
       AND d.decision = 'ship'
       AND d.stage_log_id = COALESCE((SELECT MAX(id) FROM stage_log WHERE task_id = NEW.id), 0)
 )
BEGIN
    SELECT RAISE(ABORT, 'review gate: completion requires a ship decision on the current code (review_close after the last stage change)');
END;
