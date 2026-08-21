package tools

import "github.com/mariovisnjic/mago-mcp/internal/store"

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
// RoundMeta.EffectiveRule() before this runs, so `rule` here is already the
// default-substituted value, never the raw column. EffectiveRule() always
// returns store.DefaultTerminationRule verbatim when nothing was recorded —
// never reformatted — so exact string equality reliably tells "nothing
// recorded" from "a real rule that happens to read the same", and this is the
// ONE place that distinction is made: the default becomes the short pointer,
// and a recorded rule rides back unchanged, verbatim, because AC3 requires it
// echo in full.
func terminationRuleForWire(rule string) string {
	if rule == store.DefaultTerminationRule {
		return terminationRulePointer
	}
	return rule
}
