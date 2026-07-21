-- 0010_name: the obvious task name. A short human slug — derived from the
-- subject by default, optionally supplied explicitly at task_create — so a
-- task reads as "20-obvious-task-names" instead of a bare number wherever it
-- surfaces (lane header, list rows, branch and worktree names). Stored only
-- when set: rows from before this migration keep '' and every reader falls
-- back to deriving the slug from the subject (DisplayName), so no backfill
-- is needed and old tasks render named. Plain ADD COLUMN — none of 0005's
-- rebuild hazards apply.
ALTER TABLE tasks ADD COLUMN name TEXT NOT NULL DEFAULT '';
