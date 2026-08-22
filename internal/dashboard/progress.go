package dashboard

import "github.com/mariovisnjic/mago-mcp/internal/store"

// stepView is one pill of the lane's step tracker.
type stepView struct {
	Name  string
	Class string // done | current | "" (pending — no CSS rule targets a bare .step)
}

// checkerChip is one checker's state for the lane's current review round.
type checkerChip struct {
	Name  string
	State string // pass | fail | pending | stale
}

// dispatchChip is one build subagent, rendered as a chip. It carries the label
// and whether the agent is parked — a still-running dispatch renders as an
// 'agent running' chip (▶), a closed-but-resumable one as a distinct 'parked'
// chip (⏸). The chip renders at any stage (it is not green-gated like the
// checker chips), so it closes the one-step lag between the step tracker and
// the live diff.
type dispatchChip struct {
	Label  string
	Parked bool
}

// failView is one denying checker and its reason, shown in the revise banner.
type failView struct {
	Checker string
	Report  string
}

// reviseView explains a loop-back: which round said revise, the closer's
// notes, and the fail-verdict reports that drove it.
type reviseView struct {
	Round int
	Notes string
	Fails []failView
}

// laneProgress derives a lane's timeline from store state — nothing here is
// persisted. Steps are the TDD stages (in store.ValidStages order, so a new
// stage joins the tracker automatically) plus three derived ones: "drift"
// (stage green, awaiting a passing drift check at the current head), "review"
// (green with a drift pass, not yet shipped) and "done" (latest decision is a
// ship at the current stage head). Chips render only while the lane sits at
// review; a report from before the code last moved shows as stale, not as a
// verdict. The consolidator seat gets the last chip: pending until its
// proposal lands at the current head, then the proposal itself (ship|revise),
// stale when the code moved since.
func laneProgress(task store.Task, head int64, driftPassed bool, roster []string, reports []store.ReviewReport, consolidations []store.ReviewConsolidationManifest, decisions []store.ReviewDecision, premortems []store.PremortemManifest) (steps []stepView, chips []checkerChip, revise *reviseView) {
	round := len(decisions) + 1

	shipped := false
	// The pre-mortem seat is owed only while a revise still stands at the CURRENT
	// head — the window store.reviseCurrent arms the green→red gate in. The revise
	// BANNER below is deliberately head-blind (it explains a loop-back that already
	// happened, after the head moved), so this needs its own predicate rather than
	// a reuse of `revise`.
	//
	// This says WHETHER a pre-mortem is owed, not WHICH one pays for it: two
	// consecutive revises share a head, so the chip's own match below carries the
	// round as well.
	reviseAtHead := false
	if n := len(decisions); n > 0 {
		last := decisions[n-1]
		reviseAtHead = last.Decision == "revise" && last.StageLogID == head
		switch {
		case last.Decision == "ship" && last.StageLogID == head:
			shipped = true
		case last.Decision == "revise":
			revise = &reviseView{Round: last.Round, Notes: last.Notes}
			for _, r := range reports {
				// Only the fails at the decision's own head are what the
				// revise rested on — a fail superseded by a same-round
				// re-report after the code moved is stale, not a denial.
				if r.Round == last.Round && r.Verdict == "fail" && r.StageLogID == last.StageLogID {
					revise.Fails = append(revise.Fails, failView{Checker: r.Checker, Report: r.Report})
				}
			}
		}
	}

	names := append(append([]string{}, store.ValidStages...), "drift", "review", "done")
	cur := 0
	switch {
	case shipped:
		cur = len(names) - 1
	case task.Stage == "green" && driftPassed:
		cur = len(names) - 2
	case task.Stage == "green":
		cur = len(names) - 3
	default:
		for i, n := range names {
			if n == task.Stage {
				cur = i
				break
			}
		}
	}
	for i, n := range names {
		// A pending step renders with no class name at all (task 165): the base
		// .step rule already gives it its look, and no CSS rule ever targeted
		// .step.todo (only .step.done and .step.current exist in
		// templates/page.html), so "todo" was dead weight on the wire.
		cls := ""
		if i < cur {
			cls = "done"
		} else if i == cur {
			cls = "current"
		}
		steps = append(steps, stepView{Name: n, Class: cls})
	}

	if task.Stage == "green" && driftPassed && !shipped {
		// The pre-mortem chip leads the round's seats, because it is the step that
		// comes first: while it is pending the lane is BLOCKED — task_advance to
		// 'red' is refused — and that refusal otherwise lives only in a tool reply,
		// leaving a blocked lane visually identical to one mid-work. Once a
		// pre-mortem lands for this round the pending state clears and the verdict
		// takes its place; a chip that vanished instead would drop the record from
		// the page, which is the opposite of what the chip is for.
		//
		// Matched on (head, round), the pair store.premortemAtHead gates on. Head
		// alone is what round 1 shipped, and it renders the PREVIOUS revise's
		// verdict after a second revise opens a new round at the same head: the
		// lane is blocked and the page says the seat is done.
		if reviseAtHead {
			state := "pending"
			for _, p := range premortems {
				if p.StageLogID == head && p.Round == round {
					state = p.Verdict // the newest for this round at this head speaks
				}
			}
			chips = append(chips, checkerChip{Name: "premortem", State: state})
		}

		for _, c := range roster {
			state := "pending"
			for _, r := range reports {
				if r.Round != round || r.Checker != c {
					continue
				}
				if r.StageLogID == head {
					state = r.Verdict // the current code's verdict wins
				} else if state == "pending" {
					state = "stale" // reviewed, but the code moved since
				}
			}
			chips = append(chips, checkerChip{Name: c, State: state})
		}

		// The pile watermark an operative consolidation must have signed:
		// the newest current-head report of the round.
		var reportsHead int64
		for _, r := range reports {
			if r.Round == round && r.StageLogID == head && r.ID > reportsHead {
				reportsHead = r.ID
			}
		}
		state := "pending"
		for _, c := range consolidations {
			if c.Round != round {
				continue
			}
			if c.StageLogID == head && c.ReportsHead == reportsHead {
				state = c.Proposal // the newest operative proposal wins
			} else if state == "pending" {
				state = "stale" // the code moved, or a report landed after it
			}
		}
		chips = append(chips, checkerChip{Name: "consolidator", State: state})
	}
	return steps, chips, revise
}
