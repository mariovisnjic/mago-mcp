-- 0020_findings: a first-class FINDING — the record CLAUDE.md's latent-finding
-- triage already presumes and nothing stored. A carried note has only ever lived
-- as prose inside review_decisions.notes and review_consolidations.report, so
-- "what is still outstanding on this repo?" was unanswerable: the go-torrent
-- Phase 0 session produced ~15 verified follow-ups spread across four
-- consolidations, and task 83's own closer wrote 21 more into the same prose
-- while recording the indictment.
--
-- NOT head-pinned and NOT round-pinned, unlike every other history in this
-- schema. No gate consults a finding — deliberately, since a ship-blocking
-- finding is what review_close(revise) already is — so there is no head at which
-- it stops being consulted. `round` and `seat` are PROVENANCE (who raised it and
-- when); `status` is the ONLY key the read path filters on. Pinning it the way
-- 0004's reports are pinned would drop it from the default read the moment the
-- next revise moved the head, which is exactly when the next round needs it:
-- measured on task 83, whose 21 notes span rounds 1-3 at operative_round 3, a
-- round filter would hide 15 of them.
--
-- ONE table with a `required` flag, not two: five of task 83's round-1 "ten
-- required items" (M5, M21, M7, S8, S9) were findings raised and then PROMOTED,
-- and a second table would store those five twice and make "which finding did
-- this item close?" a text match. required = 1 is a revise item the next round
-- checks off (WHERE required = 1 AND status = 'open'); required = 0 is a carried
-- note. No FK to review_decisions: 0012's review_decisions_current_round already
-- makes (task_id, round) identify a decision uniquely, and an FK there would put
-- this table behind the five triggers on review_decisions and the
-- ALTER TABLE RENAME reparse hazard 0015 documents.
--
-- NO TRIGGER, here or anywhere else: the brief forbids gating on findings, so
-- nothing may abort ON findings and none of the 13 existing triggers gains a
-- findings clause — not the four ON tasks (an open finding must never block
-- completion) and not the five ON review_decisions (a required item must never
-- become a precondition of a close). No index either, per 0017's "trivial scale".
--
-- Plain ALTER TABLE ADD COLUMN + CREATE TABLE — no table rebuild, so none of
-- 0005's rebuild hazards apply, and tasks keeps its four triggers (0002 added two
-- columns to a populated tasks the same way; 0016/0017/0019 say the same of their
-- tables).

-- repo_path: task_start VALIDATES the repo, composes the worktree from it and
-- then discards it, so the cross-task query ("what is outstanding on THIS repo?")
-- has no key to group on. Storing the key beats deriving it on read, which would
-- be a second, INVERTED copy of tools/lane.go's composition rule — the hazard
-- these migrations' comments warn about repeatedly. NOT NULL DEFAULT '' makes
-- "unknown" ONE value instead of two (NULL and ''), which a WHERE repo_path = ?
-- would otherwise disagree about.
ALTER TABLE tasks ADD COLUMN repo_path TEXT NOT NULL DEFAULT '';

-- One-time backfill from worktree_path, anchored at the END of the string rather
-- than searched from the front: a repo whose own name contains the literal
-- (/home/dev/my.worktrees.repo.worktrees/12-nested) breaks a first-match instr()
-- and invents a repo path, silently mis-grouping every finding on it.
-- rtrim(p, replace(p, '/', '')) strips the trailing lane segment — its characters
-- are exactly p's non-slash set — leaving "<repo>.worktrees/", which is the LAST
-- occurrence by construction. A task with no worktree path keeps '': 7 of the 87
-- live tasks never opened a lane, so their repo is unknowable by any derivation
-- and guessing one is worse than admitting it.
UPDATE tasks
SET repo_path = substr(
        rtrim(worktree_path, replace(worktree_path, '/', '')), 1,
        length(rtrim(worktree_path, replace(worktree_path, '/', ''))) - length('.worktrees/'))
WHERE worktree_path <> ''
  AND rtrim(worktree_path, replace(worktree_path, '/', '')) LIKE '%.worktrees/';

CREATE TABLE findings (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id     INTEGER NOT NULL REFERENCES tasks(id),
    round       INTEGER NOT NULL DEFAULT 0,   -- provenance; 0 = raised outside a round
    -- seat is deliberately WIDER than review_reports.checker (0004): 6 of task
    -- 83's 21 notes came from the consolidator's own analysis and 2 from the
    -- drift seat, so forcing them into security/validity/coverage would falsify
    -- the provenance. Mirrored in Go as ValidSeats.
    seat        TEXT NOT NULL CHECK (seat IN ('security', 'validity', 'coverage',
                                              'drift', 'consolidator', 'verify', 'author')),
    title       TEXT NOT NULL,
    narrative   TEXT NOT NULL,                -- the narrated failure: "X happens, then Y breaks"
    citation    TEXT NOT NULL,                -- file:line
    class       TEXT NOT NULL CHECK (class IN ('defect', 'latent-note')),
    required    INTEGER NOT NULL DEFAULT 0 CHECK (required IN (0, 1)),
    status      TEXT NOT NULL DEFAULT 'open'
                CHECK (status IN ('open', 'resolved', 'withdrawn')),
    resolution  TEXT NOT NULL DEFAULT '',     -- what closed it: a task id, a commit subject, or the withdrawal reason
    resolved_by INTEGER REFERENCES tasks(id),
    resolved_at TEXT,
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    -- No bare status flip: leaving 'open' carries the evidence that closed it.
    CHECK (status = 'open' OR resolution <> ''),
    -- A required item is what a review_close(revise) demanded, so it belongs to
    -- that round; round 0 would make it uncheckable by the next round's query.
    CHECK (required = 0 OR round > 0)
);
