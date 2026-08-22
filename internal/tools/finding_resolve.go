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

// findingResolveInput is the argument schema for finding_resolve.
type findingResolveInput struct {
	FindingID      int64  `json:"finding_id" jsonschema:"id of the finding to close (the finding_id finding_record returned)"`
	Status         string `json:"status" jsonschema:"how it leaves open: resolved (the failure is gone) | withdrawn (it was not a real failure after all)"`
	Resolution     string `json:"resolution" jsonschema:"the evidence that closed it — a task id, a commit subject, or the stated reason for withdrawal. Required for BOTH statuses: an empty one is refused"`
	ResolvedByTask int64  `json:"resolved_by_task,omitempty" jsonschema:"optional: the id of the task that closed it"`
}

// findingResolve closes one finding with the evidence that closed it. The store
// has no task-status guard (see store.ResolveFinding): a carried note is normally
// closed long after the task it was raised on shipped. It does guard the FINDING's
// own status — a close is not repeatable, since the second one would overwrite the
// first's evidence (store.ErrFindingClosed).
func (h *handlers) findingResolve(ctx context.Context, _ *mcp.CallToolRequest, in findingResolveInput) (*mcp.CallToolResult, any, error) {
	status := strings.TrimSpace(in.Status)
	if !store.IsValidFindingClosing(status) {
		return reply.Emit(reply.Fail("invalid-argument", "use status "+strings.Join(store.ValidFindingClosings, " or ")+" — a finding never goes back to open, which would erase the resolution", "unknown status: "+truncEcho(status)))
	}
	resolution := strings.TrimSpace(in.Resolution)
	if resolution == "" {
		return reply.Emit(reply.Fail("invalid-argument", "state what closed it — a task id, a commit subject, or the reason for withdrawal; a status flip with no evidence is not a record of anything", "resolution is required"))
	}
	if tooLong(resolution) {
		return reply.Emit(reply.Fail("invalid-argument", "keep the resolution under 64KB — name what closed it, don't paste the diff", "resolution exceeds the 64KB limit"))
	}

	f, err := h.store.ResolveFinding(ctx, in.FindingID, status, resolution, in.ResolvedByTask)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply.Emit(reply.Fail("not-found",
			fmt.Sprintf("verify with finding_list(finding_id=%d) — it looks up by id alone, regardless of status", in.FindingID),
			fmt.Sprintf("no finding with id %d", in.FindingID)))
	case errors.Is(err, store.ErrNoResolvingTask):
		// The other id in this call. Named separately from the finding's, because
		// "not found" with the wrong id in it is a refusal the caller cannot act on.
		return reply.Emit(reply.Fail("not-found",
			"verify resolved_by_task with task_list, or omit it and name what closed the finding in `resolution` — mago is git-blind, so a commit subject is text you pass",
			fmt.Sprintf("no task with id %d to resolve the finding", in.ResolvedByTask)))
	case errors.Is(err, store.ErrFindingClosed):
		// Composed from the row the store READ, not from the arguments: the caller
		// has to see which close it collided with and what evidence that close
		// carries before deciding the record is wrong. Not a db-error — nothing is
		// wrong with the server, and the same call retried lands here again.
		//
		// The advice discriminates TWO routes, because they are not the same act:
		// a better account of the SAME close (a wrong figure, a sharpened scope)
		// is an erratum, which the finding-class vocabulary deliberately excludes
		// (findings.go: 'defect' and 'latent-note' would both misdescribe it) —
		// it goes to finding_correct, the appendix built for exactly this. Only a
		// genuinely NEW narratable failure is a finding_record.
		return reply.Emit(reply.Fail("already-closed",
			fmt.Sprintf("finding %d is already %s, and its close carries the evidence %q — a finding leaves open "+
				"once, so this would overwrite that record rather than correct it. For a better account of the "+
				"SAME close (a wrong figure, a sharpened scope), append it with finding_correct — the close stays "+
				"verbatim, the correction rides beside it. Only a genuinely NEW failure is a finding_record",
				f.ID, f.Status, truncEcho(f.Resolution)),
			fmt.Sprintf("finding %d is %s, not open", f.ID, f.Status)))
	case errors.Is(err, store.ErrNoResolution):
		return reply.Emit(reply.Fail("invalid-argument", "state what closed it — a task id, a commit subject, or the reason for withdrawal", err.Error()))
	case err != nil:
		return reply.Emit(dbFail(err))
	}

	next := "finding " + status + " with the evidence on the record — it drops out of the outstanding set (finding_list's default) and stays readable at status=" + status
	return reply.Emit(reply.OK(next, reply.Envelope{
		"task_id":     f.TaskID,
		"finding_id":  f.ID,
		"title":       f.Title,
		"status":      f.Status,
		"resolution":  f.Resolution,
		"resolved_by": f.ResolvedBy,
		"resolved_at": f.ResolvedAt,
	}))
}
