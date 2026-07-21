package dashboard

import (
	"strings"
	"testing"
)

// TestLaneHeaderLeadsWithName defines the dashboard half of task 20: the
// lane header shows the task's obvious name first, the id second, then the
// full subject — not a bare number as the headline.
func TestLaneHeaderLeadsWithName(t *testing.T) {
	st := newStoreWithLane(t) // task 1, subject "Dashboard me"
	s := New(st)
	noDiff(s)

	body := getBody(t, s)
	// Name first, id second, then the full subject — pinned as the exact
	// header markup so a hex color's "#1" elsewhere can't satisfy it.
	if !strings.Contains(body, `<h2>dashboard-me <span class="muted">#1</span> — Dashboard me`) {
		t.Errorf("lane header should lead with the name, then the id, then the subject; body: %.400s", body)
	}
}
