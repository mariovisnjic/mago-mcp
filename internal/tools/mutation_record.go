package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mutationRecordInput is the argument schema for mutation_record — the criterion-1
// payload: the task, the round it was observed in, the mutant label, where and what
// the edit was, the verdict, and the verbatim evidence.
type mutationRecordInput struct {
	TaskID   int64  `json:"task_id" jsonschema:"id of the task the mutation was run against"`
	Round    int    `json:"round" jsonschema:"the review round the run was observed in — the regression's comparison axis, so it must be a real round (>= 1)"`
	Mutant   string `json:"mutant" jsonschema:"the stable LABEL for this edit (e.g. M5) — reuse the SAME label for the same edit across rounds; it is the key mutation_regression matches on"`
	Location string `json:"location" jsonschema:"where the edit was made — file:line or symbol"`
	Edit     string `json:"edit" jsonschema:"what was changed to what"`
	Verdict  string `json:"verdict" jsonschema:"the observed verdict: caught | survived | equivalent | timed-out | not-run"`
	Evidence string `json:"evidence" jsonschema:"the observed proof, verbatim: the failing test name (caught), or the passing output that proves it survived"`
}

// mutationRecordDescription is mutation_record's tool description. It states what a
// mutation run IS, when to record one, what EACH verdict means, and that mago runs
// nothing — because for most agents the schema is the only documentation they read,
// and a verdict left unstated is a verdict a recorder guesses, which makes the
// vocabulary stop meaning anything (the assertion in mutation_record_test.go reads
// this function for exactly those facts).
func mutationRecordDescription() string {
	return "Record one mutation run against a task: a deliberate edit to the code (a MUTANT), the round it was observed in, and the VERDICT a test suite returned for it — the evidence a review round uses to tell a real guard from a test that merely passes. " +
		"mago RUNS NOTHING: it records the verdict you OBSERVED, exactly as `verify` records observed evidence rather than executing anything. There is no exec anywhere in this tool. " +
		"The five verdicts, and the three easy to conflate: `caught` = a test failed on the mutant, so the guard works (evidence is the failing test name); `survived` = the suite stayed green, so the mutant is unkilled and a guard is missing (evidence is that passing output); `equivalent` = a survivor PROVEN semantically equivalent, retired by proof (e.g. exhaustive enumeration), which is NOT the same as a plain survivor; `timed-out` = the run hung and the verdict is undetermined, which is NOT a survivor; `not-run` = the mutant was identified but never executed. " +
		"WHEN to record one: AFTER you observe a mutant's verdict — one row per (round, mutant), and reuse the SAME mutant label for the same edit across rounds, because that label is what mutation_regression matches on to answer \"which mutants changed verdict between rounds\". " +
		"A record, not a gate: a survivor blocks no ship and no completion — a human or the consolidator judges it. Works at any stage and on a closed task, so a sweep reconstructed after the fact still has a home."
}

// mutationRecord stores one mutation run and returns what it recorded. The store
// accepts a task in any state (store.RecordMutationRun follows RecordFinding, not the
// review writers' reviewOpenTask), so the only refusals here are the vocabulary, the
// empty required bodies, an over-long field, and a round below 1 — the same shape as
// verify's unknown-tier and finding_record's whitespace refusals.
func (h *handlers) mutationRecord(ctx context.Context, _ *mcp.CallToolRequest, in mutationRecordInput) (*mcp.CallToolResult, any, error) {
	verdict := strings.TrimSpace(in.Verdict)
	if !store.IsValidMutationVerdict(verdict) {
		return reply.Emit(reply.Fail("invalid-argument",
			"use one of: "+strings.Join(store.ValidMutationVerdicts, ", ")+
				" — caught (a test failed), survived (suite stayed green), equivalent (proven equivalent), timed-out (hung, undetermined), not-run (identified, not executed)",
			"unknown verdict: "+truncEcho(verdict)))
	}
	mutant := strings.TrimSpace(in.Mutant)
	if mutant == "" {
		return reply.Emit(reply.Fail("invalid-argument",
			"include a mutant label (e.g. M5) — it is the stable key mutation_regression matches on across rounds; a blank one makes the diff impossible",
			"mutant is required"))
	}
	location := strings.TrimSpace(in.Location)
	edit := strings.TrimSpace(in.Edit)
	evidence := strings.TrimSpace(in.Evidence)
	if evidence == "" {
		return reply.Emit(reply.Fail("invalid-argument",
			"include the observed evidence — the failing test name (caught), or the passing output that proves it survived; mago records what you observed, it runs nothing",
			"evidence is required"))
	}
	if tooLong(mutant) || tooLong(location) || tooLong(edit) || tooLong(evidence) {
		return reply.Emit(reply.Fail("invalid-argument",
			"keep each field under 64KB — name the failing test or paste the relevant output, not the whole log",
			"a field exceeds the 64KB limit"))
	}
	if in.Round < 1 {
		return reply.Emit(reply.Fail("invalid-argument",
			"round is the regression's comparison axis — pass the review round the run was observed in (>= 1); there is no round 0 to diff against",
			fmt.Sprintf("round must be >= 1: %d", in.Round)))
	}

	run, err := h.store.RecordMutationRun(ctx, in.TaskID, in.Round, mutant, location, edit, verdict, evidence)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	// The reply CONFIRMS what was recorded and asks for nothing — recording a
	// mutation run is not a step in any protocol, and a survivor is not a caveat on a
	// ship, so a `next` that read as an obligation would make the record the gate
	// criterion 3 forbids it from being.
	next := fmt.Sprintf("mutation run %d recorded on task %d — mutant %s, round %d, verdict %s, and nothing about the task changed: no gate consults it",
		run.ID, run.TaskID, run.Mutant, run.Round, run.Verdict)
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":         run.TaskID,
		"mutation_run_id": run.ID,
		"round":           run.Round,
		"mutant":          run.Mutant,
		"verdict":         run.Verdict,
	}))
}
