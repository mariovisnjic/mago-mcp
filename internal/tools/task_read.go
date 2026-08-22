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

// maxReadFindings caps the findings section. A fixed internal bound and NOT a
// parameter: the read that needs a caller-chosen cap is finding_list, which is
// also the only one that answers the cross-task question, and a second `limit`
// vocabulary here would be a second way to say one thing on a section already
// asked for by name. Verbatim, the marginal cost of a row is ~1,064.9 B on the wire
// (finding_list.go's own comment states the frame and its fixture), so 20 rows
// MODELS ~21 KB — under the 56,771 B payload a real client refused, with the rest
// of the reply still to pay for. It caps ROWS, so that is a model of the section
// and not a bound on it: one legal 20 KB body in ANY free-text column outruns it
// at a single row, and one task's section measured 185,365 B at manifest.
// Deliberately BELOW task 83's own 21 notes: a declaration that only ever fires
// in a test is one no reader has ever seen.
const maxReadFindings = 20

// maxReadMutationRuns caps the mutation_runs section. A fixed internal bound, NOT a
// parameter: the read that needs a caller-chosen cap AND the per-round verdict-change
// analysis is mutation_regression, and a second `limit` vocabulary here would be a
// second way to say one thing on a section already asked for by name. Deliberately
// BELOW a real 54-row sweep (task 84's round 6), so the declaration fires on live
// data instead of only ever in a test — and the declaration points the reader at
// mutation_regression for the analysis this raw section deliberately does not do.
const maxReadMutationRuns = 25

// readCtx is one section's read-time context: the store handle, the task id,
// which detail level applies, and the read-once anchors every head/round-keyed
// section masks against. readTask builds exactly one of these per call and
// passes it to every wanted section's build closure — the seam that lets each
// section live in its own sectionRegistry entry instead of its own inline
// `if want[...]` block.
type readCtx struct {
	h   *handlers
	ctx context.Context
	id  int64

	// manifest / operativeOnly are the two detail-level booleans every
	// section's build tested inline before this refactor.
	manifest      bool
	operativeOnly bool

	// head, round and opRound are the round/head anchors the masked sections
	// (drift_checks, verify_runs, review_scopes, review_reports, premortems,
	// review_consolidations) key their freshness on — computed once by
	// readTask from store.ReadAnchors, never re-derived per section.
	head    int64
	round   int
	opRound int

	// anchors is the SAME store.TaskAnchors snapshot readTask fetched —
	// review_reports and review_decisions read rc.anchors.VerbatimReports /
	// rc.anchors.VerbatimDecisions (and, at manifest, rc.anchors.Reports /
	// rc.anchors.Decisions) instead of issuing their own store call. That is
	// anchors.go's whole reason for existing: two separate observations of
	// review_decisions is the concurrency defect the struct closes, and a
	// section that went back to the store itself would reintroduce it.
	anchors store.TaskAnchors

	// wantBrief is the one cross-section coupling a build closure needs: the
	// brief_addenda section degrades to its manifest projection whenever the
	// brief section was ALSO asked for, not just its own name's wantedness.
	wantBrief bool

	// out is the reply envelope under construction. Every section but "brief"
	// returns its value normally and lets readTask's registry loop assign
	// out[spec.name] = value; brief writes here directly, because its
	// manifest/full shapes use two DIFFERENT keys (brief_bytes vs brief) and,
	// at full detail with an empty brief, no key at all — one that a uniform
	// out[spec.name] assignment cannot express.
	out reply.Envelope
}

// sectionSpec is one entry of the section registry: the name readSections /
// the schema's item enum / the description / wantedSections all key on,
// whether it rides the DEFAULT read (the inverse of the pre-163
// askedForByName membership), and the closure that builds its value — a
// direct lift of readTask's old inline `if want[name] {...}` block body,
// invoked only when that section is wanted.
//
// build returns (value, issue, err): value is assigned to out[name] when
// non-nil (nil skips the assignment — "brief" always returns nil here and
// writes through readCtx.out instead); issue, when non-empty, is appended to
// the reply's issues slice; err aborts the whole read, exactly as a returned
// store error always has.
type sectionSpec struct {
	name      string
	defaultOn bool
	build     func(readCtx) (value any, issue string, err error)
}

