-- 0023_mutation_runs: a first-class MUTATION RUN — one recorded observation about
-- test STRENGTH, the highest-signal evidence a review round has and nothing
-- stored. A mutant CAUGHT in one round and SURVIVING in a later one is a guard
-- that silently stopped guarding (go-torrent's M5, caught@r1 → survived@r3, found
-- only by hand-bisecting worktrees and comparing agent prose), and as rows that is
-- one query — which is the whole point of this table.
--
-- It borrows verify's RECORDING posture and findings' STORAGE posture, and is a
-- third thing that is neither. Like a verify run it is an OBSERVED verdict plus
-- verbatim evidence — mago runs nothing, exactly as verify records evidence rather
-- than executing a test. Like a finding it is not head-pinned and no gate consults
-- it (see below), and it carries a Valid/IsValid vocabulary mirroring the verdict
-- CHECK and a manifest twin with no Freshness.
--
-- ROUND IS FIRST-CLASS HERE, unlike anywhere else in this schema. verify is
-- head-pinned — only the newest run at the current stage head gates — and a
-- finding's `round` is PROVENANCE that nothing filters on (0020_findings.sql:9-17).
-- A mutation run's round is the COMPARISON AXIS: the regression question is "which
-- mutants changed verdict BETWEEN rounds", so the round a run was observed in is
-- the key the diff groups and orders by, not a note about when it happened.
-- CHECK (round > 0) because a run always belongs to a real round; there is no round
-- 0 to diff against, and the tool mirrors it with a round < 1 refusal.
--
-- NO TRIGGER, here or anywhere else, and NO gate consults the table (criterion 3):
-- a survivor is EVIDENCE about test strength, not a defect awaiting resolution, so
-- it must never abort a write or block a ship — some survivors are provably
-- equivalent (the `equivalent` verdict), and a human or the consolidator judges the
-- rest. None of the existing triggers gains a mutation_runs clause. This is the
-- posture 0020_findings.sql:29-33 states for findings, for the same reason.
--
-- NO UNIQUE (task_id, round, mutant): a re-run in the SAME round SUPERSEDES by
-- newest id, mirroring verify's re-run-supersedes — the reads take MAX(id) per
-- (round, mutant), so a mistaken first read never resurrects a corrected verdict.
-- NO status/resolution (a run is an observation, not a lifecycle) and NO
-- stage_log_id (it is round-pinned, not head-pinned). No index either, per 0017's
-- "trivial scale".
--
-- Plain CREATE TABLE — no ALTER, no trigger, no table rebuild — so none of 0005's
-- rebuild hazards apply, and tasks keeps its four triggers untouched
-- (0016/0017/0019/0020 say the same of their own new tables).

CREATE TABLE mutation_runs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id    INTEGER NOT NULL REFERENCES tasks(id),
    -- The comparison axis, NOT provenance: the regression diffs verdicts BETWEEN
    -- rounds, so a run belongs to a real round.
    round      INTEGER NOT NULL CHECK (round > 0),
    -- The stable LABEL the diff matches on across rounds (M5, M47b). The
    -- mutation_record description mandates reusing it for the same edit, so the
    -- same label in two rounds is one mutant with a multi-round sequence.
    mutant     TEXT NOT NULL,
    location   TEXT NOT NULL,                -- file:line / symbol the edit was made at
    edit       TEXT NOT NULL,                -- what was changed to what
    -- The observed verdict, mirrored in Go as ValidMutationVerdicts. The three
    -- easy to conflate are kept distinct: `equivalent` is a survivor PROVEN
    -- equivalent (retired by proof, not merely deferred), `timed-out` is a hung
    -- run whose verdict is undetermined (not a survivor), and `not-run` is a
    -- mutant identified but never executed.
    verdict    TEXT NOT NULL CHECK (verdict IN ('caught', 'survived', 'equivalent', 'timed-out', 'not-run')),
    evidence   TEXT NOT NULL,                -- verbatim: the failing test name, or the passing output that proves a survivor
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
