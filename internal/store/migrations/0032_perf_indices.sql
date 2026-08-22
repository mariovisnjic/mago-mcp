-- 0032_perf_indices: task 153's deep-dive found 31 migrations with zero
-- performance indices — the only ones in the whole schema are 0018's UNIQUE on
-- brief_addenda (a correctness fix) and the implicit UNIQUE index behind
-- review_reports(task_id, round, checker, stage_log_id) (0004). Every other
-- history table is scanned in FULL on every read.
--
-- `SELECT COALESCE(MAX(id),0) FROM stage_log WHERE task_id=?` is the single
-- most-evaluated expression in the system: it appears in ~11 trigger bodies
-- (0005, 0011 x2, 0013, 0019 x2, 0024 x3, 0026 x2) and in stageHead/StageHead
-- (review.go), DriftPassCurrent (drift.go), VerifyPassCurrent (verify.go) and
-- decisionCurrent (review.go, backing ShipCurrent/ReviseCurrent) on the Go
-- side — every evaluation a full linear scan of stage_log (601 rows and
-- growing on the live store as of this migration). One review_close INSERT
-- fires five BEFORE INSERT triggers (review_decisions_need_consolidation,
-- review_decisions_fresh_reports, review_decisions_need_verify,
-- review_decisions_current_round, review_decisions_need_drift_pass) on top of
-- the Go pre-checks in CloseReview that run the same queries first for a
-- friendly refusal — roughly a dozen unindexed scans per close, confirmed by
-- EXPLAIN QUERY PLAN against a copy of the live store: every one of these
-- table accesses came back as a bare "SCAN <table>" or "SEARCH <table>" with
-- no "USING INDEX" clause. The dashboard adds 8 store calls per open lane
-- every 2s (dashboard.go's poll interval); each one hits several of these
-- same unindexed tables. The live store is ~11 MB — the "no index (trivial
-- scale)" comment (0017_dispatch.sql:10, echoed at 0020/0022/0023/0025/0027/
-- 0029) has never been re-measured, and every one of these tables is growing
-- monotonically (append-only histories, no deletes).
--
-- Nine plain CREATE INDEX statements — no ALTER, no table rebuild, so none of
-- 0005's rebuild hazards apply and every existing trigger on tasks/
-- review_decisions survives untouched, exactly as 0018 (the schema's only
-- prior index migration) established: "This is additive — no table rebuild,
-- so none of 0005's rebuild hazards apply."
--
-- Column order matches the query shape at each site, not just the column
-- name: every hot read filters WHERE task_id = ? [AND stage_log_id = ?] and
-- then either MAX(id)/ORDER BY id or an EXISTS check, so id (or stage_log_id
-- then id) is the trailing column, never task_id alone. Verified against a
-- copy of the live store with EXPLAIN QUERY PLAN before/after: task_id alone
-- would resolve the WHERE but leave MAX(id) needing a further pass; the
-- composite below is picked as a COVERING index for that exact aggregate on
-- stage_log, review_scopes, review_decisions and review_consolidations (no
-- table-row lookup needed at all), and for the three-column tables
-- (drift_checks, verify_runs, premortems) matches the task_id+stage_log_id
-- equality pair the drift/verify/premortem-pass predicates actually filter on
-- before their own ORDER BY id DESC LIMIT 1 / EXISTS.
--
-- review_decisions and review_consolidations are not in the brief's literal
-- table list but carry identical evidence: review_decisions backs
-- decisionCurrent/ShipCurrent/ReviseCurrent, currentRound (every round
-- writer), activeRoundMeta (two queries) and the reround-cap COUNT, plus
-- five of its own triggers reference it; review_consolidations backs
-- review_decisions_need_consolidation's own scan and consolidationAt/
-- reportsHeadAt. Both showed a bare "SCAN" before this migration and are
-- indexed here for the same reason as the seven tables the brief names
-- explicitly ("at least" those seven).
--
-- review_reports and review_scope_checkers need no new index here — their
-- existing UNIQUE constraints already serve every hot lookup (confirmed
-- unchanged, "USING COVERING INDEX sqlite_autoindex_..." in both the before
-- and after EXPLAIN QUERY PLAN captures).
--
-- Storage cost, measured directly on a copy of the live store: all nine
-- indices together grew the file by 15 pages (4096 B/page) over ~2,900
-- existing rows across the nine tables — under 0.6% growth on an 11 MB file.
-- Write-amplification on the hottest insert paths (stage_log, review_reports)
-- is correspondingly small: one additional small integer-keyed B-tree insert
-- per row on stage_log (review_reports gets no new index at all, since its
-- UNIQUE already covers it), against a write volume of a handful of inserts
-- per task_advance/review round, not a hot loop.

CREATE INDEX idx_stage_log_task_id             ON stage_log             (task_id, id);
CREATE INDEX idx_findings_task_id              ON findings              (task_id);
CREATE INDEX idx_review_scopes_task_id         ON review_scopes         (task_id, id);
CREATE INDEX idx_drift_checks_task_id          ON drift_checks          (task_id, stage_log_id, id);
CREATE INDEX idx_verify_runs_task_id           ON verify_runs           (task_id, stage_log_id, id);
CREATE INDEX idx_premortems_task_id            ON premortems            (task_id, stage_log_id, id);
CREATE INDEX idx_dispatches_task_id            ON dispatches            (task_id);
CREATE INDEX idx_review_decisions_task_id      ON review_decisions      (task_id, id);
CREATE INDEX idx_review_consolidations_task_id ON review_consolidations (task_id, id);
