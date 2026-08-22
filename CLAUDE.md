# mago-mcp — project instructions

A minimal Model Context Protocol server in Go + SQLite, built from scratch as a
learning project — one deliberate piece at a time, understanding every line. See
`README.md` for what it is and how it runs.

## Commit rules

- **Never add a `Co-Authored-By` trailer** (or any AI-attribution line) to commits
  in this repo.

## Layout

Two binaries under `cmd/`, shared code under `internal/`:

- `cmd/mago-mcp` — the MCP server (stdio, launched by Claude Code); also embeds
  and serves the dashboard while it runs
- `cmd/dashboard` — the same dashboard as an optional standalone binary (for a
  view that outlives the MCP session)
- `internal/store` — SQLite data layer + migrations
- `internal/reply` — the `{ok,next,issues}` envelope (MCP tools)
- `internal/tools` — one file per MCP tool
- `internal/dashboard` — dashboard HTTP handler + read-only git helper

## Build / test / dev loop

```sh
go build -o mago-mcp ./cmd/mago-mcp    # the MCP server binary
go build -o mago-dash ./cmd/dashboard  # the dashboard binary
go test ./...                          # run all tests
TMPDIR=/dev/shm go test ./...          # tmpfs alternative — test DBs skip disk fsync entirely
go vet ./...                           # static checks
```

After an MCP-server code change, rebuild `mago-mcp` and reconnect in Claude Code
(`/mcp`) — the installed launcher runs the compiled binary. The server embeds the
dashboard at http://127.0.0.1:8787 (`MAGO_DASH_ADDR` overrides); `./mago-dash`
is the optional standalone that outlives the session. Whichever process binds
the port first serves; the rest detect it via `/healthz` and reuse it. The
lane tools re-verify (and re-bind if needed) on every call, so a handed-out
`dashboard_url` is always live. The dashboard also serves `/statusline` — one
plain-text line for the Claude Code status line (see README "Status line";
`scripts/mago-statusline.sh` is the command it wires in), which is the primary
always-visible home for the lane link; chat replies stay the fallback.

Dashboard template iteration is its own loop, separate from the rebuild above:
`internal/dashboard/templates/*.html` is compiled in via `//go:embed` by
default, so an edit there normally needs a rebuild + reconnect to show up —
`MAGO_DASH_DEV=1` skips that. With it set, the dashboard re-parses those same
files from disk on every request, so edit + refresh in the browser is the
whole loop: no `go build`, no `/mcp` reconnect. Run it against a fixture
store, never the live one you're actively dogfooding with:

```sh
MAGO_DASH_DEV=1 MAGO_DB=/tmp/fixture.db ./mago-dash
```

The default path (`MAGO_DASH_DEV` unset) is unchanged: templates parse once
at startup from the embedded FS, and a template syntax error there is a
build-time bug caught by `template.Must`. In dev mode a broken template
instead surfaces as a 500 on the next request — the server keeps running so
you can fix the file and refresh again.

## Conventions

- Never write to stdout from server code — stdout is the MCP JSON-RPC channel. Log
  to stderr (`log`) only.
- Grow the tool surface one piece at a time; keep each step small and tested.
- tests/ boundary rule: a tests/ assertion may examine only what exists at the
  MCP boundary — ok/reason/next/issues, envelope field names and types, and
  the advertised tool schema/description. A stored-state fact (a row's column
  value, a derived struct field, a raw count) is pinned once, in internal/store
  (or internal/dashboard for dashboard-owned state) — the layer that computes
  it — never re-asserted a second time through the tool. tests/ earns its own
  test only for what the MCP wiring itself adds: that a field is accepted by
  the schema, that an error translates to the right reason/next text, or that a
  reply shapes data no store method returns (a totals block, an echoed value, a
  next-hint). A deliberate exception states its reason IN PLACE, at the test,
  rather than by default duplication: tests/dispatch_cost_test.go's
  TestDispatchListScopedTotalsSumOnlyReportedRows is the precedent — its
  comment argues why the zero-vs-absent fixture belongs at the tool layer too.
  A Go struct-pointer check and the JSON-wire shape of "the same" field are
  never interchangeable evidence, and that asymmetry is its own class of
  exception, not just this one field's: a store test reading `d.Field == nil`
  passes unchanged if a `,omitempty` struct tag later makes the wire OMIT the
  key instead of nulling it, so a tests/ assertion that decodes the actual
  JSON and checks presence-and-null is pinning a fact the store test cannot
  see, on any nullable field the tool serializes —
  TestDispatchCloseWithoutCostStillWorks's tokens/duration_ms check is that
  class's precedent. Absent such a stated reason, an assertion that merely
  repeats a fact internal/store/internal/dashboard already pins is a duplicate
  to delete or trim, not evidence of extra rigor.
