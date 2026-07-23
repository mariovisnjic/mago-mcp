-- 0017_dispatch: a store-backed dispatch record. The lead opens a row when it
-- spawns a background subagent and closes it (sets ended_at) on the completion
-- wake-up; MANY may be open at once (the review seats all run in parallel).
-- active = ended_at IS NULL; the dashboard renders open rows as an
-- 'agent running' chip, so stage-less work (investigate, the review seats) is
-- visible — closing the one-step lag between the step tracker and the live
-- diff. This is store state, not git. A dangling row (an agent that died
-- without a close) lingers as running, but a completed/abandoned task is off
-- the dashboard anyway (ListLanes filters in_progress), so it is cosmetic. No
-- CHECK on label (free-text vocabulary) and no index (trivial scale). Plain
-- CREATE TABLE — no table rebuild, so none of 0005's rebuild hazards apply.

CREATE TABLE dispatches (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id    INTEGER NOT NULL REFERENCES tasks(id),
    label      TEXT NOT NULL,
    started_at TEXT NOT NULL DEFAULT (datetime('now')),
    ended_at   TEXT
);
