package tests

import (
	"fmt"
	"testing"
)

// TestTaskReadRoundAgreesWithTheDecisionsItReturns is the deterministic guard
// for a non-deterministic bug — task 83's deferred T2, sharpened by task 84's
// design into a symptom a test can hold.
//
// task_read makes ~13 independent snapshots: only two of its reads are explicit
// transactions, everything else is a bare s.db.Query* and WAL gives each one its
// own view. Two of those snapshots feed the SAME reply from different
// observations of review_decisions:
//
//	round := len(decisionShapes) + 1        task_read.go:216  (first snapshot)
//	out["review_decisions"] = decisions     task_read.go:375  (ReviewLog, :364)
//
// A concurrent review_close landing between them yields a reply carrying
// `round: 3` alongside three decision rows, from which a reader applying the
// documented derivation (COUNT(review_decisions)+1) computes 4. That is not a
// mask-versus-envelope disagreement a caller can reason around: it is the
// envelope contradicting the payload of the SAME reply, in exactly the field A1
// added "so a reader can check the freshness verdict rather than trust it".
// Several Claude Code sessions share ~/.mago-mcp/store.db, and task 84 adds
// another snapshot to this handler.
//
// The RACE is not deterministically testable — it needs a write inside one
// handler call. The INVARIANT is, and it does not exist today: whatever a reply
// says `round` is, it must equal the number of decisions that reply returned,
// plus one. It holds at every detail level (at manifest the decisions come from
// decisionShapes, at operative and full from ReviewLog — two code paths, one
// invariant) and on tasks with 0, 1 and 3 closed rounds.
//
// NOTE for the green stage: this passes on arrival. It is a regression guard,
// not a red assertion — the design asks for it precisely because the concurrency
// it protects against cannot be reproduced in a test, and the single-snapshot
// store function §5 recommends is what makes it true by construction rather than
// by luck of the interleaving.
func TestTaskReadRoundAgreesWithTheDecisionsItReturns(t *testing.T) {
	t.Parallel()
	for _, closed := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("%d closed rounds", closed), func(t *testing.T) {
			cs := newTestClient(t)
			callEnvelope(t, cs, "task_create", map[string]any{"subject": "x", "brief": "the ask."})
			if closed == 0 {
				toGreen(t, cs, 1)
				driftPass(t, cs, 1)
			} else {
				closedRoundsAtOneHead(t, cs, 1, closed)
			}

			for _, detail := range []string{"manifest", "operative", "full"} {
				env := readAt(t, cs, 1, detail)
				decisions := rowsOf(t, env, "review_decisions")
				// Non-vacuity: the fixture must actually have the closed rounds it
				// claims, or the invariant is asserted over an empty section for
				// every case and the 0/1/3 spread buys nothing.
				if len(decisions) != closed {
					t.Fatalf("detail=%s review_decisions = %d rows, want the fixture's %d closed round(s) — "+
						"review_decisions is never filtered by freshness (the ship gate is over MAX(id), "+
						"reported once as shipped_at_head), so every level returns all of them",
						detail, len(decisions), closed)
				}
				if got, want := int(num(t, env, "round")), len(decisions)+1; got != want {
					t.Errorf("detail=%s round = %d but the same reply returned %d review_decisions, so the "+
						"documented derivation (COUNT(review_decisions)+1) computes %d. The envelope must not "+
						"contradict the payload it ships with: `round` is read at task_read.go:216 from one "+
						"snapshot and the section at :375 from another (design §5)",
						detail, got, len(decisions), want)
				}
			}
		})
	}
}