- Lane first, enforced by the server: a task's stage moves are refused
  (`no-lane`) until `task_start` opened its lane — the reply that carries the
  worktree command and the clickable `dashboard_url`. The link's home is the
  status line (`/statusline` + `scripts/mago-statusline.sh`) — do NOT repeat
  it in chat; the `dashboard_url` field stays in replies as the
  machine-readable fallback, and when the dashboard cannot be ensured the
  first-step replies say so in `issues` instead of silently omitting it.
- Tasks follow TDD order, enforced by the server: investigate and
  `task_advance` to `design` (the investigation as evidence: root cause with
  file:line facts, alternatives considered, chosen approach, class sweep),
  write failing tests and `task_advance` to `red` (with the failing output as
  evidence), implement, `task_advance` to `green` (passing output), only then
  complete. Build mago itself the same way — design first, red run before
  implementation, green run after.
- Risk class — enumerate the state matrix at DESIGN time, enforced by the
  server: a task carries an optional `risk_class` (`concurrent` |
  `destructive` | `pure`, unset by default), set at `task_create` or
  `task_update` and shown by `task_read` / `task_list`. For a `concurrent` or
  `destructive` task the server REFUSES `task_advance(to_stage=design)`
  (`no-matrix`) until the evidence opens one with a heading LINE, in any of
  three dumb, documented shapes — each gated by a STRUCTURAL marker rather
  than a length bound:
  (a) a markdown heading whose text contains the word, `## State matrix` or
  `### winner × loser × shutdown-latch matrix` (the space after the `#`s is
  required — CommonMark, so `#State matrix` is a paragraph);
  (b) a `LABEL: content` line with the word before the FIRST colon,
  `STATE MATRIX: winner × loser × latch`, `Matrix of states:`,
  `MATRIX (all cells):`;
  (c) a bare ALL-CAPS label ending the line, `INTERLEAVING MATRIX` or
  `INTERLEAVING MATRIX (3 x 2 x 2)`.
  A leading `-` / `*` / `1.` list marker is fine (a unicode bullet is not);
  (a) and (b) are case-insensitive, (c) is not, its capitals being the whole
  discriminator. Ordinary prose does not count: the line has to be SHAPED like
  a heading or a label, so sentence punctuation rules it out, a label must
  OPEN with a letter or a digit (`//`, `--` and `/*` are quoted source, not
  labels) and a `:=` is not a label colon. Only (b) bounds the words around
  the word, at three before and four after; (a) and (c) carry NO length limit
  — their marker does that work, and a real four-axis heading outruns any
  budget worth setting. What the server checks is that such a line is THERE —
  enumerating the cells is the lead's job, the same way every other gate here
  records shape and never judges content, and a deliberately label-shaped
  sentence would satisfy it. Only the DESIGN advance is gated; red/green
  evidence is test output and owes no matrix (see docs/rationale.md for the
  incident behind this requirement). `pure` and unset gate nothing,
  which makes classifying opt-in; `pure` is still worth setting, because it
  records that the question was asked and answered rather than never raised. A
  mis-classification is never a dead end — `task_update(risk_class="pure")`,
  or `risk_class=""` to clear it outright, and the refusal itself says so.
  Classifying a task AFTER its design advance refuses nothing retroactively:
  the gate keys on the advance, not on a stored debt. One more thing rides the
  class: a risk-classed task's `drift_check` asks an extra question, and its
  reply repeats it — does any TEST PIN a behavior that CONTRADICTS the brief's
  safety clauses? A test asserting today's wrong answer reads as coverage and
  sails through a check that only counts criteria (see docs/rationale.md for
  the incident behind this question).
- Dispatch model — the lead orchestrates, it does not do the work: each build
  stage runs as a subagent so the main (lead) session stays free to talk while
  the work runs. mago is a stdio MCP server and CANNOT spawn OR resume agents —
  the lead does both with the Agent tool (`run_in_background` to spawn,
  `SendMessage` to resume); mago only holds state, gates at the write, and
  shows the dashboard. So for each stage — investigate (→ `design`), write the
  failing tests (→ `red`), implement (→ `green`), and each review seat — the
  lead dispatches a subagent to do it, stays conversational, and on the
  completion wake-up records the result and `task_advance`-s (or, for a review
  seat, `review_report` / `review_consolidate`). This changes WHO runs a stage,
  never the gates — every rule (lane-first, TDD order, the close protocol) still
  holds; the lead is a thin, always-resumable orchestrator, and all state lives
  in the store so a wake-up or a compaction can resume from it.
