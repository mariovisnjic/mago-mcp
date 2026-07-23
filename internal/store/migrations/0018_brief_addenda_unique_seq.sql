-- 0018_brief_addenda_unique_seq: schema-enforce the (task_id, seq) invariant
-- that AmendBrief (internal/store/brief.go) assumes. AmendBrief computes
-- seq = COALESCE(MAX(seq),0)+1 in one transaction, so within the single stdio
-- writer a duplicate can't arise — the invariant held only by TOPOLOGY, not by
-- the schema (unlike every sibling append table, e.g. review_reports'
-- UNIQUE(task_id, round, checker, stage_log_id) in 0004). This closes that gap
-- for a hypothetical future second writer (a batch tool, a second session, a
-- repair script) that AmendBrief's tx does not serialize against.
--
-- A UNIQUE INDEX, not a table constraint: SQLite cannot ALTER TABLE ADD
-- CONSTRAINT, and 0016 already created the table. This is additive — no table
-- rebuild, so none of 0005's rebuild hazards apply — and it cannot fail on
-- existing rows: (task_id, seq) pairs are already unique by AmendBrief's MAX+1
-- construction. It is a pure defense-in-depth backstop; AmendBrief needs no new
-- error handling, because a violation is unreachable through it in the
-- single-writer topology and, if a future writer ever tripped it, correctly
-- surfaces as a db-error (a "should never happen" invariant breach, not an
-- expected caller error to be given a friendly reason).

CREATE UNIQUE INDEX brief_addenda_task_seq ON brief_addenda (task_id, seq);
