-- 0026_premortem: the PRE-MORTEM — one cheap adversarial pass over the PROPOSED
-- fix, as a text sketch, before the fix is implemented (task 142).
--
-- The motivating record is task 139 (go-torrent), five review rounds. Its
-- round-3 defect (finding 223: "markRemoving latches removing/deleting BEFORE
-- the shutdown claim can refuse; the round-3 early return never retracts the
-- mark" — its own narrative calls it a "Round-3 regression") and its round-4
-- defect (finding 224: "Round 4 hoisted the m.stopped refusal above
-- markRemoving, so it fires unconditionally") were each the direct control-flow
-- consequence of the PRECEDING round's blessed fix. All three fixes were
-- orderings of the same three operations inside one critical section, and each
-- cost a full four-seat round plus a consolidator to discover AFTER
-- implementation. The material to attack already existed at revise-close time —
-- the fix was spelled out in review_decisions.notes and in the finding's
-- narrative — so what was missing was a seat to attack it, not information.
--
-- ADDITIVE IN SCHEMA, RETROACTIVE IN BEHAVIOUR — read both halves. Nothing is
-- rebuilt and no existing row is rewritten, but the trigger below applies to
-- tasks that are already in flight: a task sitting at green whose newest
-- decision is a revise at its current head will have its NEXT task_advance(red)
-- refused until it records a pre-mortem. That is the intended outcome (its fix
-- deserves one) and it needs no data migration, but "purely additive" read as
-- "no effect on existing rows" would be wrong, so it is not said that way.
--
-- PURELY ADDITIVE IN SCHEMA: one CREATE TABLE and one CREATE TRIGGER. Nothing is rebuilt,
-- so none of 0005/0015/0024's rebuild hazards apply — review_reports keeps its
-- four-name checker CHECK and its four triggers are untouched. That is
-- deliberate and load-bearing: a pre-mortem is kept out of the roster by living
-- in a DIFFERENT TABLE, not by a `kind` column or a name exclusion that every
-- one of the nine readers of review_reports would have to learn. Missing one of
-- those readers is the defect class this design removes rather than manages —
-- concretely, three roster seats plus a premortem row would make
-- COUNT(DISTINCT checker) = 4 and retire the `< 4` fallback in 0024:138-140 and
-- :165-167, so the DB would stop demanding the refuter while Go still did.
--
-- The seat vocabulary is therefore NOT widened anywhere: review_reports.checker
-- (0024:41), review_scope_checkers.checker (0024:61) and findings.seat (0024:78)
-- all stay exactly as they are, and store.ValidCheckers stays at four names.
--
-- `sketch` is a SEPARATE column from `report`, and both are NOT NULL: the sketch
-- is the proposed fix as pseudocode — the artifact whose absence caused 139's
-- regressions — and the report is the attack on it. Merged into one body the
-- sketch is unenforceable, which is the whole reason this record exists.
--
-- `round` is a GATE KEY, not provenance — the correction round 2 of this task
-- bought. The gate is (stage_log_id, round) together, because a
-- review_close(revise) writes no stage_log row and CONSECUTIVE REVISES THEREFORE
-- SHARE A HEAD: keyed on head alone, the first revise's pre-mortem satisfied the
-- second revise's gate and the second fix was implemented un-attacked. Four such
-- consecutive-revise-at-one-head pairs already exist in mago's own history
-- (tasks 4, 74, 134, 138), so this was reachable by ordinary use, not a corner.
--
-- It still gets no ..._current_round guard the way 0012 gives review_decisions
-- one: the value is derived in-transaction by the only writer (RecordPremortem
-- calls currentRound), and a forged row unlocks nothing but its own task's next
-- advance — the same reasoning 0012 gives for leaving review_reports unguarded.
--
-- ACCEPTED LIMIT (task 142, Addendum 1 §4): the gate fires at the green→red
-- advance, so a revise whose fix needs NO code change never trips it — that
-- revise re-runs its round at the unchanged head and no advance happens.
-- Accepted deliberately: a docs-only fix has no control-flow ordering to
-- pre-mort, which is the failure class this table exists for. Closing it would
-- mean gating review_scope/review_report for the next round, a materially larger
-- change against the brief's "keep it cheap".

CREATE TABLE premortems (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id      INTEGER NOT NULL REFERENCES tasks(id),
    round        INTEGER NOT NULL,             -- GATE KEY (with stage_log_id): the round this prepares
    verdict      TEXT NOT NULL CHECK (verdict IN ('pass', 'fail')),
    sketch       TEXT NOT NULL,                -- the proposed fix, as pseudocode
    report       TEXT NOT NULL,                -- the attack on that sketch
    stage_log_id INTEGER NOT NULL,             -- GATE KEY (with round): the head it was written at
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

-- The gate, in the 0007_lane_gate shape: same table, same event, same reason —
-- AdvanceStage refuses first with a friendly envelope (ErrNoPremortem), and this
-- makes a pre-mortem-less loop-back unrepresentable at the write.
--
-- Head timing: AdvanceStage does the tasks UPDATE before it inserts the
-- stage_log row, so MAX(stage_log.id) here is still the OLD head — the same head
-- the revise decision and the pre-mortem are both pinned to. That is exactly the
-- timing tasks_stage_needs_lane relies on.
--
-- The arming clause is shipCurrent's expression (store/review.go) with 'ship'
-- read as 'revise': the newest decision on the task, and only while it still
-- stands at the current head. The gate therefore fires once per REVISE, not once
-- per head — the two are not the same thing, which is the correction round 2
-- bought. A verdict is deliberately not consulted: a 'fail' pre-mortem gates
-- nothing by itself, because the record is the point.
--
-- The satisfying clause is keyed on (head, round), matching store.premortemAtHead
-- expression for expression. `round` is COUNT(review_decisions)+1 — the round now
-- in progress — which is exactly what RecordPremortem stamped on the row. Without
-- it, two consecutive revises share a head and the first's pre-mortem clears the
-- second's gate.
--
-- Deliberately NOT `p.id > MAX(review_decisions.id)`: premortems and
-- review_decisions are independent AUTOINCREMENT sequences, and on the live store
-- review_decisions is already past 213 while premortems has no rows at all, so
-- that form would refuse the first ~213 pre-mortems forever.
CREATE TRIGGER tasks_red_needs_premortem
BEFORE UPDATE OF stage ON tasks
FOR EACH ROW
WHEN OLD.stage = 'green' AND NEW.stage = 'red'
 AND EXISTS (SELECT 1 FROM review_decisions d
             WHERE d.task_id = NEW.id
               AND d.id = (SELECT MAX(id) FROM review_decisions WHERE task_id = NEW.id)
               AND d.decision = 'revise'
               AND d.stage_log_id = COALESCE((SELECT MAX(id) FROM stage_log WHERE task_id = NEW.id), 0))
 AND NOT EXISTS (SELECT 1 FROM premortems p
                 WHERE p.task_id = NEW.id
                   AND p.stage_log_id = COALESCE((SELECT MAX(id) FROM stage_log WHERE task_id = NEW.id), 0)
                   AND p.round = (SELECT COUNT(*) + 1 FROM review_decisions WHERE task_id = NEW.id))
BEGIN
    SELECT RAISE(ABORT, 'premortem gate: the last review round closed revise — attack THIS round''s proposed fix as a sketch and record it (premortem_record) before implementing it; a premortem from an earlier round does not carry over');
END;