// sectionRegistry is the single table task_read's twelve sections are driven
// from. Order is significant — readSections, the schema's item enum and the
// description prose all preserve it — so a later section is APPENDED, never
// inserted: adding one is one entry here, not a reshuffle.
//
// Two sections have a defaultOn=false entry for a stated reason, not a
// convention applied silently:
//
//   - brief_addenda — DUPLICATION: the composed brief already carries every
//     addendum's text verbatim, so returning brief_addenda alongside it ships
//     each addendum twice per read.
//   - findings and mutation_runs — SIZE: both are emitted verbatim at every
//     level but manifest and are far more numerous than the rest (findings:
//     ~1,064.9 B a row against a ~460.9 B manifest row, task 83's own 21 notes
//     modeling ~22 KB verbatim against ~9.7 KB projected; mutation_runs: an
//     order of magnitude more numerous still, task 84's round 6 alone was 54
//     mutations). Paid on every task by every caller that did not want it,
//     while the highest-value findings query ("what is outstanding on this
//     repo?") is cross-task anyway — task_read cannot answer it at any price
//     (finding_list does).
var sectionRegistry = []sectionSpec{
	{
		name:      "brief",
		defaultOn: true,
		// The composed brief: the original plus every appended addendum, in
		// order (task_amend_brief). manifest replaces the text with its byte
		// count under a DIFFERENT key (brief_bytes); at full/operative an
		// empty brief carries no key at all, which is why this closure writes
		// through rc.out directly rather than returning a value.
		build: func(rc readCtx) (any, string, error) {
			brief, err := rc.h.store.ComposedBrief(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			if rc.manifest {
				rc.out["brief_bytes"] = len(brief)
			} else if brief != "" {
				rc.out["brief"] = brief
			}
			return nil, "", nil
		},
	},
	{
		name:      "brief_addenda",
		defaultOn: false,
		// Asked for alongside the brief, the addenda degrade to their
		// manifest projection REGARDLESS of detail level: the composed brief
		// already carries every addendum's text, so returning both verbatim
		// transmits it twice. The BRIEF keeps the text, not the addenda: the
		// meaning of the `brief` key must not depend on what else `sections`
		// asked for. At manifest there is nothing to declare — every heavy
		// body in the reply is a byte count there, which is exactly what the
		// caller asked for.
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest || rc.wantBrief {
				addenda, err := rc.h.store.BriefAddendaManifest(rc.ctx, rc.id)
				if err != nil {
					return nil, "", err
				}
				issue := ""
				if !rc.manifest {
					issue = "brief_addenda degraded to seq/text_bytes/created_at: the composed brief " +
						"already carries every addendum's text verbatim, so returning both would transmit it twice"
				}
				return addenda, issue, nil
			}
			addenda, err := rc.h.store.BriefAddenda(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			return addenda, "", nil
		},
	},
	{
		name:      "stage_log",
		defaultOn: true,
		// The task's TDD audit trail, and the only history no gate ever calls
		// superseded: it IS the head. Never filtered, never flagged; omitting
		// it is "not asked for", never "stale".
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest {
				log, err := rc.h.store.StageLogManifest(rc.ctx, rc.id)
				if err != nil {
					return nil, "", err
				}
				return log, "", nil
			}
			log, err := rc.h.store.StageLog(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			return log, "", nil
		},
	},
	{
		name:      "drift_checks",
		defaultOn: true,
		// Every cheap-pass run between green and review. Only the newest at
		// the head gates.
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest {
				rows, err := rc.h.store.DriftLogManifest(rc.ctx, rc.id)
				if err != nil {
					return nil, "", err
				}
				mask := newestAtHead(rows, rc.head, func(c *store.DriftCheckManifest) int64 { return c.StageLogID })
				return apply(rows, mask, rc.operativeOnly, func(c *store.DriftCheckManifest) **bool { return &c.Operative }), "", nil
			}
			rows, err := rc.h.store.DriftLog(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			mask := newestAtHead(rows, rc.head, func(c *store.DriftCheck) int64 { return c.StageLogID })
			return apply(rows, mask, rc.operativeOnly, func(c *store.DriftCheck) **bool { return &c.Operative }), "", nil
		},
	},
	{
		name:      "verify_runs",
		defaultOn: true,
		// Every recorded verify run, in the order they ran. Same key as
		// drift — but a stale verify gates only the ship and completion,
		// never a revise and never a report.
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest {
				rows, err := rc.h.store.VerifyLogManifest(rc.ctx, rc.id)
				if err != nil {
					return nil, "", err
				}
				mask := newestAtHead(rows, rc.head, func(v *store.VerifyRunManifest) int64 { return v.StageLogID })
				return apply(rows, mask, rc.operativeOnly, func(v *store.VerifyRunManifest) **bool { return &v.Operative }), "", nil
			}
			rows, err := rc.h.store.VerifyLog(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			mask := newestAtHead(rows, rc.head, func(v *store.VerifyRun) int64 { return v.StageLogID })
			return apply(rows, mask, rc.operativeOnly, func(v *store.VerifyRun) **bool { return &v.Operative }), "", nil
		},
	},
	{
		name:      "review_scopes",
		defaultOn: true,
		// Each round's declared diff shape and roster. A stale declaration
		// makes the round STRICTER, not laxer — the roster falls back to all
		// four checkers — which is why required_roster on the envelope is
		// returned unconditionally and outlives the row being filtered out.
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest {
				rows, err := rc.h.store.ScopeLogManifest(rc.ctx, rc.id)
				if err != nil {
					return nil, "", err
				}
				mask := newestAtHead(rows, rc.head, func(s *store.ReviewScopeManifest) int64 { return s.StageLogID })
				return apply(rows, mask, rc.operativeOnly, func(s *store.ReviewScopeManifest) **bool { return &s.Operative }), "", nil
			}
			rows, err := rc.h.store.ScopeLog(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			mask := newestAtHead(rows, rc.head, func(s *store.ReviewScope) int64 { return s.StageLogID })
			return apply(rows, mask, rc.operativeOnly, func(s *store.ReviewScope) **bool { return &s.Operative }), "", nil
		},
	},
	{
		name:      "review_reports",
		defaultOn: true,
		// Keyed on round AND head. Reads from rc.anchors — the shared
		// pre-fetch readTask performs once (from
		// want["review_reports"] || want["review_decisions"]) BEFORE either
		// this or review_decisions runs — never a store call of its own.
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest {
				mask := roundAtHead(rc.anchors.Reports, rc.opRound, rc.head,
					func(r *store.ReviewReportManifest) (int, int64) { return r.Round, r.StageLogID })
				return apply(rc.anchors.Reports, mask, rc.operativeOnly,
					func(r *store.ReviewReportManifest) **bool { return &r.Operative }), "", nil
			}
			reports := rc.anchors.VerbatimReports
			mask := roundAtHead(reports, rc.opRound, rc.head,
				func(r *store.ReviewReport) (int, int64) { return r.Round, r.StageLogID })
			return apply(reports, mask, rc.operativeOnly,
				func(r *store.ReviewReport) **bool { return &r.Operative }), "", nil
		},
	},
	{
		name:      "review_decisions",
		defaultOn: true,
		// Keyed on MAX(id): never filtered, carries no per-row flag —
		// shipped_at_head on the envelope is its answer. Reads from
		// rc.anchors for the same reason review_reports does.
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest {
				return rc.anchors.Decisions, "", nil
			}
			return rc.anchors.VerbatimDecisions, "", nil
		},
	},
	{
		name:      "premortems",
		defaultOn: true,
		// Each adversarial pass over a proposed fix, between the revise that
		// asked for it and the red advance that implemented it. Keyed on
		// ROUND AND HEAD (rc.round, not rc.opRound: the round in progress,
		// because two consecutive revises share a head and only the round
		// tells the second's pre-mortem from the first's). Every row for the
		// round at the head is operative rather than just the newest — the
		// gate is EXISTS and reads no verdict, so a re-recorded pre-mortem
		// joins the record rather than superseding it.
		build: func(rc readCtx) (any, string, error) {
			if rc.manifest {
				rows, err := rc.h.store.PremortemLogManifest(rc.ctx, rc.id)
				if err != nil {
					return nil, "", err
				}
				mask := roundAtHead(rows, rc.round, rc.head,
					func(p *store.PremortemManifest) (int, int64) { return p.Round, p.StageLogID })
				return apply(rows, mask, rc.operativeOnly, func(p *store.PremortemManifest) **bool { return &p.Operative }), "", nil
			}
			rows, err := rc.h.store.PremortemLog(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			mask := roundAtHead(rows, rc.round, rc.head,
				func(p *store.Premortem) (int, int64) { return p.Round, p.StageLogID })
			return apply(rows, mask, rc.operativeOnly, func(p *store.Premortem) **bool { return &p.Operative }), "", nil
		},
	},
	{
		name:      "review_consolidations",
		defaultOn: true,
		// The watermark an operative consolidation must still carry: the
		// round's live report pile at this head (rc.anchors.Pile), read in
		// the same ReadAnchors snapshot as the head and the round it is
		// keyed on.
		build: func(rc readCtx) (any, string, error) {
			pile := rc.anchors.Pile
			if rc.manifest {
				rows, err := rc.h.store.ConsolidationLogManifest(rc.ctx, rc.id)
				if err != nil {
					return nil, "", err
				}
				mask := signedThePile(rows, rc.opRound, rc.head, pile,
					func(c *store.ReviewConsolidationManifest) (int, int64, int64) {
						return c.Round, c.StageLogID, c.ReportsHead
					})
				return apply(rows, mask, rc.operativeOnly,
					func(c *store.ReviewConsolidationManifest) **bool { return &c.Operative }), "", nil
			}
			rows, err := rc.h.store.ConsolidationLog(rc.ctx, rc.id)
			if err != nil {
				return nil, "", err
			}
			mask := signedThePile(rows, rc.opRound, rc.head, pile,
				func(c *store.ReviewConsolidation) (int, int64, int64) { return c.Round, c.StageLogID, c.ReportsHead })
			return apply(rows, mask, rc.operativeOnly,
				func(c *store.ReviewConsolidation) **bool { return &c.Operative }), "", nil
		},
	},
	{
		name:      "findings",
		defaultOn: false,
		// The one section no gate consults, so no mask, no flag and no
		// apply(). `status` is its key: at the operative level it returns
		// what is still OUTSTANDING, not the other sections' "not
		// superseded" notion. Every row survives every head move and its
		// task's completion.
		build: func(rc readCtx) (any, string, error) {
			filter := store.FindingFilter{TaskID: rc.id, Limit: maxReadFindings}
			if rc.operativeOnly {
				filter.Status = "open"
			}
			var rows any
			var count, total int
			if rc.manifest {
				found, matched, err := rc.h.store.ListFindingsManifest(rc.ctx, filter)
				if err != nil {
					return nil, "", err
				}
				rows, count, total = found, len(found), matched
			} else {
				found, matched, err := rc.h.store.ListFindings(rc.ctx, filter)
				if err != nil {
					return nil, "", err
				}
				rows, count, total = found, len(found), matched
			}
			issue := ""
			// The cap declares itself: a reader can already see findings_open
			// on the envelope; this names what to do about the gap. The
			// pointer has to reach the rows THIS level dropped, so it carries
			// the same scope the cap was applied at — `status` is set on the
			// filter only when operativeOnly, so at full and manifest the
			// count above is over EVERY status while finding_list defaults to
			// open, and the wide case emits one call PER status off
			// store.ValidFindingStatuses rather than a hand-written list that
			// can drift from it.
			if total > count {
				rest := fmt.Sprintf("finding_list(task_id=%d)", rc.id)
				if !rc.operativeOnly {
					calls := make([]string, 0, len(store.ValidFindingStatuses))
					for _, s := range store.ValidFindingStatuses {
						calls = append(calls, fmt.Sprintf("finding_list(task_id=%d, status=%s)", rc.id, s))
					}
					rest = strings.Join(calls, " then ") + " — one call per status, because this level counted every " +
						"status while finding_list takes one and defaults to open"
				}
				issue = fmt.Sprintf(
					"findings capped at %d of %d: a fixed cap on the ROW COUNT, which claims nothing about the reply's "+
						"size and is not raisable from here. Read on with %s — the COMPLETE, PAGED surface for a task's "+
						"findings (and the only one that answers \"what is outstanding on this repo?\" across tasks): it "+
						"declares its own cap the same way and hands back a keyset cursor to page the whole tail",
					count, total, rest)
			}
			return rows, issue, nil
		},
	},
	{
		name:      "mutation_runs",
		defaultOn: false,
		// Like findings, no gate consults it: no mask, no flag, no apply().
		// Its `operative` notion is the CURRENT round: at the operative
		// level it returns the latest round's sweep, at full and manifest
		// every round. Capped at maxReadMutationRuns; the cap points at
		// mutation_regression for the verdict-change diff this raw section
		// deliberately does not do.
		build: func(rc readCtx) (any, string, error) {
			currentRoundOnly := rc.operativeOnly
			var rows any
			var count, total int
			if rc.manifest {
				found, matched, err := rc.h.store.ListMutationRunsManifest(rc.ctx, rc.id, currentRoundOnly, maxReadMutationRuns)
				if err != nil {
					return nil, "", err
				}
				rows, count, total = found, len(found), matched
			} else {
				found, matched, err := rc.h.store.ListMutationRuns(rc.ctx, rc.id, currentRoundOnly, maxReadMutationRuns)
				if err != nil {
					return nil, "", err
				}
				rows, count, total = found, len(found), matched
			}
			issue := ""
			if total > count {
				issue = fmt.Sprintf(
					"mutation_runs capped at %d of %d: a fixed cap on the ROW COUNT, which claims nothing about the "+
						"reply's size and is not raisable from here. For the per-round verdict-change analysis — which "+
						"mutants changed verdict between rounds — use mutation_regression(task_id=%d); this section carries "+
						"the raw rows, not the diff",
					count, total, rc.id)
			}
			return rows, issue, nil
		},
	},
}

