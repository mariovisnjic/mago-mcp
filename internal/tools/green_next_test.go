package tools

import (
	"strings"
	"testing"
)

// TestGreenNextStrings pins the two variants of the green-stage hint (task
// 33): without a current-head ship the hint walks the close protocol; with
// one it says completion is unlocked and warns that a stage move voids the
// ship. greenNext is a pure string derivation — no store; the call sites
// (task_advance green, review_close ship, the review-gate refusal) pass
// shipped in from Store.ShipCurrent.
func TestGreenNextStrings(t *testing.T) {
	cases := []struct {
		name     string
		shipped  bool
		contains []string
		omits    []string
	}{
		{
			name:     "no current-head ship walks the close protocol",
			shipped:  false,
			contains: []string{"review_scope", "drift_check", "review_consolidate", "review_close"},
			omits:    []string{"completion is unlocked"},
		},
		{
			name:     "current-head ship unlocks completion",
			shipped:  true,
			contains: []string{"completion is unlocked", "task_update status=completed", "voids"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next := greenNext(tc.shipped)
			for _, want := range tc.contains {
				if !strings.Contains(next, want) {
					t.Errorf("greenNext(%v) should contain %q, got %q", tc.shipped, want, next)
				}
			}
			for _, ban := range tc.omits {
				if strings.Contains(next, ban) {
					t.Errorf("greenNext(%v) must not contain %q, got %q", tc.shipped, ban, next)
				}
			}
		})
	}
}
