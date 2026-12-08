# ADR 0471: mugicrew a Workspace policy authorizes the loop to launch an eligible Signal, Survey or documentation Errand session

Status: Accepted
Date: 2026-12-08

Amends: ADR 0006 (mugicrew-signal-intake) "Activation is human-gated"; ADR 0129
(mugicrew-luffy-triages-signals…) §1 and §6, and the registry comments that say the
loop never dispatches a Signal or a Survey.
Builds on: ADR 0346 (mugicrew-an-approval-is-afk-while-workspace-auto-approve-is-on)
for the shape: an opt-in Workspace setting changes who starts a stage, without
changing its owner. ADR 0052 (claim is a status CAS), ADR 0154 (the per-effort
hold), ADR 0111 (Auto-exit), ADR 0410 (effective priority).

Spec: the loop launches eligible technical interactive stages without a human
pressing launch, while a material decision still reaches the human before any action
that depends on it.

## Context

On 2026-12-08 two P0 continuations sat open for hours: a Signal (amw-uuf.11) and a
Survey (amw-0m2.7.1). Both are HITL, so the loop skipped them (ADR 0006, 0129), and
the operator started each by hand with a brief. A queued item read as resumed, and a
completed interactive turn left its Drafts unpublished or its successor idle.

ADR 0346 handled the same shape for an Approval: the registry row stays HITL, and a
live setting turns it AFK. That does not fit here. An AFK Run is a headless session
with no pane, and a Signal's triage and a Survey's charting are interview sessions
whose prompts wait for the human's yes. What the operator did by hand is the
existing tmux HITL launch with an initial prompt; only the pressing of launch needs
to go.

## Decision

