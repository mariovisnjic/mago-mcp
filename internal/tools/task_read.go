package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mariovisnjic/mago-mcp/internal/reply"
	"github.com/mariovisnjic/mago-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The three detail levels. `operative` is the default, so a caller that passes
// nothing gets the bounded read.
const (
	detailManifest  = "manifest"
	detailOperative = "operative"
	detailFull      = "full"
)

// readSections is the ONE list of selectable sections: taskReadSchema's item
// enum, the default selection and the projection below all read it, so the
// history a later task adds is one entry here plus its manifest reader — not a
// new parameter.
var readSections = []string{
	"brief", "brief_addenda", "stage_log", "drift_checks", "verify_runs",
	"review_scopes", "review_reports", "review_decisions", "review_consolidations",
}

// askedForByName are the sections a caller must select explicitly. The composed
// brief already carries every addendum's text verbatim, so returning both ships
// each addendum twice per read.
var askedForByName = map[string]bool{"brief_addenda": true}

// taskReadInput is the argument schema for task_read. Detail and Sections carry
// no jsonschema tag: taskReadSchema declares them instead, because a `jsonschema`
// tag can only carry a description and an ENUM is what turns a guessed value
// into a naming-the-legal-values refusal rather than a payload the caller did
// not ask for.
type taskReadInput struct {
	TaskID   int64    `json:"task_id"`
	Detail   string   `json:"detail,omitempty"`
	Sections []string `json:"sections,omitempty"`
}

// taskReadSchema is the repo's one explicit InputSchema — everywhere else the
// SDK infers it from the input struct. The deviation buys two things inference
// cannot express: the SDK validates `detail` and each `sections` entry against
// their enum BEFORE the handler runs (so "summary" or "reports" comes back
// naming the legal values, instead of silently returning the wrong payload),
// and it applies the `default` so an omitted `detail` reaches the handler as
// "operative".
func taskReadSchema() *jsonschema.Schema {
	sections := make([]any, 0, len(readSections))
	for _, s := range readSections {
		sections = append(sections, s)
	}
	// An empty array is a caller that built its list programmatically and came up
	// with nothing. Read as an omitted field it would return the maximal payload,
	// so minItems makes it a refusal the SDK raises before the handler — the same
	// reason the enums are declared rather than inferred.
	atLeastOneSection := 1
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"task_id": {
				Type:        "integer",
				Description: "id of the task to read",
			},
			"detail": {
				Type:        "string",
				Enum:        []any{detailManifest, detailOperative, detailFull},
				Default:     json.RawMessage(`"` + detailOperative + `"`),
				Description: "how much of each history to return: manifest (shape only — every body replaced by its <body>_bytes size, each gate-bearing row still carrying `operative`), operative (the default — only the rows the gates still consult at the current stage head), full (every row ever recorded, each gate-bearing one flagged)",
			},
			"sections": {
				Type:        "array",
				Items:       &jsonschema.Schema{Type: "string", Enum: sections},
				MinItems:    &atLeastOneSection,
				Description: "return only these sections; omit for the composed brief plus every history except brief_addenda. An EMPTY array is refused — selecting nothing asks for nothing, and reading it as \"everything\" is the unbounded payload again",
			},
		},
		Required: []string{"task_id"},
		// The inferred schemas the other tools carry disallow unknown
		// properties; keep that here so a typo'd parameter name is still
		// refused rather than ignored.
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// taskReadDescription is task_read's tool description. It lives here rather than
// inline in tools.go with the others for the same reason taskReadSchema does: the
// section names it lists ARE readSections, joined, so the history a later task
// adds reaches the prose an agent reads by the same edit that reaches the
// schema's item enum. Retyped beside the list the two drift, and the new section
// is selectable but undocumented — which, the description being the only
// documentation there is, means unusable.
func taskReadDescription() string {
	return "Read one task by id — its fields plus the recorded histories (stage log, drift checks, verify runs, review scopes/reports/consolidations/decisions), or a not-found envelope. " +
		"BOUNDED: `detail` picks how much of each history comes back. manifest = the shape only, every body replaced by its size (<body>_bytes) and each gate-bearing row still carrying `operative` — a couple hundred bytes a row, scaling with how MANY rows a task has rather than how big they are, so read this FIRST and then fetch what is worth paying for. " +
		"operative = the DEFAULT: the same rows, bodies included, minus the non-operative ones — which only exist once rounds have closed, so a task still in its first round saves nothing, and one with three closed rounds behind it pays roughly half of full. " +
		"full = every row ever recorded, each gate-bearing one carrying `operative` — hundreds of KB on a task with several rounds. " +
		"Non-operative means rows the gates no longer consult at the current stage head: a superseded drift or verify re-run, a scope declaration or checker report pinned to an older head or an older round, a consolidation a later report outran. " +
		"`sections` narrows the payload to any of " + strings.Join(readSections, ", ") + "; omitted it returns the composed brief (the original plus every addendum, verbatim) and every history EXCEPT brief_addenda, whose text the composed brief already carries. An empty array is refused, and asking for brief AND brief_addenda together degrades the addenda to seq/text_bytes/created_at (declared in `issues`) so the text still ships once. " +
		"Every reply carries stage_head, round (in progress), operative_round, required_roster and shipped_at_head, so a reader can check the freshness verdict rather than trust it."
}

