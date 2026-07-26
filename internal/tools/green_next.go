package tools

// greenCloseProtocol walks the close protocol in order — the review round a
// green task must run before it can complete. It is the recovery hint of the
// review-gate refusal and the core of the green-stage hint below, so the two
// can never drift apart.
const greenCloseProtocol = "run the close protocol on the current code: declare the diff shape with review_scope, record the drift check with drift_check (a pass unlocks the checkers), record each roster checker's report with review_report, record the consolidator's synthesis with review_consolidate, record an observed-evidence run with verify (the artifact actually exercised in its delivery mode), then decide with review_close — a 'ship' (which needs a passing verify) unlocks task_update status=completed"

// greenNext derives the next hint for a task standing at green. shipped is
// Store.ShipCurrent — whether a ship decision exists at the current stage
// head. The hint is derived rather than remembered so it can never lie:
// without a current-head ship it walks the close protocol (completion is
// still locked); with one it says completion is unlocked and warns that a
// stage move voids the ship.
func greenNext(shipped bool) string {
	if shipped {
		return "review shipped at the current head — completion is unlocked: complete the task with task_update status=completed, or task_advance back to 'red' with new failing tests for another cycle (a stage move voids the ship — a new round would be needed)"
	}
	return greenCloseProtocol + ". Or task_advance back to 'red' with new failing tests for another cycle"
}
