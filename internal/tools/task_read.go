package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"premortems", "findings", "mutation_runs",
}

// askedForByName are the sections a caller must select explicitly: they are
// selectable and documented like any other, but wantedSections leaves them OUT of
// the default selection, so only a `sections` list that names one returns it.
//
// Two different reasons put a section here, and both have to stay stated or the
// map's justification stops covering its contents:
//
//   - DUPLICATION — the composed brief already carries every addendum's text
//     verbatim, so returning brief_addenda alongside it ships each addendum twice
//     per read.
//   - SIZE — the section is emitted VERBATIM at every level but manifest, ~1,064.9 B
//     a row against the ~460.9 B a manifest row costs, so task 83's own 21 notes
//     model ~22 KB verbatim against ~9.7 KB projected. THE FRAME, without which the
//     next reader substitutes a fourth number: both are reply bytes as reply.Emit
//     ships them (json.MarshalIndent, reply/reply.go:46), measured on finding_list's
//     wire as the MARGINAL cost of one more row, at a 611-byte narrative and at the
//     FIXTURE the frame at finding_list.go:31-51 names — a one-line title, a
//     file.go:NNN citation, status open, an empty resolution, which is where the
//     66 B spread between three measured lean rates lives. A model of the slope, NOT
//     a bound on the section: no free-text column carries a length contract.
//     (The ~1,329 / ~337 pair this comment used to carry was an unrecorded third
//     frame; an unframed figure is the next wrong figure, which is why the frame is
//     written down rather than the number merely corrected.) It would be paid on
//     every task by every caller that did not want it; and the highest-value findings
//     query ("what is outstanding on this repo?") is CROSS-TASK, which task_read
//     cannot answer at any price (finding_list does). The findings_open anchor is
//     the ~20 bytes that tell a caller whether the section is worth asking for,
//     and maxReadFindings bounds its ROW COUNT once it is.
//
// mutation_runs is here for the SIZE reason too, and more sharply: a per-round
// sweep is an order of magnitude more numerous than findings (task 84's round 6 was
// 54 mutations), so one round's section alone approaches the payload a real client
// refused, before the rest of the reply. It is capped at maxReadMutationRuns, and
// the heavy per-round analysis — the verdict-change diff — is mutation_regression's
// job, which is where the cap declaration points.
var askedForByName = map[string]bool{"brief_addenda": true, "findings": true, "mutation_runs": true}

// maxReadFindings caps the findings section. A fixed internal bound and NOT a
// parameter: the read that needs a caller-chosen cap is finding_list, which is
// also the only one that answers the cross-task question, and a second `limit`
// vocabulary here would be a second way to say one thing on a section already
// asked for by name. Verbatim, the marginal cost of a row is ~1,064.9 B on the wire
// (the frame and its fixture are stated above), so 20 rows MODELS ~21 KB — under the
// 56,771 B payload a real client refused, with the rest of the reply still to pay
// for. It caps ROWS, so that is a model of the section and not a bound on it: one
// legal 20 KB body in ANY free-text column outruns it at a single row, and one task's
// section measured 185,365 B at manifest. Deliberately BELOW task 83's own 21 notes: a
// declaration that only ever fires in a test is one no reader has ever seen.
const maxReadFindings = 20