// taskRead returns one task by id, or a not-found envelope. What comes back is
// scoped by `detail` and `sections` — see taskReadSchema and the tool
// description.
func (h *handlers) taskRead(ctx context.Context, _ *mcp.CallToolRequest, in taskReadInput) (*mcp.CallToolResult, any, error) {
	task, err := h.store.GetTask(ctx, in.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return reply.Emit(reply.NotFound(in.TaskID))
	}
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}

	// The schema validates the enum and applies the default before this runs;
	// normalising anything else to the default keeps a direct Go caller from
	// falling into an unnamed level.
	detail := in.Detail
	if detail != detailManifest && detail != detailFull {
		detail = detailOperative
	}
	want := wantedSections(in.Sections)
	out, err := h.readTask(ctx, task, detail, want)
	if err != nil {
		return reply.Emit(reply.Fail("db-error", "check server logs, then retry", err.Error()))
	}
	env := reply.OK(readNext[detail], out)
	// Both brief sections asked for at once: readTask returned the addenda
	// degraded, so say so — a reader who asked for the text and got byte counts
	// is owed the reason, not left to conclude the addenda are empty.
	if detail != detailManifest && want["brief"] && want["brief_addenda"] {
		env["issues"] = []string{"brief_addenda degraded to seq/text_bytes/created_at: the composed brief " +
			"already carries every addendum's text verbatim, so returning both would transmit it twice"}
	}
	return reply.Emit(env)
}

// readNext tells the reader what it just got — and, at the default level, that
// rows were left out, so an empty history is never mistaken for a task with no
// history.
var readNext = map[string]string{
	detailOperative: "task loaded (detail=operative): only the rows the gates still consult at stage_head — the non-operative ones were omitted. detail=full returns them flagged; detail=manifest returns sizes without bodies",
	detailFull:      "task loaded (detail=full): every recorded row, each gate-bearing one carrying `operative` — false means the gates no longer consult it at stage_head",
	detailManifest:  "task manifest loaded (detail=manifest): every row's shape, each body replaced by its <body>_bytes size — re-read with sections=[...] for the bodies worth paying for",
}

// wantedSections resolves the sections parameter. An explicit list is taken as
// given — the schema's item enum already refused anything unknown — and an
// omitted one means every section except the ones a caller must name.
func wantedSections(selected []string) map[string]bool {
	want := map[string]bool{}
	if len(selected) > 0 {
		for _, s := range selected {
			want[s] = true
		}
		return want
	}
	for _, s := range readSections {
		want[s] = !askedForByName[s]
	}
	return want
}

