-- 0030_optional_roster: the OPTIONAL roster tier (task 146). On round >= 2 a
-- seat that PASSED the previous round is tagged optional when the declared
-- round delta stays within the file set that seat already cleared (the previous
-- round's operative declared numstat) and brings no binary; a failed seat stays
-- required (the 0021 carry-forward, unchanged). Task 139 is why: security
-- passed rounds 2-5 and re-confirmed untouched lock-order analysis at ~70k
-- tokens a round, while the round-4 consolidator's reduced-roster
-- recommendation had no way into the store.
--
-- optional_roster holds the tagged seats (ValidCheckers order, space-joined,
-- '' when none) and forced_full records whether the caller passed
-- force_full_roster — the escape hatch that keeps every derived seat required.
-- Both are AUDIT columns beside `why`, per 0008's rule that the derivation is
-- STORED, never recomputed: a later change to the eligibility rules can never
-- rewrite what a recorded round demanded, or excused.
--
-- THE SINGLE-SOURCE INVARIANT IS PRESERVED, and that is the load-bearing choice:
-- review_scope_checkers keeps storing ONLY the required seats — the one table
-- every gate reads (0021:22-24) — so missingCheckers, requiredRoster and both
-- fresh_reports triggers are correct byte-for-byte unchanged. The rejected
-- alternative (a tier column on review_scope_checkers) would have meant
-- dropping and recreating both triggers with a tier filter — the 0024 hazard
-- list — and a filter missed at one of the five read sites silently splits the
-- gate, which is the divergence the 0013/0019 headers name as a defect class.
-- An optional seat's report still lands in review_reports and still bumps the
-- roster-blind reports_head watermark, so a late optional report voids a stale
-- consolidation exactly as today.
--
-- NOT NULL DEFAULT '' / 0 per 0020_findings.sql:44-46 and the 0029 header:
-- "none" stays ONE value, pre-existing rows read as untagged and unforced with
-- no backfill. Plain ALTER TABLE ADD COLUMN — no rebuild, so none of 0005's
-- hazards apply and no trigger names a column list that could see these.
-- 0016/0021/0022/0027/0028/0029 add columns the same way.

ALTER TABLE review_scopes ADD COLUMN optional_roster TEXT    NOT NULL DEFAULT '';
ALTER TABLE review_scopes ADD COLUMN forced_full     INTEGER NOT NULL DEFAULT 0
    CHECK (forced_full IN (0, 1));
