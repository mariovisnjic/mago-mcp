package tools

// Read-path freshness: which recorded rows the gates still consult at the
// task's CURRENT stage head. task_read REPORTS that verdict; it never
// re-decides it, and this task changed what is returned, never what is
// enforced.
//
// So this file adds no query. The drift-pass predicate already lives in six
// expressions (0006_drift.sql, 0011_drift_round.sql twice,
// 0013_completion_drift.sql, store.driftPassAt, store.DriftPassCurrent) and
// verify in four (0019_verify.sql twice, store.verifyPassAt,
// store.VerifyPassCurrent), and the comments at 0013 and 0019 warn that
// updating one copy and not the rest silently splits the gate — the read path
// must not become the next copy. Every anchor comes from ONE store snapshot,
// store.ReadAnchors, which calls the in-transaction helper each gate itself uses
// (stageHead, requiredRoster, shipCurrent, reportsHeadAt, openFindingCount)
// rather than restating any of their expressions here. What is left below is
// pure selection over rows the store already returned in id order.
//
// The five notions are NOT one, which is why there are four mask builders and
// not a single "operative" predicate:
//
//	drift_checks     head only            exactly 1 operative
//	verify_runs      head only            exactly 1 operative
//	review_scopes    head only            exactly 1; stale WIDENS the roster
//	premortems       round AND head       0..n — EVERY row for the round at the head
//	review_reports   round AND head       0..len(roster)
//	review_consolid. round + head + pile  0 or 1
//	review_decisions MAX(id)              no per-row flag — shipped_at_head
//	stage_log        —                    never superseded; it IS the head
//	findings         status only          NOT head- or round-pinned; no flag at all
//
// premortems share review_reports' KEY (roundAtHead) but not its cardinality, and
// they are NOT head-only however much they look it: a review_close(revise) writes
// no stage_log row, so consecutive revises share a head and only the round tells
// the second revise's pre-mortem from the first's. Keyed head-only — which is what
// round 1 of task 142 shipped — the previous round's row reads as operative while
// the gate refuses on those very rows.
//
// The round they are keyed on is the one IN PROGRESS (anchors.Round), not
// operativeRound: opRound is the highest round with a REPORT at the head, which in
// the pre-mortem window is the round that just closed. Keyed on it, every
// pre-mortem drops out of the default read and no test notices.
//
// The cardinality difference from drift/verify/scope is the gate's shape: those
// three consult the newest VERDICT at the head, so a re-run supersedes, while the
// pre-mortem gate is EXISTS and reads no verdict. Re-record one and both rows
// still speak — flagging the earlier one superseded would claim some gate
// consulted it and stopped, and none does.
//
// The last row is a different KIND of row. No gate consults a finding, so nothing
// there is superseded and no mask below applies to it: the section is bounded by
// `status`, an author's explicit act rather than derived staleness, and at
// detail=operative "operative" therefore means OUTSTANDING. Pinning it the way
// review_reports is pinned would drop a carried note from the default read at the
// moment the next round needs it (store/migrations/0020_findings.sql).

// newestAtHead marks the one row a head-keyed history's gate consults: the LAST
// row pinned to the current head. Not "every row at the head" — a re-run at the
// same head supersedes (RecordDrift, RecordVerify and RecordScope each say so),
// which is exactly what DriftPassCurrent, VerifyPassCurrent and requiredRoster
// read. Drift checks, verify runs and scope declarations share the notion, so
// the read path states it once, here.
func newestAtHead[T any](rows []T, head int64, headOf func(*T) int64) []bool {
	mask := make([]bool, len(rows))
	newest := -1
	for i := range rows {
		if headOf(&rows[i]) == head {
			newest = i
		}
	}
	if newest >= 0 {
		mask[newest] = true
	}
	return mask
}

// roundAtHead marks the rows a round-and-head-keyed gate counts — the pair
// store.missingCheckers uses for reports and store.premortemAtHead uses for
// pre-mortems. Both keys are needed. Head alone mixes rounds — a revise needs no
// stage move, so several rounds legitimately share one head — and round alone can
// mix heads, because one round spans heads when the code moves mid-round and the
// checkers re-report.
//
// That first sentence about head alone was already written here when task 142
// keyed its pre-mortem gate on head alone anyway. It is the same trap in both
// directions: the mask marks every MATCHING row, so a section whose gate keeps
// several rows per round (pre-mortems) and one that keeps at most one per checker
// (reports) can share it, but neither may drop the round.
func roundAtHead[T any](rows []T, round int, head int64, keyOf func(*T) (int, int64)) []bool {
	mask := make([]bool, len(rows))
	for i := range rows {
		r, h := keyOf(&rows[i])
		mask[i] = r == round && h == head
	}
	return mask
}

// signedThePile marks the operative consolidation: the newest one for the round
// at the head whose signed watermark still equals the round's live report pile
// (ReadAnchors' Pile field, the store's internal reportsHeadAt watermark).
// Triple-keyed — a consolidation in the operative round AT the current head is
// still superseded once a later report bumps the pile, which is the condition
// store.consolidationAt refuses the close on.
func signedThePile[T any](rows []T, round int, head, pile int64, keyOf func(*T) (int, int64, int64)) []bool {
	mask := make([]bool, len(rows))
	newest := -1
	for i := range rows {
		r, h, _ := keyOf(&rows[i])
		if r == round && h == head {
			newest = i
		}
	}
	if newest >= 0 {
		if _, _, watermark := keyOf(&rows[newest]); watermark == pile {
			mask[newest] = true
		}
	}
	return mask
}

// operativeRound is the round whose review evidence the gates still consult:
// the highest round with at least one report at the current stage head, or —
// when the head just moved and nothing has been re-reported at it yet — the
// round in progress, which is empty. An empty operative review history is the
// right answer there: after a stage move every report is superseded, the drift
// gate demands a re-run, and every checker must re-report.
//
// NOT the round in progress alone (COUNT(review_decisions)+1): at rest that
// round is empty, so a task that closed its last round would return no review
// history at all. And NOT max(closed, 1) either: a task with closed rounds and
// FRESH reports in the round in progress would get the previous round, marking
// the fresh evidence stale and the superseded evidence live — backwards, and in
// exactly the mid-round state a consolidator is dispatched in.
func operativeRound[T any](rows []T, head int64, inProgress int, keyOf func(*T) (int, int64)) int {
	highest := 0
	for i := range rows {
		if r, h := keyOf(&rows[i]); h == head && r > highest {
			highest = r
		}
	}
	if highest == 0 {
		return inProgress
	}
	return highest
}

// apply is where a detail level turns an operative mask into rows. At
// detail=operative only the operative rows survive and none carries a flag —
// every returned row is operative by construction, so the flag would be
// uniformly true, which is noise and bytes; the reply's `next` says the rest
// were dropped. At full and manifest every row comes back with the flag set.
// flagOf addresses the row's embedded store.Freshness, so one function serves
// the verbatim and the manifest shape of every section.
func apply[T any](rows []T, operative []bool, operativeOnly bool, flagOf func(*T) **bool) []T {
	if operativeOnly {
		kept := make([]T, 0, len(rows))
		for i := range rows {
			if operative[i] {
				kept = append(kept, rows[i])
			}
		}
		return kept
	}
	for i := range rows {
		*flagOf(&rows[i]) = &operative[i]
	}
	return rows
}