- Resume over cold-spawn — reuse the context an agent already built: a subagent
  that already read its briefing and did its investigation is expensive to
  rebuild, so instead of always spawning cold the lead RESUMES the same agent
  (`SendMessage`) to preserve that context — most valuable on a re-round, when a
  reviewer's fix→re-review loop would otherwise re-derive everything. mago's job
  is to make a resume survive the lead: a resume needs the agent's HANDLE, and
  the handle lives only in the lead's conversation until it is written down, so a
  compaction/crash/`/clear`/new session loses it. The lead records the handle at
  `dispatch_open` (an optional, opaque, length-capped token — whatever the Agent
  tool returned; mago stores it verbatim and NEVER parses it, so any harness's
  format works), and reads it back with **`dispatch_list`** — the
  post-compaction recovery read: `dispatch_list(task_id?, state?, limit?)`
  returns each dispatch's
  `{id, task_id, label, handle, started_at, ended_at, tokens, duration_ms}`,
  so a cold lead can see which agents it spawned (`state=running`) and which are
  still resumable (`state=parked`) and wake the right one. The same row carries
  the seat's COST, so the retro is a read rather than a transcript
  archaeology: `dispatch_close` takes an optional `tokens` and `duration_ms` —
  the numbers the harness reports on the completion wake-up, which the lead
  already has in hand — and a task-scoped `dispatch_list(task_id=N)` adds a
  `totals` block over the whole scope (never just the returned page):
  `{dispatches, tokens, tokens_missing, duration_ms, duration_ms_missing,
  by_label[]}`, grouped by SEAT with a trailing round marker folded in
  (`review:security#3` and `review:security-r2` both count under
  `review:security`), ordered costliest-first, and past 20 seats the tail folds
  into `by_label_other`. Pass the numbers at the close or they are lost: the
  close is once-only, and an OMITTED value means "not reported", which is not the
  same as `0` — a reported zero is summed, an omission is counted, and every sum
  ships beside the number of rows that reported nothing, so a partial total can
  never pass for a complete one. Pure telemetry: no gate reads it.
- Per-seat: resume where there are no independence stakes, cold where a fresh
  verdict matters — the discriminator is INDEPENDENCE, not cost:

  | Seat | Ruling | Reason |
  |---|---|---|
  | investigate | resume | single agent, no independence stakes |
  | tdd-red author | resume | re-authoring after scope grows benefits from context |
  | implementer (green) | resume | it is the author; warm context is the point |
  | security / validity / coverage / refuter — targeted re-review of a fix to a finding the SAME seat raised | resume | "did my concern get addressed?" is the warm-context question — checking a named fix, not forming a fresh verdict |
  | security / validity / coverage / refuter — a brand-new round after `revise` where the diff moved broadly | cold | a fresh read beats a verdict-anchored report when the whole change moved; for the refuter the case is stronger still — an adversary that already "tried and could not" carries a pass-anchored prior into the next round, and fresh eyes are the seat's whole point |
  | consolidator | cold across rounds; resume only for an in-round re-run | this is the "independent reader, not the author, weighs findings" seat: across rounds it would carry its prior ship/revise proposal (the anchoring the rule prevents); within one round, re-reading the same pile is the same synthesis, not a new verdict |