// maxReadMutationRuns caps the mutation_runs section. A fixed internal bound, NOT a
// parameter: the read that needs a caller-chosen cap AND the per-round verdict-change
// analysis is mutation_regression, and a second `limit` vocabulary here would be a
// second way to say one thing on a section already asked for by name. Deliberately
// BELOW a real 54-row sweep (task 84's round 6), so the declaration fires on live
// data instead of only ever in a test — and the declaration points the reader at
// mutation_regression for the analysis this raw section deliberately does not do.
const maxReadMutationRuns = 25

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
	return "Read one task by id — its fields plus the recorded histories (stage log, drift checks, verify runs, review scopes/reports/consolidations/decisions, findings), or a not-found envelope. " +
		"BOUNDED: `detail` picks how much of each history comes back. manifest = the shape only, every body replaced by its size (<body>_bytes) and each gate-bearing row still carrying `operative` — a couple hundred bytes a row, scaling with how MANY rows a task has rather than how big they are, so read this FIRST and then fetch what is worth paying for. " +
		"operative = the DEFAULT: the same rows, bodies included, minus the non-operative ones — which only exist once rounds have closed, so a task still in its first round saves nothing, and one with three closed rounds behind it pays roughly half of full. " +
		"full = every row ever recorded, each gate-bearing one carrying `operative` — hundreds of KB on a task with several rounds. " +
		"Non-operative means rows the gates no longer consult at the current stage head: a superseded drift or verify re-run, a scope declaration or checker report pinned to an older head or an older round, a consolidation a later report outran. " +
		"findings are the exception, and carry no `operative` flag at any level: no gate consults a finding, so nothing there is ever superseded — the section is keyed on `status` instead, so at the operative level it returns the OUTSTANDING (still open) ones rather than the gate-consulted ones, and a finding survives every head move and outlives its task. " +
		"`sections` narrows the payload to any of " + strings.Join(readSections, ", ") + "; omitted it returns the composed brief (the original plus every addendum, verbatim) and every history EXCEPT brief_addenda, whose text the composed brief already carries, and findings and mutation_runs, both far more numerous than the rest and so asked for BY NAME. mutation_runs is the raw per-round sweep, capped and keyed on round (operative = the current round's sweep); for the diff — which mutants changed verdict between rounds — use mutation_regression. An empty array is refused, and asking for brief AND brief_addenda together degrades the addenda to seq/text_bytes/created_at (declared in `issues`) so the text still ships once. " +
		"Every reply carries stage_head, round (in progress), operative_round, required_roster, shipped_at_head, findings_open, termination_rule and round_commit, so a reader can check the freshness verdict rather than trust it — and tell whether the findings section is worth asking for. " +
		"termination_rule is the severity floor the review chain judges new findings against — the newest one any review_close recorded, or a default guidance text until one does — and round_commit is the newest lane commit a close recorded (\"\" if none); both are CONTEXT that gates nothing, and each round's own values are on its review_decisions row. " +
		"Across tasks (\"what is outstanding on this repo?\") use finding_list instead."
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
		return reply.Emit(dbFail(err))
	}

	// The schema validates the enum and applies the default before this runs;
	// normalising anything else to the default keeps a direct Go caller from
	// falling into an unnamed level.
	detail := in.Detail
	if detail != detailManifest && detail != detailFull {
		detail = detailOperative
	}
	want := wantedSections(in.Sections)
	out, issues, err := h.readTask(ctx, task, detail, want)
	if err != nil {
		return reply.Emit(dbFail(err))
	}
	env := reply.OK(readNext[detail], out)
	// readTask is the SINGLE producer of this reply's issues and it returns what
	// it actually did, rather than this function re-deriving it from `want`. Two
	// reasons: the degradation decision then exists once instead of twice (the
	// predicate that DECIDES to degrade and the one that DECLARES it were separate
	// expressions in separate functions, equivalent only by inspection), and a
	// second declaration added later appends to that slice instead of overwriting
	// the first through this key.
	if len(issues) > 0 {
		env["issues"] = issues
	}
	return reply.Emit(env)
}

