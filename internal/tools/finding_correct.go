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

// findingCorrectInput is the argument shape for finding_correct. Like
// findingRecordInput the fields carry no jsonschema tags: findingCorrectSchema
// declares them, because the author vocabulary has to be COMPOSED from
// store.ValidFindingSeats and a struct tag is a compile-time literal that can
// only ever be a hand-copy — round 1's finding 74 was exactly that copy going
// stale (seven seats advertised while the slice held eight).
type findingCorrectInput struct {
	FindingID int64  `json:"finding_id"`
	Text      string `json:"text"`
	Author    string `json:"author"`
}

// findingCorrectSchema is the repo's third explicit InputSchema (task_read and
// finding_record have the others), for finding_record's reason with one
// deliberate difference: the author property carries the seat vocabulary in
// its DESCRIPTION, composed from the shared slice — and deliberately NO Enum.
// An enum is validated by the SDK BEFORE the handler runs, and its refusal is
// a raw validation error rather than an envelope; the handler validates
// instead, so the refusal names the legal seats from the same shared list and
// echoes the rejected value bounded (truncEcho). One slice feeds the field
// text, the tool description and the refusal — none of the three can go stale
// against the others.
func findingCorrectSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"finding_id": {
				Type:        "integer",
				Description: "id of the CLOSED finding whose account this corrects (the finding_id finding_record returned)",
			},
			"text": {
				Type:        "string",
				Description: "the better account — what the close should have said (a corrected figure, a sharpened scope), citing where the truth was measured. Appended verbatim; the close's own evidence is never touched",
			},
			"author": {
				Type:        "string",
				Description: "the seat that speaks: " + strings.Join(store.ValidFindingSeats, " | ") + " — the same vocabulary a finding's own seat draws from",
			},
		},
		Required: []string{"finding_id", "text", "author"},
		// The inferred schemas the other tools carry disallow unknown
		// properties; keep that here so a typo'd parameter name is still
		// refused rather than ignored (findingRecordSchema's rule).
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// findingCorrectDescription is finding_correct's tool description, composed
// here so the seat vocabulary is the shared list joined rather than a
// hand-copied one (the findingListDescription precedent — a hand-written list
// is how prose and validation drift apart; task 114 widens ONE slice).
func findingCorrectDescription() string {
	return "Append one attributable correction to a CLOSED finding's account — a better account of the SAME close (a wrong secondary figure, a sharpened scope), never a re-close: the close's own status/resolution/resolved_by/resolved_at stay untouched and verbatim, and resolved/withdrawn stay terminal. " +
		"The trail rides every finding read as the `corrections` array [{seq, author, text, created_at}], verbatim at every detail level, so a reader arriving at the finding reaches the corrected account without knowing to look anywhere else. " +
		"`author` is the seat that speaks (" + strings.Join(store.ValidFindingSeats, " | ") + "). Refused for an OPEN finding (resolve it first — an open finding's account is written by closing it), an empty or >64KB text, and a trail already at its cap. " +
		"No gate ever consults a correction. For a genuinely NEW failure, use finding_record instead — the correction appendix is for errata, which the finding-class vocabulary deliberately excludes."
}

// findingCorrect appends one better account to a closed finding's trail. The
// store guards the finding's status (ErrFindingOpen — the dual of
// finding_resolve's ErrFindingClosed: the two tools guard the same line from
// opposite sides), and like the other findings writers there is no task-status
// guard: a carried note's account is normally improved long after its task
// shipped.
func (h *handlers) findingCorrect(ctx context.Context, _ *mcp.CallToolRequest, in findingCorrectInput) (*mcp.CallToolResult, any, error) {
	author := strings.TrimSpace(in.Author)
	if !store.IsValidFindingSeat(author) {
		return reply.Emit(reply.Fail("invalid-argument",
			"pass author as the seat that speaks: one of "+strings.Join(store.ValidFindingSeats, ", ")+
				" — the same vocabulary a finding's own seat draws from, so the trail's provenance reads like the finding's",
			"unknown author: "+truncEcho(author)))
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return reply.Emit(reply.Fail("invalid-argument",
			"state the better account — what the close should have said, and where the corrected figure was measured; an empty correction corrects nothing",
			"text is required"))
	}
	if tooLong(text) {
		return reply.Emit(reply.Fail("invalid-argument",
			"keep the correction under 64KB — state the corrected figure and cite the records that measured it, don't paste them",
			"text exceeds the 64KB limit"))
	}

	f, err := h.store.RecordFindingCorrection(ctx, in.FindingID, author, text)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.Fail("not-found",
			fmt.Sprintf("verify with finding_list(finding_id=%d) — it looks up by id alone, regardless of status "+
				"(finding_correct only ever acts on a CLOSED finding, which finding_list's own default excludes)",
				in.FindingID),
			fmt.Sprintf("no finding with id %d", in.FindingID)))
	case errors.Is(err, store.ErrFindingOpen):
		// Composed from the row the store read: the refusal names the state it
		// collided with and the one route that produces the close a correction
		// needs. Not a db-error — a retry sends the same call to the same wall.
		return reply.Emit(reply.Fail("not-closed",
			fmt.Sprintf("finding %d is still open — a correction is a better account of a CLOSE, and this finding "+
				"has no close yet. finding_resolve it first (with the evidence that closes it); an open finding's "+
				"account is written by resolving it, not by correcting it", f.ID),
			fmt.Sprintf("finding %d is open, not closed", f.ID)))
	case errors.Is(err, store.ErrCorrectionLimit):
		return reply.Emit(reply.Fail("invalid-argument",
			fmt.Sprintf("finding %d already carries %d corrections — the cap exists because an append-only trail on "+
				"a terminal row can only grow, and a trail past the reply budget becomes a permanent byte-trim "+
				"blocker. A trail this long is a process signal: consolidate what the record needs into the task's "+
				"review records instead", f.ID, len(f.Corrections)),
			fmt.Sprintf("finding %d is at the correction cap", f.ID)))
	case errors.Is(err, store.ErrNoCorrectionText):
		return reply.Emit(reply.Fail("invalid-argument",
			"state the better account — what the close should have said", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	// The new row is the trail's last element (RecordFindingCorrection returns
	// the finding with the full trail attached, read in the writing
	// transaction). The text is deliberately NOT echoed back — the record is
	// readable at finding_list, and a 64KB legal text riding the echo is the
	// oversized-success class the reply budget exists to backstop, not to feed.
	c := f.Corrections[len(f.Corrections)-1]
	next := fmt.Sprintf("correction %d appended to finding %d — the close's own evidence stays untouched and "+
		"verbatim on the record; the full trail rides the `corrections` array on every finding read "+
		"(finding_list, task_read)", c.Seq, f.ID)
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":     f.TaskID,
		"finding_id":  f.ID,
		"seq":         c.Seq,
		"author":      c.Author,
		"created_at":  c.CreatedAt,
		"corrections": len(f.Corrections),
	}))
}
