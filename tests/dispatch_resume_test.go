package tests

import "testing"

// TestResumedReReviewDoesNotWeakenGates is criterion 5's guard, and it is a
// CHARACTERIZATION PIN, not a red->green: Half A of task 105 never touches
// review.go, so the review gates already behave this way and this test is GREEN
// from the start. That it STAYS green is the evidence — it proves a resumed
// reviewer's re-review is byte-identical to a cold seat's at the gate: a new
// report at the new head, in the same round, from the same checker; the H1
// report is superseded (no longer counted) but still present in the log; and
// the missing set counts the H2 report, so the round is not weakened.
//
// It drives only the EXISTING tool surface (task_advance / drift_check /
// review_report / task_read), so it compiles and runs today. The dispatch
// handle is not in review_reports at all, so mago cannot even tell a resumed
// report from a cold one — which is exactly why resume cannot weaken the gate.
func TestResumedReReviewDoesNotWeakenGates(t *testing.T) {
	t.Parallel()
	cs := newTestClient(t)
	callEnvelope(t, cs, "task_create", map[string]any{"subject": "resume-safe review"})
	toGreen(t, cs, 1) // H1 = the green head
	driftPass(t, cs, 1)

	// The security seat reports at H1: security is now counted for round 1.
	rep1 := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "reviewed at H1"})
	if rep1["ok"] != true {
		t.Fatalf("first security report not ok: %v", rep1)
	}
	if toStringSet(rep1["missing"])["security"] {
		t.Fatalf("security missing right after it reported at H1: %v", rep1["missing"])
	}

	// The fix lands: a fresh red->green cycle moves the head to H2. This is the
	// resume case — the same seat is resumed to re-review the fix.
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "red", "evidence": "fix: failing again"})
	callEnvelope(t, cs, "task_advance", map[string]any{"task_id": 1, "to_stage": "green", "evidence": "fix: passing"})
	driftPass(t, cs, 1) // the drift gate re-applies at the new head

	// The resumed seat re-reports at H2, in the SAME round. The missing set must
	// count the H2 report (security not missing) — the gate is not weakened.
	rep2 := callEnvelope(t, cs, "review_report", map[string]any{
		"task_id": 1, "checker": "security", "verdict": "pass", "report": "re-reviewed the fix at H2"})
	if rep2["ok"] != true {
		t.Fatalf("resumed security re-report not ok: %v", rep2)
	}
	if round, _ := rep2["round"].(float64); round != 1 {
		t.Errorf("re-report round = %v, want still round 1 (no decision closed)", rep2["round"])
	}
	missing := toStringSet(rep2["missing"])
	if missing["security"] {
		t.Errorf("security counted as missing after re-reporting at H2 — the gate weakened: %v", rep2["missing"])
	}
	if !missing["validity"] || !missing["coverage"] {
		t.Errorf("validity and coverage should still be missing at H2: %v", rep2["missing"])
	}

	// The H1 report is superseded (no longer round 1's operative security
	// verdict) but STILL PRESENT in the log: two security rows, at two heads.
	// detail=full returns superseded rows (operative=false), which the default
	// operative view omits.
	read := callEnvelope(t, cs, "task_read", map[string]any{"task_id": 1, "detail": "full"})
	reports, ok := read["review_reports"].([]any)
	if !ok {
		t.Fatalf("review_reports = %v, want the report log", read["review_reports"])
	}
	var securityHeads []float64
	for _, r := range reports {
		row := r.(map[string]any)
		if row["checker"] == "security" {
			securityHeads = append(securityHeads, row["stage_log_id"].(float64))
		}
	}
	if len(securityHeads) != 2 {
		t.Fatalf("security report rows = %d, want 2 (the superseded H1 row still present beside the H2 one)", len(securityHeads))
	}
	if securityHeads[1] <= securityHeads[0] {
		t.Errorf("second security report head %v is not newer than the first %v — the supersede did not move the head",
			securityHeads[1], securityHeads[0])
	}
}

// toStringSet flattens a reply field of []any strings into a membership set.
func toStringSet(v any) map[string]bool {
	out := map[string]bool{}
	if arr, ok := v.([]any); ok {
		for _, e := range arr {
			if s, ok := e.(string); ok {
				out[s] = true
			}
		}
	}
	return out
}
