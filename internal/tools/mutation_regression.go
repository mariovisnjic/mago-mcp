package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The two mutation_regression projections. lean is the DEFAULT — the verdict
// SEQUENCE alone, which is the whole answer to "did this mutant change verdict";
// full adds each run's location/edit/evidence for the mutants you will act on. The
// `limit` ceiling is the SAME at either projection: the reply's size scales with the
// number of mutants, and only full carries the heavy evidence bodies.
const (
	mutationDetailLean = "lean"
	mutationDetailFull = "full"

	// The mutant-row cap. mutation_regression reads all of one task's runs and
	// returns a row per DISTINCT mutant, so the reply scales with the mutant count;
	// a real sweep is tens of mutants, and full carries an evidence body per verdict.
	// So the row count is capped and the cap ANNOUNCES itself — `total` beside
	// `count`, and `issues` naming what was dropped — the way finding_list's does.
	defaultMutationRegressionLimit = 50
	maxMutationRegressionLimit     = 200

	// The bare call must never be refused, so the default has to be legal at the
	// ceiling: 1 <= default <= max. Compile-time, because it is a property of the
	// constants, not of a run — a negative difference does not convert to uint. The
	// pair mirrors finding_list's default-legality guard.
	_ = uint(maxMutationRegressionLimit - defaultMutationRegressionLimit)
	_ = uint(defaultMutationRegressionLimit - 1)
)

// mutationRegressionInput is the argument schema for mutation_regression.
type mutationRegressionInput struct {
	TaskID int64  `json:"task_id" jsonschema:"id of the task whose mutation runs to diff across rounds"`
	Detail string `json:"detail,omitempty" jsonschema:"lean (the default — each mutant's {round, verdict} sequence) | full (adds each run's location/edit/evidence)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"max mutant rows to return (default 50; max 200); when more match, total says how many and issues says what was dropped"`
}

// mutationVerdictEntry is one round's verdict for a mutant. The location/edit/evidence
// fields are omitted at lean (the default), so a lean entry is exactly {round, verdict}
// — the shape the regression exists to surface — and full adds the per-run detail.
type mutationVerdictEntry struct {
	Round    int    `json:"round"`
	Verdict  string `json:"verdict"`
	Location string `json:"location,omitempty"`
	Edit     string `json:"edit,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

// mutationMutantRow is one mutant's verdict history across rounds: the sequence, and
// the diff computed over it — `changed` on any verdict variance, `direction` naming
// the first→last transition (caught→survived is the dangerous "guard stopped
// guarding" signal the design keeps distinct from survived→caught / survived→equivalent).
type mutationMutantRow struct {
	Mutant    string                 `json:"mutant"`
	Changed   bool                   `json:"changed"`
	Direction string                 `json:"direction"`
	Verdicts  []mutationVerdictEntry `json:"verdicts"`
}

// mutationRegression answers criterion 2: which mutants changed verdict between
// rounds on this task. The diff is computed SERVER-side (a design that stores rows
// but leaves the diff to the reader has not delivered it) — grouped by the mutant
// label, each mutant's verdicts ordered by round, the newest run per (round, mutant)
// taken so a re-run supersedes.
func (h *handlers) mutationRegression(ctx context.Context, _ *mcp.CallToolRequest, in mutationRegressionInput) (*mcp.CallToolResult, any, error) {
	detail := strings.TrimSpace(in.Detail)
	if detail == "" {
		detail = mutationDetailLean
	}
	if detail != mutationDetailLean && detail != mutationDetailFull {
		return reply.Emit(reply.Fail("invalid-argument",
			"use detail "+mutationDetailLean+" (the default) or "+mutationDetailFull,
			"unknown detail: "+truncEcho(detail)))
	}
	limit := in.Limit
	if limit == 0 {
		limit = defaultMutationRegressionLimit
	}
	if limit < 1 || limit > maxMutationRegressionLimit {
		return reply.Emit(reply.Fail("invalid-argument",
			fmt.Sprintf("pass a limit between 1 and %d, or omit it for %d", maxMutationRegressionLimit, defaultMutationRegressionLimit),
			fmt.Sprintf("limit out of range: %d", limit)))
	}

	runs, err := h.store.MutationRegressionRuns(ctx, in.TaskID)
	if err != nil {
		return reply.Emit(dbFail(err))
	}

	// Group the newest-per-round rows by mutant. The rows arrive in mutationRunsOrder
	// (mutant asc, then round asc), so consecutive same-mutant rows are one group and
	// each group's verdicts are already round-ascending — the deterministic order the
	// description states and TestMutationRegressionDeterministicOrder pins.
	rows := make([]mutationMutantRow, 0)
	for i := 0; i < len(runs); {
		j := i
		mutant := runs[i].Mutant
		var verdicts []mutationVerdictEntry
		for j < len(runs) && runs[j].Mutant == mutant {
			e := mutationVerdictEntry{Round: runs[j].Round, Verdict: runs[j].Verdict}
			if detail == mutationDetailFull {
				e.Location = runs[j].Location
				e.Edit = runs[j].Edit
				e.Evidence = runs[j].Evidence
			}
			verdicts = append(verdicts, e)
			j++
		}
		changed := false
		for _, v := range verdicts {
			if v.Verdict != verdicts[0].Verdict {
				changed = true
				break
			}
		}
		direction := ""
		if changed {
			direction = verdicts[0].Verdict + "→" + verdicts[len(verdicts)-1].Verdict
		}
		rows = append(rows, mutationMutantRow{Mutant: mutant, Changed: changed, Direction: direction, Verdicts: verdicts})
		i = j
	}

	total := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	count := len(rows)

	changedCount := 0
	for _, r := range rows {
		if r.Changed {
			changedCount++
		}
	}

	next := fmt.Sprintf("%d of %d mutant(s); %d changed verdict between rounds", count, total, changedCount)
	if total == 0 {
		next = "no mutation runs recorded on this task"
	}
	env := reply.OK(next, reply.Envelope{
		"mutants": rows,
		"count":   count,
		"total":   total,
		"limit":   limit,
		"detail":  detail,
	})
	// The cap declares itself: a caller can always tell what it did NOT get and what
	// to do about it — the property "no silent cap" exists to protect.
	if total > count {
		env["issues"] = []string{fmt.Sprintf(
			"%d of %d mutants returned — capped at limit=%d, and the %d left out are the TAIL of the stated order "+
				"(by mutant, then round), not a random sample. Raise `limit` (max %d) to return more",
			count, total, limit, total-count, maxMutationRegressionLimit)}
	}
	return reply.Emit(env)
}
