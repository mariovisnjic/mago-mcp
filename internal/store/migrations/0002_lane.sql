-- 0002_lane: give each task a "lane" — the branch + worktree it's worked in.
-- This is a schema change applied to an already-populated table: existing rows
-- get the empty-string default (meaning "no lane open yet").

ALTER TABLE tasks ADD COLUMN branch        TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN worktree_path TEXT NOT NULL DEFAULT '';
