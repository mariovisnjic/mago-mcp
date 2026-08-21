# Incident rationale

CLAUDE.md's conventions each carry a rule; several of them also used to carry
the round-by-round incident narrative that justified the rule, inline. Task
155 (context diet) moved those narratives here, leaving a one-line pointer at
each excision point in CLAUDE.md. The rules stay in CLAUDE.md and stay
complete — this file is the "why", not a second copy of the "what".

## risk-class gate (state/interleaving check)

Task 139 (go-torrent) was classed both concurrent and destructive, and its
design evidence never opened a section shaped like the gate requires — no
heading, no label line, nothing a checker could walk cell by cell, and
rounds 2-5 were each one missed cell of the same winner-intent times
loser-intent times shutdown-latch interleaving (findings 221, 222, 223,
224). When round 5's validity seat finally sat down and walked every cell,
each one checked out immediately — the enumeration itself was cheap, and it
was only its absence across four earlier rounds that was expensive. That is
the whole case for requiring the section to exist before code does: not
that enumerating cells is hard, but that skipping the enumeration is what
actually cost four rounds of review.

The same task is also why the risk-classed drift question has real teeth.
Task 139's round-1 drift check passed with "assertions are behavioral … No
drift" while one of its own tests pinned exactly the unsafe behavior the
class exists to catch — an empty-root input resolving to nil even though a
marked folder existed elsewhere in the tree — and the next round paid a
full four-seat panel to find it, recorded as finding 215. A drift check
that only counts criteria coverage will wave a test like that through every
time; the extra question exists because "the test passes" and "the test
proves the safe behavior" are two different claims.

## review_scope's git add -A step

Task 83's round 1 review declared its diff shape without running `git add
-A` first. The result: 79% of the added lines — 1,639 of 2,078 across 3 new
files — were invisible until `git add -A` staged them, so the roster
derivation sized the round off barely a fifth of the real change. Untracked
files are exactly the blind spot `git diff` cannot see past on its own;
skipping the staging step can only narrow the diff a declaration is
computed from, never widen it, which is why the step comes first and is not
optional.

## termination_rule (the severity floor)

The termination_rule field exists because of one chain: task 139 ran five rounds
because its floor ("a NEW finding that is pessimistic-direction, cosmetic, or
requires a narrower interleaving than the last confirmed defect is recorded
latent, not fixed") was only invented ad hoc by the round-4 consolidator, and
stated from round 1 the chain plausibly terminates at round 3. The later
rounds were not surfacing new categories of problem — they were relitigating
how strict "new finding" should be, one round at a time, because nothing had
been written down the first time.

## pre-mortem (the revise-round attack on the proposed fix)

Task 139 is why: its round-3 defect (finding 223, "Round-3 regression") and
its round-4 defect (finding 224) were each a control-flow consequence of
the PRECEDING round's blessed fix — all three fixes were orderings of the
same three operations in one critical section — and each cost a full
four-seat round to find after implementation. A cheap adversarial pass over
the proposed fix, sketched as ~10 lines of pseudocode before any of that
code existed, would have caught the same ordering mistake for the price of
one seat instead of four.

That history is also why the pre-mortem obligation is keyed on
`(stage_log_id, round)` rather than on the stage head alone: a `revise`
close writes no new `stage_log` row, so two consecutive revises share a
head, and keying it on the head alone is a defect this task shipped in
round 1 and paid a full four-seat round to find — the same shape of defect
the pre-mortem step exists to catch elsewhere, this time in the gate's own
implementation.

## worktree hygiene (scratch copies per checker seat)

Task 83 is also the case for giving every parallel checker seat its own scratch
subdirectory rather than a shared one: one seat wrote a probe test file into a
scratch path a concurrent seat was already using, and the two writers raced
each other exactly as they would have raced inside the shared lane worktree —
the isolation a scratch copy is supposed to buy was undone the moment two
seats were pointed at the same copy of it.

## clock-frame discipline (normalizing before ordering)

Task 83's round 3 is the case for converting clock sources to one frame
before comparing them: a reviewer compared the store's UTC `created_at`
against a filesystem `stat` mtime, which is reported in local time, without
converting either one first, and invented a +2h gap that did not exist — a
phantom skew that three seats then spent effort rebutting before anyone
noticed the two timestamps had never been in the same frame to begin with.

## review_scope's round-delta guidance (the cost of declaring the cumulative diff)

Task 139 is the number behind the round >= 2 guidance in review_scope's
reply: three re-rounds, each one declaring the CUMULATIVE lane diff because
no `round_commit` was on record to diff against, sized the roster off
758-911 lines of cumulative diff for round deltas of only ~30-120 changed
lines each time — a full four-seat panel paying for work an order of
magnitude smaller than what it was shown. Declaring `delta_numstat` against
the previous round's commit instead derives the roster from what THAT round
actually changed, which is what the guidance exists to steer a lead toward.
Task 156 (context diet) moved this narrative here from the reply text
itself: the number justifies asking for the delta once, in the place a lead
reads it when curious, not on every round-2 review_scope call that already
took the hint.
