-- 0016_brief_addenda: the brief grows additively. The original brief stays
-- verbatim on tasks.brief; each task_amend_brief appends a timestamped
-- addendum here (seq 1, 2, ... per task) and task_read renders the COMPOSED
-- brief — original then every addendum in order. The append-only shape means
-- an amend never rewrites the ask the coverage checker was given; it extends
-- it (e.g. AoC part 2, or acceptance criteria added mid-task). Plain
-- CREATE TABLE — no table rebuild, so none of 0005's rebuild hazards apply.

CREATE TABLE brief_addenda (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id    INTEGER NOT NULL REFERENCES tasks(id),
    seq        INTEGER NOT NULL,
    text       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