1. **A second, opt-in step of the tick.** `[progression]` in the layered
   `config.toml` (ADR 0112's layering; the local layer wins as a whole table) has
   `enabled` (default off), `kinds` (a subset of `signal`, `survey` and `errand`; default `signal` and `survey`, so an Errand is a further opt-in),
   `max_priority` (default 1, so P0 and P1; compared with the effective priority, ADR
   0410), `max_waiting` (default 3, item 4), and the optional `initiatives` and `labels`
   scopes, and `max_turn_minutes` (default 90, item 15). This table is an authority
   grant, so it is read strictly: a malformed table, a mistyped value, a key the table
   does not know (a typo of `initiatives` must not read as "every Initiative"), an
   empty `initiatives` or `labels` list or an unknown kind warns `config.unusable` and
   reads **off**, and an unusable local layer reads off too, never falling through to
   the checked-in table (an operator's off switch with a typo in it still stops the
   launches). The registry rows and `ModeOf` do not change: the
   AFK path still never dispatches a Signal or a Survey, `IsAFKLeaf` still says so,
   and `CountInflight` still counts AFK efforts only (the policy's sessions are counted apart, item 4). The tick then calls `dispatchShared` (item 14), which uses
   `progress`'s verdicts to launch a covered, ready bead itself. Off, the step returns
   at once and a Workspace is exactly as it was.
2. **Which kinds.** Signal and Survey, and Errand when `kinds` names it (item 21). A Grilling is a human's decision by
   definition, a Pivot and a Remnant settle scope or the fate of landed work, and a
   Checkup repairs the graph under a fence: an unattended session has nothing safe to
   do in any of them. Each can be added later by naming its brief section.
3. **Eligibility is one verdict with one cause**, the first failing leg in order: a
   live session; a pause (the human's `paused:manual`, one inherited from a
   container, or a failure's); an open blocker over a blocks edge, on the bead or on
   its Chart or Checkpoint; an earlier policy launch (`progression:launched`); the
   kind, the priority threshold and the scope; a Plan usage limit (`limitHeld`);
   Auto-exit off; the cap on sessions idle on a decision (`max_waiting`); a full pool. Beads that pass launch in
   effective priority, then own priority, then age, oldest first. Each bead is judged
   alone, so a blocked or held one never holds back an unrelated one.
4. **Capacity is the shared pool.** Free slots are `Pool(".")` (the shared and
   machine-local settings, and the `afk-pool-cap` a controller writes) minus the AFK
   efforts the tick holds, this tick's picks included, minus the policy sessions that
   are **working**, minus a human's live sessions. A working policy session holds a
   slot of the same pool the AFK dispatch draws on: the dispatch counts it with its
   efforts (`policyWorking`), so the AFK path cannot take the slot either. A policy
   session that ended its turn with no closing line, or has a prompt up, is idle on a
   human's decision. It does no work, holds **no slot** and blocks no other eligible
   launch. A session whose turn armed Auto-exit is finishing and still counts as working.
   Idle sessions are capped apart by `max_waiting` (default 3): at the cap no further
   policy launch starts and each waiting bead records `progression.waiting` with the
   resource wait `waiting-sessions-full`, never a silent skip. A pool of zero or an
   unreadable session table launches nothing. A wait for capacity or the provider is
   recorded and the bead stays queued.
5. **One claim.** The launch takes `dispatch.Claim`, the claim the loop takes for an
   AFK bead (the per-bead hold, then the status CAS, ADR 0052, ADR 0154), through the
   `claimBead` seam, in one function, `claimForProgression`. It runs after the
   refusals (no owner, an unrunnable profile) and before any write. A bead the TUI, a
   reconcile or the AFK path holds refuses at the CAS and starts nothing. The hold is
   released once the session exists: a HITL bead's liveness is the tmux session table
   (ADR 0036). A failed start releases the claim and the label; three in a row pause
   the bead `paused:failing` (ADR 0078).
6. **One automatic launch per bead.** `progression:launched` is written after the
   claim, before the session starts. A session that ends without closing its bead has
   raised a decision (item 8): the bead is open and labelled, the loop does not launch
   it again, and a human clears the label or launches it by hand, which ignores it.
7. **The brief.** The launch wraps the stage prompt with `contract.WithProgressionBrief`
   (the closing line stays last, so Auto-exit still arms). The shared brief encodes what
   may proceed without asking, what is never decided alone, the material technical risks
   to escalate, research before asking (and reuse of an earlier answer only when its
   authority, scope and conditions match, with provenance), and the decision packet.
   Its per-kind sections list the outcomes the session may take alone and the native
   record for an open decision. The agent's tool permissions are untouched: a permission
   prompt sets the pane's waiting bit and reads as awaiting a human decision.
8. **Launching authorizes the session, not its proposals.** A Signal session may
   ACCEPT only when the Signal itself states the outcome and the Destination restates it
   without adding scope (the Signal's own priority is copied, never changed), and
   DUPLICATE only with the target bead id and the evidence in the close reason. REJECT
   is the human's alone. FAST LANE (approval is Spec acceptance, ADR 0035), INITIATIVE,
   REROUTE and choosing an Initiative need the human's yes, as does an ACCEPT or
   DUPLICATE whose condition is not met: the session records the packet in one comment on
   the Signal and leaves it open. A Survey session maps the fog and seeds defog beads;
   a decision for a human is a grilling defog bead whose body is the packet, which
   blocks only the beads that depend on it. Narrowing or widening the Destination,
   splitting, handing back, rejecting, marking a duplicate and finishing in place need
   assent, so each is a grilling bead that asks.
9. **A finished turn is verified, not assumed.** The closing line arms Auto-exit,
   whose clean exit publishes the Drafts and settles the claim, as for a human's
   session. The loop remembers each launch to keep the evidence stages apart as events:
   `progression.launched` (dispatch accepted), `progression.started` (a later tick sees
   the session alive), `progression.stalled` (a turn ended with no closing line for
   ten minutes, or the pane exited, so nothing is published), `progression.ended` (with
   the bead's status). A ready covered bead that does not launch logs
   `progression.waiting` with its one cause on each change. A successor that becomes
   ready is judged on the next tick like any other, so a queued item is never reported
   as resumed.
   **A turn that waits on the human is surfaced once.** When a policy session's turn ends
   with no closing line armed, the loop records exactly one `progression.awaiting_decision`
   per (bead, session, turn): the bead id, the session id, the tmux locator (an attach
   command for the session) and the first 300 characters of the last assistant message.
   The turn's identity is `@turnat`, which `hitl-hook` stamps on every Stop or StopFailure
   with the excerpt in `@turnmsg`, and `session.Sessions` reads back; a later tick on the
   same turn is quiet, and a new turn ending is a new event even when no tick saw the
   session working between them. The dedupe memory is the loop's: a restart re-announces
   each turn still waiting once. `ps --stages` shows the same session as
   awaiting-human-decision with that locator.
10. **A status report.** `mugicrew ps --stages [--json]` classifies every open leaf
    stage with one status and cause: ready-not-dispatched, running,
    awaiting-human-decision, awaiting-external-owner, awaiting-prerequisite,
    provider-or-resource-wait, manual-hold, operational-failure. The words come from
    the same verdicts the tick uses (`Judge` for an AFK stage, the policy verdict for
    a HITL one). `verification-incomplete` is reserved for the verification repair.

11. **The launch re-reads under the claim.** The tick's read is old by the time the launch
    claims. After the claim the bead is read again: a pause label, a status other than
    in_progress, or a manual or context pause on any ancestor (closed ones included, as
    the AFK path's walk reads them, `loop/verdict.go` `inheritedPauseOf`) rolls the claim back,
    records `progression.rolled_back` with the reason and starts nothing; it counts toward no
    pause. The eligibility verdict reads closed ancestors through `bd show` too, and an
    ancestor it cannot read holds the bead.
12. **A held branch is read before the claim.** If another worktree holds the bead's
    branch, the launch writes nothing: one `progression.waiting` (resource wait,
    `branch-busy`, the holder's path) is recorded when the holder first appears or
    changes, and none while it stays. The post-start interlock stays as the race backstop.
13. **The labels scope is read on the bead or any ancestor**, as `initiatives` is, since a
    Survey is spawned without the Signal's labels.
14. **One pool, one order.** The AFK picks and the policy's eligible beads are merged into
    one order by effective priority, then age (each list keeps its own order; on a full
    tie the AFK pick goes first) and take slots of the one pool in that order, so a P0
    Signal is not starved by a P2 build, and a P0 build still beats a P2 Signal.
15. **A stalled turn is watched, not forced.** Two causes record one `progression.stalled`
    per (bead, session, clock start) with the locator: a turn ended with no closing line
    for ten minutes after `@turnat`, and a turn not ended for `max_turn_minutes` (default
    90) whose window has produced no output for ten minutes. The clocks are tmux's
    (`@turnat`, `#{session_created}`, `#{window_activity}`), so a loop restart does not reset
    them. The session is never touched.
16. **A provider limit is read in a policy session too.** When a turn ends, the harness's
    optional `SessionLimiter` reads the session's own transcript: a last line that is a 429
    API error with a reset to come is a limit. It holds claude dispatch until the reset
    through the loop's existing hold (which is memory only, so a loop restart forgets it
    until the next limited effort or session sets it again: a known limit of that
    mechanism), records `progression.limited` instead of an awaiting-decision, and gives the
    bead its launch label back, so a limit never spends the one automatic launch.
17. **The hook's excerpt is made safe.** `hitl-hook` drops control and format characters
    (a NUL made exec refuse the whole tmux call), folds whitespace, cuts to 300 runes and
    trims trailing semicolons and backslashes (a trailing semicolon ended the tmux command
    early and dropped the waiting bit's companions).
18. **The TUI counts the same slots.** The run-now pool gate and the pool gauge count the
    working policy sessions with the AFK efforts through `loop.PolicyWorking`, the one count
    the loop uses.
19. **A failure every bead shares is no bead's failure.** A start that fails because tmux
    is missing ends the tick's policy launches and counts toward no bead's three-strike
    pause. An Admit error is recorded as `progression.admit_failed`.
20. **The report names the question records.** A ready Grilling or Pivot reads
    awaiting-human-decision (`decision-record-open`) in `ps --stages`.
21. **An Errand is launched only when every gate passes.** `kinds` may name `errand` (the
    recommended Workspace setting is `kinds = ["signal", "survey", "errand"]`, `max_priority
    = 2`: Errands at P0-P2, and the P2 Signals and Surveys too, since Anton asked for every
    stage to be unblocked; the cost is bounded by `max_waiting` and the shared pool). The
    Errand registry row stays human-launched. The gates: (a) the label `progression:auto`, a
    positive opt-in, so an Errand nobody marked safe stays a human's; (b) `HumanGate`: no
    marker `[irreversible]`, `[elevated]` or `[secret]` (inside square or round brackets,
    within 40 characters of the bracket) and no `Ask:` (at the start of a line or after any
    character that is not a letter or digit), read over the description, notes, design and
    acceptance criteria. Lines are cut at LF, CR, VT, FF, NEL and the Unicode line and
    paragraph separators, then normalized (list markers, numbering, quote marks, emphasis,
    full-width characters, escapes, spacing), erring toward the gate: a quoted line gates too.
    It applies covered or not, and `ps --stages` shows awaiting-human-decision
    (`human-gate:<reason>`); (c) a runnable `Check:` line, one that is the Errand's own (not
    quoted, not inside a fenced or indented block, and the quote carrying on past VT, NEL and
    U+2028) with a value that is not a placeholder (empty, TBD, TODO, n/a, none, pending, "no
    check", "not applicable", a bare mark, any of them in brackets, or an `<angle>` template), since with
    none "every Check passed" is vacuously true (`human-gate:no-check-line`, awaiting a
    human); (d) no live session of any other Errand bead at the repo root, however it started
    and whatever its label (a policy session limited by the Plan keeps a live pane but gets its
    launch label back; a human's has none), because an Errand has no worktree of its own:
    `branchBusy` reads the root as the holder (`errand-root-busy`), and `ps --stages` reads
    the same live sessions. The launch re-reads the Errand under the claim, so a gate added,
    the Check or the label removed since the tick rolls the claim back. Every other leg (holds,
    scope, priority, capacity, order, the one launch per bead) is the same as for the other
    kinds. An Errand session is read-only: no file edit, commit, push, worktree or branch in
    any repository (the owner's decision; Brook's guide prompt already says no worktree or
    commits), and the shared section's "task-branch publication" is withdrawn for it. Work that
    needs a file change is filed as one offshoot Signal (discovered-from the Errand, the normal
    Build path) and the Errand stays open; that is the only bead the session may create, and it
    writes to no other bead and to no `progression:*` label. Decision record: an unattended
    policy Errand session may file exactly one offshoot Signal for a needed file change, and
    leaves the Errand open. The operator made this decision under Anton's progression authority
    on 2026-12-08. For policy sessions only, the brief overrides `brook/prompts/errand.md`
    (stuck exit), which has the guide offer that Signal and file it only on the human's
    approval; a human-launched Errand session is unchanged. The brief also forbids a
    production or staging mutation, a paid action, a deploy, an approval, any external message
    or post (Jira, Slack, email) and any write to GitLab or another Forge, and marks quoted
    third-party text as untrusted data. A step that turns out to need one stops the session
    with the decision packet as a comment on the Errand, which stays open and claimed (an
    Errand's clean exit is never settled back to open) and labelled, so it reads as awaiting a
    decision. The session closes the Errand itself only when every Check in it passed in its
    final pass and it has at least one, replacing the guide's "ask the human to close" step,
    since nobody is attached. A pivot, a Critique and an amendment of the steps are not the
    session's to make.
22. **A prompt is told, and a turn is measured from its prompt.** A policy session at a
    prompt (waiting bit `ask`) records one `progression.awaiting_permission` with the locator
    while the prompt stays up, or `progression.awaiting_elicitation` when it is an MCP server's
    question: the hook records which in `@askkind`, from a PermissionRequest or an elicitation
    Notification. The hook stamps `@turnstart` on every UserPromptSubmit, and the watchdog's
    turn-not-ended cause measures the working turn from it (or from the end of the last turn if
    later), not from the session's creation. A pane a human resumed carries `@resumed`, the
    resume's time in nanoseconds (set by `Resume`, which respawns the pane inside the old tmux
    session, so `session_created` is old, and which unsets `@turnat` and `@turnstart`). With no
    prompt and no turn yet nobody is running a turn in it (it waits for its human to type), so it
    is never reported, however long it sits; once a prompt is submitted the turn is measured
    from that prompt.

## Consequences

- An Errand written as free text (a doc fix with no `## Steps`) has no Check line, so the
  policy refuses it until one is added. The real doc-fix Errands of the live graph are of
  this shape, so none launches until a Check is written and the label set. An Errand session
  makes no file change, so a doc fix is filed as an offshoot Signal and the Errand's own
  Checks verify it afterwards; this has not been run against a live session.
- A Workspace that does not set `[progression]` is unchanged.
- A policy session still stops at a human gate: it escalates in the native records
  and ends. The cost is that a Signal that needs a decision is launched once, spends
  one session, and then waits for the human like any other.
- A session that ends a turn with no closing line holds its Drafts until a human
  exits it. The loop names the blocker; it does not force the exit, since a forced
  clean exit publishes whatever Drafts exist.
- A working policy session takes a slot of the shared pool, so policy launches and AFK
  efforts together never exceed it. A human's own sessions still count against what a
  policy launch may take but not against the AFK pick (spec §6.3), as before.
- A session idle on a decision frees its slot, so up to `max_waiting` of them can sit
  while other work runs. The cost is that total live sessions can exceed the pool by
  that many, all of them waiting on the human, not working.

## Considered Options

- **Turn the registry rows AFK while a setting is on (ADR 0346's mechanism).**
  Rejected: an AFK Run is headless, and these prompts are interviews. It would also
  put a Signal in the AFK pool's count and in `IsAFKLeaf`'s fence.
- **A headless harness path.** Rejected for now: it would fork the prompts and lose
  the pane, the transcript and the Auto-exit publication the operator already uses.
- **Force the exit of a stalled turn.** Rejected: a forced exit publishes Drafts the
  turn may have meant to hold. Recorded as `progression.stalled`; the choice to force
  stays with the human.
- **A first-class question record.** Rejected as larger than the problem: a Survey has
  the grilling bead, and a Signal has the comment, the label and the status report.
