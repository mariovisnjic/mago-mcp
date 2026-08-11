package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// findingRecordInput is the argument schema for finding_record. Like taskReadInput
// the fields carry no jsonschema tags: findingRecordSchema declares them, because
// `seat` and `class` are ENUMS and a jsonschema tag can only carry a description —
// and a guessed class is exactly what would hollow out the triage vocabulary.
type findingRecordInput struct {
	TaskID    int64  `json:"task_id"`
	Seat      string `json:"seat"`
	Title     string `json:"title"`
	Narrative string `json:"narrative"`
	Citation  string `json:"citation"`
	Class     string `json:"class"`
	Round     int    `json:"round,omitempty"`
	Required  bool   `json:"required,omitempty"`
}

// findingRecordSchema is the repo's second explicit InputSchema (task_read has
// the other), for the same reason: the SDK validates each enum BEFORE the handler
// runs, so a wrong seat or class comes back naming the legal values instead of
// landing a row whose provenance or triage is a guess.
func findingRecordSchema() *jsonschema.Schema {
	enum := func(values []string) []any {
		out := make([]any, 0, len(values))
		for _, v := range values {
			out = append(out, v)
		}
		return out
	}
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"task_id": {
				Type:        "integer",
				Description: "id of the task the finding was raised on",
			},
			"seat": {
				Type:        "string",
				Enum:        enum(store.ValidFindingSeats),
				Description: "the seat that raised it — provenance, nothing filters on it. Wider than the review roster on purpose: consolidator and drift raise findings too, and author is a note raised outside any round",
			},
			"title": {
				Type:        "string",
				Description: "one line naming the failure, the way a next-round reader would scan for it",
			},
			"narrative": {
				Type:        "string",
				Description: "the narrated failure, verbatim: \"X happens, then Y breaks\". A finding that cannot be narrated as a concrete failure is what the false-positive screen drops",
			},
			"citation": {
				Type:        "string",
				Description: "the file:line the failure is at — the citation the screen requires the claim to be verified against",
			},
			"class": {
				Type:        "string",
				Enum:        enum(store.ValidFindingClasses),
				Description: "the triage class: defect = reachable by VALID input (input that honours the task's contract) | latent-note = fails ONLY on input contradicting the contract or the trusted-input model",
			},
			"round": {
				Type:        "integer",
				Description: "the review round it was raised in — provenance; omit (0) for a finding raised outside a round. A required item needs it",
			},
			"required": {
				Type:        "boolean",
				Description: "true for an item a review_close(revise) DEMANDED, which the next round checks off; false (the default) for a note carried forward",
			},
		},
		Required: []string{"task_id", "seat", "title", "narrative", "citation", "class"},
		// The inferred schemas the other tools carry disallow unknown
		// properties; keep that here so a typo'd parameter name is still
		// refused rather than ignored.
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// findingRecordDescription is finding_record's tool description. It carries
// CLAUDE.md's latent-finding triage rule — both classes AND the test that
// distinguishes them — because the description and the schema are the only
// documentation a checker agent reading this tool ever sees: without the
// distinguishing test a checker guesses, and a guessed class makes the vocabulary
// stop meaning anything.
func findingRecordDescription() string {
	return "Record one finding against a task: the narrated failure (\"X happens, then Y breaks\") with its file:line citation, plus the seat that raised it and the round it was raised in (provenance — nothing filters on either; omit `round` for a finding raised outside a round). " +
		"TRIAGE, the line a checker has to know: `defect` = the failure is reachable by VALID input, input that honours the task's contract — a real defect, what review_close(revise) exists for. `latent-note` = it fails ONLY on input contradicting the contract or the trusted-input model — a documented note, carried forward in the record. The distinguishing test is WHERE the failure occurs: on the delivered/valid input, or only on input that violates the contract. " +
		"Pass required:true for an item a review_close(revise) demanded — it needs the round it belongs to, and the next round reads it back with finding_list(required=true). " +
		"A record, not an obligation: no gate consults a finding, so an open one blocks no ship and no completion. Works at any stage and on a closed task — a finding that outlives the task it was found on is the carry-forward case this exists for."
}

// findingRecord stores one finding and returns its id. The store accepts a task in
// any state (see store.RecordFinding, which follows CloseDispatch rather than the
// review writers' reviewOpenTask), so the only refusals here are the vocabulary,
// the empty bodies, and a required item with no round.
func (h *handlers) findingRecord(ctx context.Context, _ *mcp.CallToolRequest, in findingRecordInput) (*mcp.CallToolResult, any, error) {
	seat := strings.TrimSpace(in.Seat)
	if !store.IsValidFindingSeat(seat) {
		return reply.Emit(reply.Fail("invalid-argument", "use one of: "+strings.Join(store.ValidFindingSeats, ", "), "unknown seat: "+truncEcho(seat)))
	}
	class := strings.TrimSpace(in.Class)
	if !store.IsValidFindingClass(class) {
		return reply.Emit(reply.Fail("invalid-argument", "use class defect (reachable by valid input) or latent-note (fails only on input that contradicts the contract)", "unknown class: "+truncEcho(class)))
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return reply.Emit(reply.Fail("invalid-argument", "include a title — one line a next-round reader can scan for", "title is required"))
	}
	narrative := strings.TrimSpace(in.Narrative)
	if narrative == "" {
		return reply.Emit(reply.Fail("invalid-argument", "narrate the failure — \"X happens, then Y breaks\"; a claim that cannot be narrated is what the false-positive screen drops", "narrative is required"))
	}
	citation := strings.TrimSpace(in.Citation)
	if citation == "" {
		return reply.Emit(reply.Fail("invalid-argument", "cite the file:line the failure is at — the screen requires the claim to be verified against the code", "citation is required"))
	}
	if tooLong(title) || tooLong(narrative) || tooLong(citation) {
		return reply.Emit(reply.Fail("invalid-argument", "keep each field under 64KB — narrate the failure and cite file:line instead of pasting code", "a field exceeds the 64KB limit"))
	}
	if in.Round < 0 {
		return reply.Emit(reply.Fail("invalid-argument", "round is the review round the finding was raised in — omit it for a finding raised outside a round", "round must not be negative"))
	}

	id, err := h.store.RecordFinding(ctx, store.NewFinding{
		TaskID:    in.TaskID,
		Round:     in.Round,
		Seat:      seat,
		Title:     title,
		Narrative: narrative,
		Citation:  citation,
		Class:     class,
		Required:  in.Required,
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.NotFound(in.TaskID))
	case errors.Is(err, store.ErrRequiredNeedsRound):
		return reply.Emit(reply.Fail("required-needs-round", "pass the round the review_close(revise) closed — a required item belongs to that round, or the next round's query cannot check it off; omit `required` for a carried note", err.Error()))
	case err != nil:
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	// The reply CONFIRMS what was recorded and asks for nothing. Recording a
	// finding is not a step in any protocol and an open one is not a caveat on a
	// ship: a `next` that read as an obligation would make the record the gate the
	// brief forbids it from being.
	next := fmt.Sprintf("finding %d recorded on task %d — seat %s, class %s, round %d, status open, and nothing about the task changed: no gate consults it",
		id, in.TaskID, seat, class, in.Round)
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":    in.TaskID,
		"finding_id": id,
		"seat":       seat,
		"class":      class,
		"round":      in.Round,
		"required":   in.Required,
		"status":     "open",
	}))
}