// readNext tells the reader what it just got — and, at the default level, that
// rows were left out, so an empty history is never mistaken for a task with no
// history. "Operative" is two things, because the histories are: the rows the
// gates still consult for the five that are head-pinned, and the OUTSTANDING ones
// for findings, which no gate consults at all.
var readNext = map[string]string{
	detailOperative: "task loaded (detail=operative): the rows the gates still consult at stage_head, and — for findings, which no gate consults — the ones still open. Superseded and already-resolved rows were omitted. detail=full returns them (each gate-bearing one flagged; findings carry no flag, they are keyed on status); detail=manifest returns sizes without bodies",
	detailFull:      "task loaded (detail=full): every recorded row, each gate-bearing one carrying `operative` — false means the gates no longer consult it at stage_head. findings carry no flag: nothing consults them, so nothing supersedes them",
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

// readTask builds the reply for one task at one detail level, and returns the
// issues IT created — anything it had to degrade or leave out, declared by the
// code that did it rather than re-derived by the caller. Any DB error comes back
// raw for the caller to render as a single db-error refusal.
func (h *handlers) readTask(ctx context.Context, task store.Task, detail string, want map[string]bool) (reply.Envelope, []string, error) {
	id := task.ID
	manifest := detail == detailManifest
	operativeOnly := detail == detailOperative
	issues := []string{}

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
		// The repo the lane was opened in — the key finding_list's cross-task scope
		// groups on, so a reader can name the scope instead of reconstructing it out
		// of worktree_path. Inside this block rather than a second one testing the
		// same thing: all three are written by the one StartLane call.
		out["repo_path"] = task.RepoPath
		out["watch_command"] = watchCommand(task.WorktreePath)
	}
	// The risk class, in a block of its OWN and not the lane block above: a class
	// is set at task_create or task_update and is independent of whether a lane
	// was ever opened, so a pending unstarted task must still report it. Omitted
	// when unset, which is every task written before migration 0028.
	if task.RiskClass != "" {
		out["risk_class"] = task.RiskClass
	}

	// The anchors, all from ONE store snapshot (store.ReadAnchors), each computed
	// by the in-transaction helper the gates themselves use. They are returned
	// whatever the sections ask for, so a reader can VERIFY the server's staleness
	// verdict instead of trusting it — which is only worth anything if the anchors
	// cannot contradict each other, or the payload they ship with: `round` and the
	// review_decisions section used to come from different snapshots, so a
	// concurrent close could yield a reply whose own decisions compute a different
	// round. The report shapes come along at every detail level, bodies excluded:
	// the round arithmetic needs every report's (round, head) pair and the count of
	// closed rounds even when the caller asked for neither section.
	// The report and decision BODIES come from that same snapshot when this level
	// and these sections need them: the separate ReviewLog read they used to come
	// from was a second observation of review_decisions, and `round` below is
	// derived from the first — so a concurrent review_close between the two yielded
	// a reply whose own decision rows compute a different round than its envelope
	// reports. Asked for only when they are going to be returned.
	reportKey := func(r *store.ReviewReportManifest) (int, int64) { return r.Round, r.StageLogID }
	bodies := !manifest && (want["review_reports"] || want["review_decisions"])
	anchors, err := h.store.ReadAnchors(ctx, id, bodies,
		func(reports []store.ReviewReportManifest, head int64, inProgress int) int {
			return operativeRound(reports, head, inProgress, reportKey)
		})
	if err != nil {
		return nil, nil, err
	}
	head, round, opRound := anchors.Head, anchors.Round, anchors.OperativeRound
	reportShapes, decisionShapes := anchors.Reports, anchors.Decisions

	out["stage_head"] = head
	out["round"] = round
	out["operative_round"] = opRound
	out["required_roster"] = anchors.Roster
	out["shipped_at_head"] = anchors.Shipped
	// The sixth anchor: how many findings are still open. The section is not in the
	// default selection, so this count is what tells a reader whether asking for it
	// is worth the payload.
	out["findings_open"] = anchors.OpenFindings
	// The seventh and eighth: the round context in force (task 148). The rule is
	// RESOLVED — the recorded one, or the default — because a reader wants the
	// floor it must judge by, not the raw column; the commit is the raw newest
	// value, "" when no close ever recorded one, so "nothing recorded" stays
	// distinguishable from "not reported". Both ride the ENVELOPE rather than a
	// section, for required_roster's reason: they are consulted whatever
	// `sections` asked for. The per-round columns on the review_decisions rows are
	// the audit trail behind them — which close set what, and when.
	effectiveRule, ruleRecorded := anchors.Meta.EffectiveRuleWithSource()
	out["termination_rule"] = terminationRuleForWire(ruleRecorded, effectiveRule)
	out["round_commit"] = anchors.Meta.RoundCommit

	// The composed brief: the original plus every appended addendum, in order
	// (task_amend_brief). The raw addenda are a section of their own, so the
	// text ships once per reply.
	if want["brief"] {
		brief, err := h.store.ComposedBrief(ctx, id)
		if err != nil {
			return nil, nil, err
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
				return nil, nil, err
			}
			out["brief_addenda"] = addenda
			// Declared by the code that degraded it, on the same predicate — a
			// reader who asked for the text and got byte counts is owed the reason,
			// not left to conclude the addenda are empty. At manifest there is
			// nothing to say: every heavy body in the reply is a byte count there,
			// which is exactly what the caller asked for. (Heavy, not every — a
			// finding's `resolution` is verbatim at manifest too, manifest.go:376.)
			if !manifest {
				issues = append(issues, "brief_addenda degraded to seq/text_bytes/created_at: the composed brief "+
					"already carries every addendum's text verbatim, so returning both would transmit it twice")
			}
		} else {
			addenda, err := h.store.BriefAddenda(ctx, id)
			if err != nil {
				return nil, nil, err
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
				return nil, nil, err
			}
			out["stage_log"] = log
		} else {
			log, err := h.store.StageLog(ctx, id)
			if err != nil {
				return nil, nil, err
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
				return nil, nil, err
			}
			mask := newestAtHead(rows, head, func(c *store.DriftCheckManifest) int64 { return c.StageLogID })
			out["drift_checks"] = apply(rows, mask, operativeOnly,
				func(c *store.DriftCheckManifest) **bool { return &c.Operative })
		} else {
			rows, err := h.store.DriftLog(ctx, id)
			if err != nil {
				return nil, nil, err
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
				return nil, nil, err
			}
			mask := newestAtHead(rows, head, func(v *store.VerifyRunManifest) int64 { return v.StageLogID })
			out["verify_runs"] = apply(rows, mask, operativeOnly,
				func(v *store.VerifyRunManifest) **bool { return &v.Operative })
		} else {
			rows, err := h.store.VerifyLog(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			mask := newestAtHead(rows, head, func(v *store.VerifyRun) int64 { return v.StageLogID })
			out["verify_runs"] = apply(rows, mask, operativeOnly,
				func(v *store.VerifyRun) **bool { return &v.Operative })
		}
	}

	// The scope declarations: each round's declared diff shape and roster. A
	// stale declaration makes the round STRICTER, not laxer — the roster falls
	// back to all four checkers (ValidCheckers) — which is why required_roster
	// above is returned unconditionally and outlives the row being filtered out.
	if want["review_scopes"] {
		if manifest {
			rows, err := h.store.ScopeLogManifest(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			mask := newestAtHead(rows, head, func(s *store.ReviewScopeManifest) int64 { return s.StageLogID })
			out["review_scopes"] = apply(rows, mask, operativeOnly,
				func(s *store.ReviewScopeManifest) **bool { return &s.Operative })
		} else {
			rows, err := h.store.ScopeLog(ctx, id)
			if err != nil {
				return nil, nil, err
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
			// From the anchors' snapshot, not a read of its own.
			reports, decisions := anchors.VerbatimReports, anchors.VerbatimDecisions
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

	// The pre-mortems: each adversarial pass over a proposed fix, between the
	// revise that asked for it and the red advance that implemented it. Keyed on
	// ROUND AND HEAD — store.premortemAtHead's pair — because consecutive revises
	// share a head, so head alone leaves the previous round's pre-mortem reading
	// as operative while the gate refuses on those very rows.
	//
	// The round is `round` (COUNT(decisions)+1, the round in progress), NOT
	// opRound. opRound is "the highest round with a REPORT at this head", which in
	// the pre-mortem window is the round that just closed — one behind. Keyed on
	// it every pre-mortem silently drops out of the default read while the whole
	// suite stays green.
	//
	// Unlike drift, verify and scope, EVERY row for the round at the head is
	// operative rather than just the newest: the gate is EXISTS and reads no
	// verdict, so a re-recorded pre-mortem joins the record rather than
	// superseding it. That is why this shares review_reports' mask and not
	// newestAtHead's.
	if want["premortems"] {
		if manifest {
			rows, err := h.store.PremortemLogManifest(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			mask := roundAtHead(rows, round, head,
				func(p *store.PremortemManifest) (int, int64) { return p.Round, p.StageLogID })
			out["premortems"] = apply(rows, mask, operativeOnly,
				func(p *store.PremortemManifest) **bool { return &p.Operative })
		} else {
			rows, err := h.store.PremortemLog(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			mask := roundAtHead(rows, round, head,
				func(p *store.Premortem) (int, int64) { return p.Round, p.StageLogID })
			out["premortems"] = apply(rows, mask, operativeOnly,
				func(p *store.Premortem) **bool { return &p.Operative })
		}
	}

	if want["review_consolidations"] {
		// The watermark an operative consolidation must still carry: the round's
		// live report pile at this head, read in the same snapshot as the head and
		// the round it is keyed on.
		pile := anchors.Pile
		if manifest {
			rows, err := h.store.ConsolidationLogManifest(ctx, id)
			if err != nil {
				return nil, nil, err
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
				return nil, nil, err
			}
			mask := signedThePile(rows, opRound, head, pile,
				func(c *store.ReviewConsolidation) (int, int64, int64) {
					return c.Round, c.StageLogID, c.ReportsHead
				})
			out["review_consolidations"] = apply(rows, mask, operativeOnly,
				func(c *store.ReviewConsolidation) **bool { return &c.Operative })
		}
	}

	// The findings history — the one section no gate consults, so the only one with
	// no mask, no flag and no apply(). `status` is its key: at the operative level
	// it returns what is still OUTSTANDING, which is not the same notion as the
	// other five sections' operative and is why the description and `next` say so.
	// Every row survives every head move and its task's completion, because
	// carrying a note forward past the ship is the whole point of the record.
	if want["findings"] {
		filter := store.FindingFilter{TaskID: id, Limit: maxReadFindings}
		if operativeOnly {
			filter.Status = "open"
		}
		var rows any
		var count, total int
		if manifest {
			found, matched, err := h.store.ListFindingsManifest(ctx, filter)
			if err != nil {
				return nil, nil, err
			}
			rows, count, total = found, len(found), matched
		} else {
			found, matched, err := h.store.ListFindings(ctx, filter)
			if err != nil {
				return nil, nil, err
			}
			rows, count, total = found, len(found), matched
		}
		out["findings"] = rows
		// The cap declares itself, and this is the SECOND producer on the issues
		// slice above — which is why that slice is returned and appended to rather
		// than assigned through the reply's `issues` key. findings_open is not
		// capped, so a reader can already see the gap; this names what to do about it.
		if total > count {
			// The pointer has to reach the rows THIS level dropped, so it carries the
			// same scope the cap was applied at. `status` is set on the filter only when
			// operativeOnly (the `filter.Status = "open"` above): at full and manifest the
			// count above is over EVERY status while finding_list defaults to open, so a
			// pointer without it sends the caller at a strictly narrower query than the one
			// that was capped and a resolved row in the tail is unreachable.
			//
			// And a pointer is a call the caller PASTES, so every part of it has to be a
			// legal value. This one shipped `status=open|resolved|withdrawn, limit=…`, which
			// is two illegal values: finding_list takes ONE status — there is no status=all —
			// and answers `ok=false, "unknown status: open|resolved|withdrawn"`. So the wide
			// case emits one whole call PER status, off store.ValidFindingStatuses rather
			// than a hand-written list that can drift from it, and neither case names `limit`
			// at all: omitted it is finding_list's own default, which is legal at every
			// projection by construction and higher than this cap.
			rest := fmt.Sprintf("finding_list(task_id=%d)", id)
			if !operativeOnly {
				calls := make([]string, 0, len(store.ValidFindingStatuses))
				for _, s := range store.ValidFindingStatuses {
					calls = append(calls, fmt.Sprintf("finding_list(task_id=%d, status=%s)", id, s))
				}
				rest = strings.Join(calls, " then ") + " — one call per status, because this level counted every " +
					"status while finding_list takes one and defaults to open"
			}
			issues = append(issues, fmt.Sprintf(
				"findings capped at %d of %d: a fixed cap on the ROW COUNT, which claims nothing about the reply's "+
					"size and is not raisable from here. Read on with %s — the COMPLETE, PAGED surface for a task's "+
					"findings (and the only one that answers \"what is outstanding on this repo?\" across tasks): it "+
					"declares its own cap the same way and hands back a keyset cursor to page the whole tail",
				count, total, rest))
		}
	}

	// The mutation-runs history — like findings, no gate consults it, so it has no
	// mask, no flag and no apply(). Its `operative` notion is the CURRENT round: at
	// the operative level it returns the latest round's sweep (the round in play),
	// at full and manifest every round. A per-round sweep is numerous, so the ROW
	// COUNT is capped at maxReadMutationRuns and the cap points at mutation_regression
	// — the raw rows live here, the verdict-change diff is that tool's job.
	if want["mutation_runs"] {
		currentRoundOnly := operativeOnly
		var rows any
		var count, total int
		if manifest {
			found, matched, err := h.store.ListMutationRunsManifest(ctx, id, currentRoundOnly, maxReadMutationRuns)
			if err != nil {
				return nil, nil, err
			}
			rows, count, total = found, len(found), matched
		} else {
			found, matched, err := h.store.ListMutationRuns(ctx, id, currentRoundOnly, maxReadMutationRuns)
			if err != nil {
				return nil, nil, err
			}
			rows, count, total = found, len(found), matched
		}
		out["mutation_runs"] = rows
		// The cap declares itself and names the tool that answers the heavy question,
		// the way the findings cap names finding_list. It is the third producer on the
		// issues slice, which is why the slice is appended to rather than assigned.
		if total > count {
			issues = append(issues, fmt.Sprintf(
				"mutation_runs capped at %d of %d: a fixed cap on the ROW COUNT, which claims nothing about the "+
					"reply's size and is not raisable from here. For the per-round verdict-change analysis — which "+
					"mutants changed verdict between rounds — use mutation_regression(task_id=%d); this section carries "+
					"the raw rows, not the diff",
				count, total, id))
		}
	}

	return out, issues, nil
}