- The dashboard while a subagent runs: the live git-diff is the in-flight
  signal — a subagent's edits land in the lane worktree and the dashboard diff
  updates in real time, so you watch the work appear. The step-tracker, though,
  reflects the last COMPLETED stage: `task_advance` records a transition at
  completion (it carries the stage's evidence), so while a subagent works toward
  the next stage the tracker still shows the previous one — a one-step lag the
  live diff covers. The dispatch chips close that lag: `dispatch_open` records a
  running subagent (a store-backed dispatch row) and the dashboard renders each
  open row as an 'agent running' chip (▶) at any stage, so stage-less work
  (investigate, the parallel review seats) is visible even before a
  `task_advance` lands. The lead opens on spawn and closes with `dispatch_close`
  on the completion wake-up so the running chip clears; close works regardless
  of the task's status, so a late wake-up can clear a dangling chip. A dispatch
  that was opened WITH a handle does not vanish on close — it becomes **parked**
  (a distinct ⏸ chip), the human-visible "warm agents you can resume" signal;
  the dashboard derives the three states from `(ended_at, handle)` — running
  (`ended_at IS NULL`), parked (closed but a handle survived), forgotten (closed
  with no handle, rendered as nothing) — with running and parked disjoint by
  `ended_at`, so a live agent is never shown as parked nor a parked one as
  running. A dangling chip (an agent that died without a close) is cosmetic — a
  completed/abandoned task is off the dashboard anyway (`ListLanes` filters
  `in_progress`).
- Every task ends with a review round, enforced by the server (a DB trigger
  refuses completion without a shipped round). The close protocol, run by the
  closing step (the lead session) once the task is green and before merging:
  1. Declare the diff shape with `review_scope`: run `git add -A` in the lane
     FIRST, then paste the verbatim `git diff --numstat --no-renames main` of the
     lane — untracked (new) files are invisible to `git diff`, so skipping the
     stage omits them and always makes the diff look smaller and less-new, which
     NARROWS the roster (the same fail-safe direction the derivation protects —
     see docs/rationale.md for the incident this step guards against). The
     server derives and records
     the round's roster: docs-only → coverage; small code diff → security +
     validity + refuter; additions-only code diff (declare
     `git diff --name-status --no-renames main` too; ≤ 3 new files, ≤ 200
     added lines) → validity + coverage + refuter; anything else (binary
     included) → all four. The refuter joins every roster containing a code
     seat; a docs-only round has no code to refute. No declaration means all
     four. On a **re-round** (round ≥ 2,
     after a `review_close(revise)`), ALSO paste the round DELTA — the verbatim
     `git diff --numstat --no-renames <prev-round-commit>` (and its
     `--name-status`) as `delta_numstat` / `delta_name_status` — so the roster
     is derived from what THIS round changed, not the cumulative lane diff that
     only grows: a one-line revise re-runs a small panel, not the full one. The
     server validates the delta's paths are a subset of the cumulative and
     fail-safes to the full roster on any mismatch, and it carries forward every
     seat that returned `fail` last round regardless of the delta's size (so the
     seat that raised a finding confirms it closed). This needs **one commit per
     round in the lane**, and WHEN it is made is load-bearing: commit AFTER the
     seats have reported and BEFORE you close the round — that hash is the state
     they reviewed, and the `review_consolidate` reply says so, because it is the
     last surface on which you can still act. Then **record it on that same
     close**: `review_close` takes an optional `round_commit`, stored verbatim and
     never verified. Committing after the close instead loses the recording
     entirely — the close is once per round (`currentRound` is
     `COUNT(decisions)+1`, so a repeat is refused `incomplete-review`), so a hash
     made afterwards has no row left to land on; and a hash captured after the
     next fix lands would make the following delta silently omit work. That commit
     also gives the drift seat a diffable per-round baseline instead of forcing it
     to reconstruct scope from mtimes. mago is git-blind: it never runs git, so
     the delta is a paste, like the cumulative — and so is the boundary. A
     round ≥ 2 declaration without `delta_numstat` therefore always comes back
     with an `issues` entry, in one of two shapes: with a hash on record it names
     that hash, WHICH round's close recorded it and how far back that is (the
     sticky read can reach past the previous close, so the delta may span several
     rounds); with none on record it says so and sends you to `git log` for the
     previous round's commit — the narrowing needs no stored hash at all, since
     the roster derives from the delta you paste. Guidance, never a refusal: the
     cumulative roster is the conservative one, and mago can neither find nor
     check a commit for you. The `why` in the reply names why each seat is in the
     roster (its size clause or `<seat>: failed round N`).
  2. Run the drift check — a cheap read of the lane's diff against the
     task's `brief` (criteria coverage, scope, test fidelity) — and record it
     with `drift_check`. A pass unlocks `review_report` — and stays required
     through `review_consolidate` and `review_close`: a drift fail re-run at
     the current head blocks the rest of the round until a re-run passes. A
     fail means fix first (a fresh red→green cycle if code changes), then
     re-run. The brief can grow mid-task — when the ask gains scope (the AoC
     part-2 case, or acceptance criteria added after `task_create`), append it
     with `task_amend_brief`; the drift check reads the composed brief, so the
     new clauses are covered like any other. On a `concurrent` or
     `destructive` task the checklist gains one question — does any TEST PIN a
     behavior that CONTRADICTS the brief's safety clauses? — and the reply's
     `next` repeats it; see the risk-class convention above for why.
  3. Spawn the round's required checker agents in parallel over the lane's diff:
     **security** (injection, quoting, secrets, resource abuse), **validity**
     (correctness, transactions, migrations, idioms), **coverage** (does the
     implementation cover every case in the task's `brief` — the initial ask
     or ticket text passed to `task_create`, plus any `task_amend_brief`
     addenda; `task_read` returns the composed brief), and — on every roster
     containing a code seat — the **refuter**, spawned with a purely
     adversarial framing: "this code has a bug; your job is to find it". The
     refuter is a red-team pass over the lane's diff hunting for a concrete
     failure the lens seats' domain framing might miss; a `fail` means it
     found and narrated one, a `pass` means it tried and could not.
  4. Record each report verbatim with `review_report` (verdict pass/fail).
  5. Consolidate — a reader applies the false-positive screen over the round's
     verbatim reports (`task_read` returns them) and proposes the decision,
     recorded with `review_consolidate` (proposal ship/revise). Spawn a
     dedicated consolidator AGENT when there is something to triage — a `fail`
     verdict, a split roster, or any surviving findings — so an independent
     reader (not the author of the code) weighs them; when the round is a
     unanimous pass with no findings the lead MAY consolidate inline (the
     server gates that a consolidation EXISTS, not who authored it), which
     keeps a trivial leaf round from paying a fourth agent. Either way the
     `review_consolidate` + `review_close` gates stay mandatory. The server
     refuses `review_close` until the consolidation is the round's last word: a
     stage move or any report recorded after it voids it (re-run the seat).
  6. Decide with `review_close`, and set the chain's **severity floor** while you
     are there: the optional `termination_rule` is free text (deliberately not an
     enum) that every later `review_scope` and `task_read` echoes, so each round's
     consolidator judges new findings against a stated floor instead of
     re-deriving ship-vs-revise philosophy from scratch (see docs/rationale.md
     for the incident behind why stating it from round 1 matters). It is
     **sticky**: a later close that omits it KEEPS the rule already on record —
     one forgetful close must not silently delete the floor, which is the very
     forgetting the field exists to survive — and passing a new one replaces it,
     with each close's own value staying on its own decision row for the audit
     trail. Unset, the responses carry a default floor. Like a finding, it gates
     nothing.
     `ship` unlocks completion (the drift pass
     stays required through completion too — a drift fail re-run after the
     ship blocks `task_update status=completed` until a re-run passes);
     `revise` means
     apply the fixes (a fresh red→green cycle if code changes) and run a new
     review round from scratch — but the PRE-MORTEM comes first, enforced by the
     server: after a `revise` close, `task_advance` back to `red` is refused
     (`no-premortem`) until one `premortem_record` lands for THAT ROUND at the
     current head. It is one cheap seat — a refuter-style attack on the PROPOSED
     fix, sketched as ~10 lines of pseudocode before any code exists — with no
     roster and no consolidation, and a `fail` verdict blocks nothing: finding
     the hole is what changes the fix, and the record is the point (see
     docs/rationale.md for the incident this seat guards against). One
     pre-mortem per REVISE, not per head: a `revise` close writes no
     `stage_log` row, so two consecutive revises share a head and the earlier
     round's pre-mortem does NOT carry over — the gate is keyed on
     `(stage_log_id, round)`, never the head alone (see docs/rationale.md for
     why that distinction is load-bearing). A revise whose fix needs no code
     change never advances to `red` and so is never asked for one: a docs-only
     fix has no ordering to pre-mort. The close reply carries the
     consolidator's proposal; overruling it is allowed but lands in `issues`
     on the record.
     Any `task_advance` after a ship voids it — the server only honors a ship
     made at the current stage head. Shipping over a `fail` verdict requires
     the acknowledgment in `notes`. Re-rounds are capped, of the same shape: a
     third `review_close(revise)` — the one that would open round 4 — is refused
     (`reround-cap`) unless `notes` record an explicit human decision. The count
     is `COUNT(review_decisions WHERE decision='revise')` — task-global, so a
     `ship` (operative or later voided by a stage move) never counts and a
     re-run seat never bumps it. The refusal is deliberate escalation: mago has
     no human channel, so past the cap the review is churning on nits or the
     approach is wrong, and the refusal names the count and stops the lead from
     mechanically opening another round — do NOT re-issue with `notes` to get
     past it unless a human actually decided round 4 is worth it.
