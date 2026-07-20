-- 0001_init: the first table — tasks.
-- Applied once on startup by the migration runner in store.go, then recorded in
-- schema_migrations so it never runs again.

CREATE TABLE tasks (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    subject    TEXT NOT NULL,
    -- The set of legal statuses is enforced by the database, not by convention:
    -- an illegal value can never be written, even by a buggy or confused caller.
    status     TEXT NOT NULL DEFAULT 'pending'
               CHECK (status IN ('pending', 'in_progress', 'completed', 'abandoned')),
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);
