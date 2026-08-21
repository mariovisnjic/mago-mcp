package tools

// terminationRulePointer is what a reply carries for termination_rule when
// the active rule is still the untouched default — a short pointer back to
// review_scope's own tool description, which now carries the full default
// text verbatim (TestReviewScopeDescriptionCarriesTheDefaultTerminationRule).
// Paid once per session (an MCP client fetches tools/list once) instead of on
// every review_scope/task_read call and every revise close, which is what the
// ~700-byte default used to cost on each of those (task 156's own root-cause
// measurement).
const terminationRulePointer = "no termination_rule is recorded — the default floor lives in review_scope's " +
	"tool description (paid once per session); review_close(termination_rule=...) records a custom one."

// terminationRuleForWire is task 156's shrink of the routine termination_rule
// echo. review_scope and task_read both resolve the rule through
// RoundMeta.EffectiveRuleWithSource() before this runs, so `rule` here is
// already the default-substituted value and `recorded` already says whether a
// review_close actually wrote that text (as opposed to it being the
// substituted default). recorded is the caller's job to determine — content
// equality against store.DefaultTerminationRule used to stand in for it here,
// but that misclassifies a caller who explicitly records a termination_rule
// byte-identical to the default text as "never recorded" (task 156 round 2,
// finding TestExplicitlyRecordedDefaultTextIsFencedNotPointered). The default
// becomes the short pointer only when nothing was recorded; a recorded rule —
// even one that reads the same as the default — rides back unchanged,
// verbatim, because AC3 requires it echo in full.
func terminationRuleForWire(recorded bool, rule string) string {
	if !recorded {
		return terminationRulePointer
	}
	return rule
}