- Checker discipline (the false-positive screen, borrowed from team-harness):
  a finding must be narratable as a concrete failure ("X happens, then Y
  breaks") with a file:line citation, verified by reading the code — vague
  unease, style preferences the sibling code doesn't follow either, and
  paraphrased claims are dropped by the checker itself. The refuter obeys this
  same discipline — its adversarial framing changes what it hunts, not the
  evidence bar. Exception: the security checker never self-drops — it reports
  everything ranked and the consolidator triages; that exception stays the
  security seat's alone.
- Latent-finding triage (the consolidator's ship-vs-revise line): once a
  finding survives the screen (it is a real, verified failure), decide by where
  it fails. A finding reachable by VALID input — input that honours the task's
  contract — is a real defect → revise (e.g. a corridor-compression collapse
  that fires on ordinary single-width mazes, not just a crafted one). A finding
  that fails ONLY on input CONTRADICTING the contract or trusted-input model is
  a documented latent NOTE → ship, carried forward in the record (e.g. a
  square-grid or fixed-input-choice assumption that every real input satisfies,
  or a feedback-ring / oversized-line DoS on a trusted local file). The
  distinguishing test: does the failure occur on the delivered/valid input, or
  only on input that violates the contract? Shipping a latent note still records
  it; a valid-input defect blocks the ship. That record is now a row rather than
  prose: `finding_record` writes one, `finding_list` reads them back for a task or
  across every task of a repo, `finding_resolve` closes one with the evidence that
  closed it, and `task_read(sections=["findings"])` returns a task's own. No gate
  consults a finding — an open one never blocks a ship or a completion, which is
  what keeps it a record and not a second `review_close(revise)`. A revise round's
  required items are readable at `finding_list(task_id=N, required=true)`.
- Findings sweep — the latent tier does not stay a record on its own: at each
  deep-dive/retro, or every ~20 completed tasks (whichever comes first), triage
  every open finding for the touched repo to resolved / withdrawn / kept-open
  via finding_resolve, so finding_list stays an honest answer to "what is
  outstanding" instead of accumulating write-only.
- Worktree hygiene — build and verify in a scratch copy, never the lane: a
  checker or build agent that runs `go build`, `go test -c`, or
  revert-verification (`git show main:file > file`; re-run; restore) does it in
  a THROWAWAY copy, NEVER in the shared lane worktree. The copy takes two steps,
  not one: `cp -r` the lane to a scratch dir **and then `rm -rf <copy>/.git`**.
  A worktree's `.git` is a pointer FILE, not a directory — one line, `gitdir:
  <repo>/.git/worktrees/<lane>` — and `cp -r` copies that pointer verbatim, so
  git commands run in an un-stripped copy operate on REAL repository state,
  which is exactly the operation the convention exists to isolate:
  revert-verification is done with `git show`/`git checkout`. VERIFY the removal
  before the first git command — `git status` in the copy must answer `fatal:
  not a git repository`. Stray build artifacts left in the lane are what force
  `git worktree remove --force` at close, and parallel checkers mutating the
  lane race each other. Correspondingly, a `git worktree remove` refusal on
  untracked files at lane close is the debris backstop, not a nuisance: inspect
  them first — they are a build/checker artifact that escaped scratch isolation
  — and only `--force` once you've confirmed there is no un-committed real work.
  The server stays git-blind (it never runs git), so this is discipline the
  lead and its agents keep, not a gate the server enforces. When several checker
  seats run in parallel, each takes its OWN scratch subdirectory (a distinct
  `cp -r` copy per seat) — never a shared one: two seats building or writing
  probe files in one scratch dir race each other exactly as they would in the
  lane (see docs/rationale.md for the incident this convention is based on).
- Clock-frame discipline — normalize before you order: any seat making an
  ordering or timing claim across two clock sources must convert BOTH to one
  frame first and state which. The store's `created_at` is UTC; a filesystem
  `stat` mtime is LOCAL — comparing them raw manufactures a phantom skew (see
  docs/rationale.md for the incident this discipline is based on).
  Likewise the declared numstat is a line COUNT, not the content: a same-length
  content change is NOT hidden — it shows as +1/-1 churn — but the counts alone
  cannot tell WHICH content moved, and a line edited in one round then reverted
  to its base value shows +0/-0 against `main` even though real churn happened
  between rounds (the per-round delta paste exists for exactly this net-zero
  reversion). So together with the untracked-files omission there are two
  independent ways the declared numstat can misrepresent the lane — never treat
  it as the whole truth of the diff.
