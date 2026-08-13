-- 0025_finding_corrections: the correction appendix (task 93) — an append-only
-- trail of better accounts of a finding's CLOSE, next to a close that stays
-- write-once. The motivating row is task 94's finding 12: its resolution carries
-- a wrong secondary figure ("~5 failures" where two seats independently measured
-- 23 failing functions / 39 distinct sites), the ErrFindingClosed guard makes
-- the close unamendable BY DESIGN, and the correction lives in four other
-- records (drift_checks 112, review_reports 324, review_consolidations 107,
-- review_decisions 118) that nothing links from the finding. The gap is
-- discoverability, not preservation — so the fix is an appendix a reader of the
-- finding reaches, not a mutable close.
--
-- WHY AN APPENDIX AND NOT A RESOLUTION TRAIL (the asymmetry rationale, recorded
-- where the next reader looks). The brief's premise was "findings is the first
-- mutable-in-place history among nine append-only ones"; the class sweep
-- falsified it twice over. First, NONE of the ten histories has DB-level
-- immutability — every one is append-only solely by having no UPDATE writer in
-- Go — so a guarded findings close is not weaker-protected than the rest.
-- Second, the schema already contains this exact idiom: a dispatch is born by
-- INSERT and closed by ONE guarded, one-way UPDATE (`SET ended_at ... WHERE
-- ended_at IS NULL`, dispatch.go), handle never mutated. A finding's
-- open->closed transition is the same shape — append at birth, one guarded
-- terminal transition (ResolveFinding refuses a second close in the same
-- transaction as the write), append here forever after. Restructuring the close
-- into a seq=1 trail row would re-earn a property the guard already delivers,
-- at the cost of a populated-table rebuild and a second place for the two
-- projections to diverge — the divergence task 84 spent five rounds removing.
--
-- Terminality is untouched by construction: a correction row never touches
-- findings.status/resolution/resolved_by/resolved_at, so resolved/withdrawn
-- stay terminal and a corrected resolution is one close with a better account
-- of itself — not a re-close, not a route around ErrFindingClosed.
--
-- NO TRIGGER, mirroring 0020's rule and extending it: no gate consults a
-- finding, and none may consult a correction — nothing about this table may
-- reach completion, review_close, or any other gate. The 13 live triggers stay
-- findings-blind. No index beyond the UNIQUE, per 0017's "trivial scale".
--
-- `author` carries the seat vocabulary a finding's own `seat` uses, but the
-- CHECK here is deliberately MINIMAL (non-empty), with the member validation in
-- Go against store.ValidFindingSeats: task 114 is concurrently widening that
-- vocabulary (a 'refuter' seat), and a full member CHECK here would force a
-- second migration to widen what a Go-side list widens for free. The same
-- Go-validates/CHECK-backstops split ResolveFinding already uses for status.
--
-- Plain CREATE TABLE — no rebuild, so none of 0005's rebuild hazards apply, and
-- findings keeps its shape and its (absent) triggers. No backfill: the table is
-- born empty, and finding 12's correction is an operational act recorded through
-- finding_correct after deploy, not editorial content smuggled into a migration.
CREATE TABLE finding_corrections (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    finding_id INTEGER NOT NULL REFERENCES findings(id),
    seq        INTEGER NOT NULL CHECK (seq > 0),
    author     TEXT    NOT NULL CHECK (author <> ''),
    text       TEXT    NOT NULL CHECK (text <> ''),
    created_at TEXT    NOT NULL DEFAULT (datetime('now')),
    -- One trail per finding, densely ordered: seq is assigned MAX(seq)+1 inside
    -- the writer's immediate transaction, and this UNIQUE is the backstop that
    -- turns a racing duplicate into a constraint error instead of a fork.
    UNIQUE (finding_id, seq)
);
