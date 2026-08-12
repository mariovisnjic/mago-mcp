-- 0021_round_delta: the roster is derived from whatever numstat the caller
-- pastes, and the caller is told to paste the CUMULATIVE lane diff against
-- `main` (CLAUDE.md close-protocol step 1). So every revise round re-derives the
-- roster from a diff that grows monotonically while the actual work shrinks —
-- task 84 round 7 was three net production lines and still paid the full
-- three-seat panel because the declared cumulative was 5,711 lines. This adds a
-- per-round DELTA the caller can declare beside the cumulative, plus the
-- server-computed `round`, so the roster derives from the round's own change.
--
-- delta / delta_name_status hold the verbatim `git diff --numstat/--name-status
-- --no-renames <prev-round-commit>` declarations ("" when none was declared);
-- round is currentRound at the write (COUNT of closed decisions + 1), the same
-- number review.go derives everywhere else. NOT NULL DEFAULT '' / 0 makes the
-- pre-existing rows and every round-1 declaration one value, not two, so a
-- WHERE never disagrees about "absent".
--
-- Plain ALTER TABLE ADD COLUMN — no new class value (the carry-forward widening
-- lives in the roster + why, not in a new class), so no CHECK change and no
-- table rebuild: none of 0005's rebuild hazards apply and, unlike 0015, this
-- does NOT drop/recreate the two review_decisions/review_consolidations triggers,
-- so it cannot desync them. The single-source invariant is untouched — the
-- roster is still stored in review_scope_checkers and every gate reads that one
-- table, so changing HOW the roster is derived (upstream, in RecordScope) never
-- reaches an enforcement point. 0016/0017/0019/0020 add columns/tables the same
-- way.
ALTER TABLE review_scopes ADD COLUMN delta             TEXT    NOT NULL DEFAULT '';
ALTER TABLE review_scopes ADD COLUMN delta_name_status TEXT    NOT NULL DEFAULT '';
ALTER TABLE review_scopes ADD COLUMN round             INTEGER NOT NULL DEFAULT 0;