// sectionNames extracts a registry's section names, in order — the base
// readSections is derived from.
func sectionNames(reg []sectionSpec) []string {
	names := make([]string, 0, len(reg))
	for _, s := range reg {
		names = append(names, s.name)
	}
	return names
}

// askedForByNameFrom derives the "must be named explicitly" map from a
// registry: the read side of sectionSpec.defaultOn, kept a plain map (like
// readSections is kept a plain slice) so the two pre-existing tests
// (TestTaskReadDescriptionTracksReadSections, TestFindingsIsSelectableButNotDefault)
// can go on mutating/reading it directly as a package var, unaware that a
// registry now computes its starting value.
func askedForByNameFrom(reg []sectionSpec) map[string]bool {
	out := map[string]bool{}
	for _, s := range reg {
		if !s.defaultOn {
			out[s.name] = true
		}
	}
	return out
}

// readSections is the ONE list of selectable sections: taskReadSchema's item
// enum, the default selection and taskReadDescription all read it — derived
// from sectionRegistry rather than hand-kept, so the two cannot drift apart.
// Kept a plain package var (not a function call at every use site) because
// TestTaskReadDescriptionTracksReadSections and TestFindingsIsSelectableButNotDefault
// mutate/read it directly, predating this registry and left unmodified by it.
var readSections = sectionNames(sectionRegistry)

// askedForByName are the sections a caller must select explicitly: they are
// selectable and documented like any other, but wantedSections leaves them out
// of the default selection, so only a `sections` list that names one returns
// it. See sectionRegistry's doc comment for why each of the three (brief_addenda,
// findings, mutation_runs) is here.
var askedForByName = askedForByNameFrom(sectionRegistry)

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

	rc := readCtx{
		h: h, ctx: ctx, id: id,
		manifest: manifest, operativeOnly: operativeOnly,
		head: head, round: round, opRound: opRound,
		anchors:   anchors,
		wantBrief: want["brief"],
		out:       out,
	}

	// The registry drive: every section is one table entry, invoked only when
	// wanted, dispatched identically — adding a thirteenth section is one more
	// entry above, not a change to this loop.
	for _, spec := range sectionRegistry {
		if !want[spec.name] {
			continue
		}
		value, issue, err := spec.build(rc)
		if err != nil {
			return nil, nil, err
		}
		if value != nil {
			out[spec.name] = value
		}
		if issue != "" {
			issues = append(issues, issue)
		}
	}

	return out, issues, nil
}