// readTask builds the reply for one task at one detail level. Any DB error comes
// back raw for the caller to render as a single db-error refusal.
func (h *handlers) readTask(ctx context.Context, task store.Task, detail string, want map[string]bool) (reply.Envelope, error) {
	id := task.ID
	manifest := detail == detailManifest
	operativeOnly := detail == detailOperative

	out := reply.Envelope{
		"task_id":    task.ID,
		"subject":    task.Subject,
		"name":       task.DisplayName(),
		"status":     task.Status,
		"stage":      task.Stage,
		"created_at": task.CreatedAt,
		"updated_at": task.UpdatedAt,
	}
	if task.WorktreePath != "" {
		out["branch"] = task.Branch
		out["worktree_path"] = task.WorktreePath
		out["watch_command"] = watchCommand(task.WorktreePath)
	}

	// The freshness anchors, each from the store function the gates use. They
	// are returned whatever the sections ask for, so a reader can VERIFY the
	// server's staleness verdict instead of trusting it.
	head, err := h.store.StageHead(ctx, id)
	if err != nil {
		return nil, err
	}
	roster, err := h.store.RequiredRosterCurrent(ctx, id)
	if err != nil {
		return nil, err
	}
	shipped, err := h.store.ShipCurrent(ctx, id)
	if err != nil {
		return nil, err
	}
	// Read at every detail level, bodies excluded: the round arithmetic needs
	// every report's (round, head) pair and the count of closed rounds even
	// when the caller asked for neither section.
	reportShapes, decisionShapes, err := h.store.ReviewLogManifest(ctx, id)
	if err != nil {
		return nil, err
	}
	reportKey := func(r *store.ReviewReportManifest) (int, int64) { return r.Round, r.StageLogID }
	round := len(decisionShapes) + 1
	opRound := operativeRound(reportShapes, head, round, reportKey)

	out["stage_head"] = head
	out["round"] = round
	out["operative_round"] = opRound
	out["required_roster"] = roster
	out["shipped_at_head"] = shipped

	// The composed brief: the original plus every appended addendum, in order
	// (task_amend_brief). The raw addenda are a section of their own, so the
	// text ships once per reply.
	if want["brief"] {
		brief, err := h.store.ComposedBrief(ctx, id)
		if err != nil {
			return nil, err
		}
		if manifest {
			out["brief_bytes"] = len(brief)
		} else if brief != "" {
			out["brief"] = brief
		}
	}
	if want["brief_addenda"] {
		// Asked for alongside the brief, the addenda degrade to their manifest
		// projection: the composed brief above already carries every addendum's
		// text, so returning both verbatim transmits it twice — the duplication
		// criterion 5 names, restored by the parameter meant to bound the payload.
		// The BRIEF keeps the text, not the addenda: the meaning of the `brief`
		// key must not depend on what else `sections` asked for.
		if manifest || want["brief"] {
			addenda, err := h.store.BriefAddendaManifest(ctx, id)
			if err != nil {
				return nil, err
			}
			out["brief_addenda"] = addenda
		} else {
			addenda, err := h.store.BriefAddenda(ctx, id)
			if err != nil {
				return nil, err
			}
			out["brief_addenda"] = addenda
		}
	}

	// The stage history — the task's TDD audit trail, and the only history no
	// gate ever calls superseded: it IS the head. Never filtered, never
	// flagged; omitting it is "not asked for", never "stale".
	if want["stage_log"] {
		if manifest {
			log, err := h.store.StageLogManifest(ctx, id)
			if err != nil {
				return nil, err
			}
			out["stage_log"] = log
		} else {
			log, err := h.store.StageLog(ctx, id)
			if err != nil {
				return nil, err
			}
			out["stage_log"] = log
		}
	}

	// The drift history: every cheap-pass run between green and review. Only
	// the newest at the head gates.
	if want["drift_checks"] {
		if manifest {
			rows, err := h.store.DriftLogManifest(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := newestAtHead(rows, head, func(c *store.DriftCheckManifest) int64 { return c.StageLogID })
			out["drift_checks"] = apply(rows, mask, operativeOnly,
				func(c *store.DriftCheckManifest) **bool { return &c.Operative })
		} else {
			rows, err := h.store.DriftLog(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := newestAtHead(rows, head, func(c *store.DriftCheck) int64 { return c.StageLogID })
			out["drift_checks"] = apply(rows, mask, operativeOnly,
				func(c *store.DriftCheck) **bool { return &c.Operative })
		}
	}

	// The verify history: every recorded verify run, in the order they ran.
	// Same key as drift — but a stale verify gates only the ship and
	// completion, never a revise and never a report.
	if want["verify_runs"] {
		if manifest {
			rows, err := h.store.VerifyLogManifest(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := newestAtHead(rows, head, func(v *store.VerifyRunManifest) int64 { return v.StageLogID })
			out["verify_runs"] = apply(rows, mask, operativeOnly,
				func(v *store.VerifyRunManifest) **bool { return &v.Operative })
		} else {
			rows, err := h.store.VerifyLog(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := newestAtHead(rows, head, func(v *store.VerifyRun) int64 { return v.StageLogID })
			out["verify_runs"] = apply(rows, mask, operativeOnly,
				func(v *store.VerifyRun) **bool { return &v.Operative })
		}
	}

	// The scope declarations: each round's declared diff shape and roster. A
	// stale declaration makes the round STRICTER, not laxer — the roster falls
	// back to all three checkers — which is why required_roster above is
	// returned unconditionally and outlives the row being filtered out.
	if want["review_scopes"] {
		if manifest {
			rows, err := h.store.ScopeLogManifest(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := newestAtHead(rows, head, func(s *store.ReviewScopeManifest) int64 { return s.StageLogID })
			out["review_scopes"] = apply(rows, mask, operativeOnly,
				func(s *store.ReviewScopeManifest) **bool { return &s.Operative })
		} else {
			rows, err := h.store.ScopeLog(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := newestAtHead(rows, head, func(s *store.ReviewScope) int64 { return s.StageLogID })
			out["review_scopes"] = apply(rows, mask, operativeOnly,
				func(s *store.ReviewScope) **bool { return &s.Operative })
		}
	}

	// And the review history: every checker report, each round's consolidation,
	// and every round decision. Reports are keyed on round AND head; decisions
	// are keyed on MAX(id), so they are never filtered and carry no per-row
	// flag — shipped_at_head above is their answer.
	if want["review_reports"] || want["review_decisions"] {
		if manifest {
			if want["review_reports"] {
				mask := roundAtHead(reportShapes, opRound, head, reportKey)
				out["review_reports"] = apply(reportShapes, mask, operativeOnly,
					func(r *store.ReviewReportManifest) **bool { return &r.Operative })
			}
			if want["review_decisions"] {
				out["review_decisions"] = decisionShapes
			}
		} else {
			reports, decisions, err := h.store.ReviewLog(ctx, id)
			if err != nil {
				return nil, err
			}
			if want["review_reports"] {
				mask := roundAtHead(reports, opRound, head,
					func(r *store.ReviewReport) (int, int64) { return r.Round, r.StageLogID })
				out["review_reports"] = apply(reports, mask, operativeOnly,
					func(r *store.ReviewReport) **bool { return &r.Operative })
			}
			if want["review_decisions"] {
				out["review_decisions"] = decisions
			}
		}
	}

	if want["review_consolidations"] {
		// The watermark an operative consolidation must still carry: the
		// round's live report pile at this head.
		pile, err := h.store.ReportsHeadAt(ctx, id, opRound, head)
		if err != nil {
			return nil, err
		}
		if manifest {
			rows, err := h.store.ConsolidationLogManifest(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := signedThePile(rows, opRound, head, pile,
				func(c *store.ReviewConsolidationManifest) (int, int64, int64) {
					return c.Round, c.StageLogID, c.ReportsHead
				})
			out["review_consolidations"] = apply(rows, mask, operativeOnly,
				func(c *store.ReviewConsolidationManifest) **bool { return &c.Operative })
		} else {
			rows, err := h.store.ConsolidationLog(ctx, id)
			if err != nil {
				return nil, err
			}
			mask := signedThePile(rows, opRound, head, pile,
				func(c *store.ReviewConsolidation) (int, int64, int64) {
					return c.Round, c.StageLogID, c.ReportsHead
				})
			out["review_consolidations"] = apply(rows, mask, operativeOnly,
				func(c *store.ReviewConsolidation) **bool { return &c.Operative })
		}
	}

	return out, nil
}
