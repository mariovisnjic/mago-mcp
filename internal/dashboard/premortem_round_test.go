package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// Task 142 round 2 — the chip's two round-keying gaps.
//
// The chip loop matches a pre-mortem on head alone, exactly as the gate did, so
// it inherits the same defect from the other side: after a SECOND revise at one
// head it renders round 1's verdict and tells the human the seat is done while
// the (fixed) gate refuses the advance. And its window predicate needs the head
// clause it has, which no test currently pins — coverage mutation-proved that
// dropping it leaves the whole package green while producing a permanent false
// "blocked" chip on every lane that ever revised.

// secondReviseAtSameHead runs a second round to a revise close WITHOUT any stage
// move, so both decisions sit at one head.
func secondReviseAtSameHead(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, c := range store.ValidCheckers {
		report(t, st, c, "pass", "round 2 re-read")
	}
	consolidateStore(t, st, "revise")
	if _, _, _, _, err := st.CloseReview(ctx, 1, "revise", "second revise, same head", store.RoundMeta{}); err != nil {
		t.Fatalf("close the second revise: %v", err)
	}
}

// D4 (R2) — after a second revise at one head the chip must go back to pending.
// Today it keeps showing round 1's verdict: the lane is blocked and the page
// says the seat is done.
func TestPremortemChipPendingAfterASecondReviseAtOneHead(t *testing.T) {
	st, path := premortemLaneStore(t)
	revisedLane(t, st)
	ctx := context.Background()
	head, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	insertPremortemRow(t, path, "fail") // round 1's pre-mortem, round 2 at this head
	secondReviseAtSameHead(t, st)

	// The premise, asserted rather than assumed.
	after, err := st.StageHead(ctx, 1)
	if err != nil {
		t.Fatalf("stage head: %v", err)
	}
	if after != head {
		t.Fatalf("the head moved across two revise closes (%d -> %d) — with a moved head this test is vacuous",
			head, after)
	}

	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if strings.Contains(body, `<span class="checker fail">premortem</span>`) {
		t.Error("the chip still shows round 1's verdict after a second revise opened round 3 — the lane is " +
			"blocked and the page says the seat is done")
	}
	if !strings.Contains(body, `<span class="checker pending">premortem</span>`) {
		t.Error("a lane blocked on the SECOND revise's missing pre-mortem should render a pending premortem chip")
	}
}

// D5 (R4, coverage F1) — GREEN PIN closing a mutation gap. Once the loop-back
// happens the head moves, the revise no longer stands at it, and the seat is not
// owed: no premortem chip. Dropping the head clause from the window predicate
// currently leaves the whole package green while every lane that ever revised
// grows a permanent false "blocked" chip.
//
// The drift check at the new head is load-bearing: without it the chip block
// does not render at all and this test — and the mutation it is meant to catch —
// would both pass vacuously. The security chip assertion proves the block
// rendered.
func TestNoPremortemChipAfterTheLoopBackMovedTheHead(t *testing.T) {
	st, path := premortemLaneStore(t)
	revisedLane(t, st)
	insertPremortemRow(t, path, "pass")

	advance(t, st, "red", "green") // the loop-back the pre-mortem unlocked
	driftPass(t, st)               // so the chip block renders at the new head

	s := New(st)
	noDiff(s)
	body := getBody(t, s)
	if !strings.Contains(body, `<span class="checker pending">security</span>`) {
		t.Fatal("the chip block did not render at the new head — without it this test cannot detect the " +
			"missing head clause it exists for")
	}
	if strings.Contains(body, ">premortem<") {
		t.Error("a lane past its loop-back renders a premortem chip: the revise no longer stands at the " +
			"current head, so the seat is not owed and the chip is a permanent false 'blocked' signal")
	}
}
