-- 0003_stage: TDD stage tracking. A task moves plan -> red (failing tests
-- written and seen failing) -> green (implementation makes them pass), and
-- completion requires green — enforced by the database, not by convention.
--
-- SQLite has no ALTER TABLE ... ADD CHECK, so adding the table-level gate
-- means rebuilding the table: create the new shape, copy rows across, swap.
-- Tasks completed before this migration are grandfathered in at 'green'
-- (they shipped under the old rules; the copy must not violate the new CHECK).

CREATE TABLE tasks_new (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    subject       TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'pending'
                  CHECK (status IN ('pending', 'in_progress', 'completed', 'abandoned')),
    stage         TEXT NOT NULL DEFAULT 'plan'
                  CHECK (stage IN ('plan', 'red', 'green')),
    branch        TEXT NOT NULL DEFAULT '',
    worktree_path TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at    TEXT NOT NULL DEFAULT (datetime('now')),
    -- The TDD gate: a task can only be completed from green.
    CHECK (status <> 'completed' OR stage = 'green')
);

INSERT INTO tasks_new (id, subject, status, stage, branch, worktree_path, created_at, updated_at)
SELECT id, subject, status,
       CASE WHEN status = 'completed' THEN 'green' ELSE 'plan' END,
       branch, worktree_path, created_at, updated_at
FROM tasks;

DROP TABLE tasks;
ALTER TABLE tasks_new RENAME TO tasks;

-- Append-only audit trail: every stage transition and the test output that
-- justified it. Written only by AdvanceStage, in the same transaction as the
-- stage change itself.
CREATE TABLE stage_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id    INTEGER NOT NULL REFERENCES tasks(id),
    from_stage TEXT NOT NULL,
    to_stage   TEXT NOT NULL,
    evidence   TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
