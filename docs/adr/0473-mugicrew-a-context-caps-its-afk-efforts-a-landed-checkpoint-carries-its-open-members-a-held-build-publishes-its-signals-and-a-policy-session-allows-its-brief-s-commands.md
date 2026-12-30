# ADR 0473: A context caps its AFK efforts, a landed Checkpoint carries its open members, a held Build publishes its Signals, and a policy session allows its brief's commands

Status: Accepted
Date: 2026-12-09

Amends: ADR 0468 (a-build-or-critique-completes-only-on-a-verified-revision…) for the
Drafts of a held Build or Critique; ADR 0201 (a-landed-container-s-child-closes-obsolete…)
for a member that never reaches an integrate; ADR 0471 (policy-authorized-launch…) for
the settings a policy session starts with.
Builds on: ADR 0059 §6 (a failed effort deletes its Drafts), ADR 0070 (the shared pool),
ADR 0124 (the straggler backstop), ADR 0470 (every launch takes the same claim).

Four defects seen live on 2026-12-09 after release 703a196.

## Context

1. **A shared test slot starved Builds.** caselaw-corpus runs its pgTAP and e2e suites
   through one machine-wide flock. The loop dispatched up to `concurrency` (5) Builds and
   Critiques of that repo at once; each waited on the lock until the worker's own 1800 s
   timeout, then failed verification (amw-0m2.12.1, amw-5qi.16.7).
2. **A member orphaned by its Checkpoint's land.** A Checkpoint closed `landed: <sha>` while
   a Build or Critique member was still open (paused or retrying). Every later dispatch
   ended in "Build Checkpoint is no longer active", and `mugicrew withdraw` refused it
   (amw-3l6.11.13, amw-ige.5.18). ADR 0201 carries a member only when its integrate is
   refused, and a member that cannot finish never integrates.
3. **A held Build's offshoot Signal vanished.** A Build that ended with a hold or
   needs-human result and said it filed a Signal left no published bead (amw-0m2.9.3). The
   effort failed, so `effort.fail` deleted its Drafts (ADR 0059 §6) with only a
   `draft.deleted` event.
4. **The auto-mode classifier refused a recorded decision.** A policy-launched Signal
   session ran `mugicrew reconcile <signal> --spec <file> …` after a human decision was on
   record, and the classifier refused it (amw-uep.6). The policy session carries the same
   `--settings` as a human launch: the Crew doc Read grant and the hooks, no command rule.

## Decision

### 1. `[context.<name>] max_afk` caps one context's worker efforts

```toml
[context.caselaw-corpus]
repo = "caselaw-corpus"
max_afk = 1
```

- **Meaning.** At most `max_afk` Build, Critique and Conflict efforts of that context run
  at once. These are the kinds that run a worker session whose suite takes the shared test
  slot. Mechanical kinds (Landing, Rollback, MR Watch, Latch, a Checkpoint's land step) and
  Review, Research and the rest are neither counted nor held. `max_afk` is an integer >= 1.
- **Config.** Both layers are re-read every call. Each context falls through per key: the
  local layer's usable `max_afk` wins, else the shared layer's applies, even when the local
  layer declares the context for other keys. A value that is not an integer >= 1 logs
  `config.unusable` and falls through; with no usable value the context is uncapped. A key
  a context table does not read (a typo such as `max-afk`) and a top-level `max_afk` log
  `config.unusable` as well. No key anywhere means no cap, and then no bead is read for it.
- **Same pool accounting.** The cap is a second condition in `selectDispatchCapped` (`selectDispatch` is its no-cap form; the tick calls the capped one), after the
  shared pool, the container-step and the owner checks: a candidate whose context is full is
  skipped without spending a pool slot and selection falls through to the next candidate, so
  an unrelated context still fills the pool. The count is the running capped-kind efforts
  among `CountInflight`'s set (in progress, `mode:afk`, not orphaned) plus this tick's picks.
  Policy sessions are HITL and count only in the pool, as before.
- **Context of a leaf.** Leaves carry no `context:` label (ADR 0166), so the context is the
  bead's own label, else the nearest ancestor's (at most four steps). Ancestors are read from
  the tick's open list; `bd.Show` is called only for an id missing from it, once per
  ancestor id per tick, so a quiet tick reads nothing. A candidate whose ancestor cannot be
  read is not held (the cap never holds what it cannot place). A running effort whose
  ancestor cannot be read counts against every capped context and logs `context.unresolved`,
  so a transient read failure never admits one effort too many.
- **Wait cause.** A bead the cap holds back logs one `progression.waiting` with
  `status=provider-or-resource-wait`, `cause=context-afk-full`, `holders=<context>` and
  `max_afk`. It is told again only when the context it waits on changes: a bead is forgotten
  once it is admitted or is no longer a candidate, not when a full pool keeps the tick from
  reaching it. `ps --stages` and the TUI run-now path are unchanged: the cap is the loop's
  dispatch rule.
- **Prompt.** The Build and Critique prompt (`franky/prompts/build.md`) says a wait for a
  shared local test slot is a queue, not a failure: run long suites in the background and
  wait for the slot's exit code before calling it stuck. It names no fixed duration, since
  the lock and its holders belong to the repo.

### 2. A landed Checkpoint carries its open Build and Critique members

The loop's straggler backstop (ADR 0124) already reads each closed parent of an open bead
once per tick. For a parent closed `landed: <sha>` it now carries each open `build` or
`critique` member that is not claimed, assigned or a Draft (`strand.CarryOrphans`):

1. File one offshoot Signal under the Checkpoint's Initiative (the member is the cause,
   so `OffshootPlacement` finds the Initiative). Its title is the member's (cut to fit bd's
   limit), suffixed `: carried after <checkpoint> landed`; its description is the member's
   followed by a paragraph naming `Branch: effort/<id>` and `Head: <sha>` (or that the
   branch was never cut). It is born open, never a Draft: published at once.
2. Close the member `obsolete: container landed; carried by <signal>`
   (`bd.CarriedByReason`), over any open blocker. `effort/<id>` is kept; the Signal names it.
   This is the reason ADR 0201 gives a child carried out from under a landed container, so
   Jinbe's MR close-out reads "not shipped with this MR: carried by <title>" for a filed
   Critique, and the member reads as swept. It does not hold the drain (ADR 0201 §2).
   When the member is paused the Signal adds that a retained checkout with uncommitted work
   may remain, named in the member's comments.

Guards. The member is claimed first (`bd.Claim`, the same atomic status claim every launch
path takes) before anything is filed, and the claim is released on any skip or failure. A
run-now that claims it first makes the carry skip it with `member.carry_skipped`; one that
comes later is refused. So there is no window between a re-read and the close, and a skipped
member leaves no stray Signal. A member an open Remnant of the Checkpoint is blocked on is
the Remnant's (`strand.File` keeps and adopts the paused and running children): the loop
leaves it, so the Remnant's blocker is never closed without its `Child:` or `Kept:` line.
Idempotent: a closed member is not listed again, and a Signal made before a crash (the
member still open) is found by its title on the member's `discovered-from` edges and reused;
a same-titled Signal that is already closed is a human's earlier verdict, so the member gets
a fresh one under a ` (carried again)` title. A failure logs `member.carry_failed`, leaves
the member open and retries next tick. Each carry logs `member.carried`. The carried ids are
not dispatched in the tick. Other member kinds (Conflict, Review, Approval) keep their own paths.

### 3. A held effort publishes its Signal Drafts and never drops a Draft unrecorded

`session.HoldBuild` returns a typed hold error (`contract.HeldError`, matching
`contract.ErrHeld` through `errors.Is`, message unchanged) only when its `paused:not-built`
write succeeded. A dispatch child hands it to its parent as the intent's `Held` flag, as it
hands a `LimitError`'s `Limit`; an in-process run returns it directly. `effort.fail` treats
an effort as held when `errors.Is(err, contract.ErrHeld)` or the flag is set, not from a
label: `paused:not-built` outlives a hold (only a success lifts it), so a run-now retry that
died for another reason would read as held. It covers Build, Critique and Conflict, every
kind `HoldBuild` is reached for. A retained checkout of an unclosed Build
(`retainBuildTree`, the paused write succeeded or the bead was already paused) returns the
same typed hold. The integrate backstop's `holdSpentDeferral` calls `HoldBuild` but discards
its error, so that hold is untyped: a Conflict ending there still has its Signal Drafts
deleted (with `draft.discarded` per id).

For a held effort `effort.fail` first publishes the effort's `kind:signal` Drafts in one
batch (`bd.PublishKind`), recording `draft.published` with `held=true`, then deletes the rest.
A hold is a human's next step, so the offshoot Signal the session filed must reach the
Initiative. If the publish fails, those Signal Drafts are kept (`bd.DeleteDraftsKeeping`),
`draft.failed` is recorded and the rest are still deleted: a transient batch failure never
loses the Signal. Every Draft the delete removes also records one `draft.discarded` (Warn)
with its id and creator, besides the existing `draft.deleted`. A failure that is not a hold
(a native retry, a crash) still deletes every Draft so the retry does not adopt them
(ADR 0059 §6). A later run-now of the held bead may file its Signal again; the human closes
the duplicate. The published Signal carries only the edges its own Draft was created with.

### 4. A policy-launched session allows the commands its brief names, for its own bead

`contract.Invocation` gains `Allow`, extra `permissions.allow` rules for the HITL launch.
`WithProgressionBrief` sets it from `ProgressionAllow(kind, inv.BeadID)`, and the claude
harness adds it to the `--settings` it already passes:

| Kind | Rules (`<id>` is the launched bead) |
|---|---|
| Signal | `Bash(mugicrew reconcile <id>:*)`, `Bash(mugicrew duplicate <id>:*)`, `Bash(bd comments add <id>:*)`, `Bash(mugicrew signal offshoot:*)` |
| Errand | `Bash(bd close <id> --reason completed)`, `Bash(bd comments add <id>:*)`, `Bash(mugicrew signal offshoot:*)` |
| Survey | none; with `routine = true`, `mugicrew signal offshoot` |

These are the commands the brief tells the session to run, each bound to its own bead
where the command names one, so a rule never lets a session reconcile, comment on or close
another bead. An Errand's close is the exact command its brief gives. A prefix rule cannot
see flags, so the rules do not stop `mugicrew reconcile <id> --initiative …` or `--checkpoint …`:
the brief remains the guard for those. `mugicrew signal offshoot` is the one rule not bound to the bead: the Signal
and Errand briefs let the session file an offshoot whose cause is its bead, and the verb
carries its own refusals. A rule grants no authority the brief withholds; it removes only the
prompt the classifier would raise. No blanket `Bash(*)` or `bd` rule is added, because Claude
drops broad rules in auto mode and they would widen the session. An empty bead id gets no rule.
Resume passes no extra rule: a human is attached. This is not verified against a live
auto-mode classifier; the first policy Signal that reconciles after release is the check.

## Consequences

- A Workspace sets `max_afk = 1` on a context whose test run is serialised, and its Builds
  queue in bd instead of at the lock. The cap does not shorten a suite.
- A landed Checkpoint with an open member stops stalling: one Signal per member, nothing lost.
- A held Build's Signal can duplicate on a later run-now; accepted over losing it.
- A mistyped `max_afk` or key warns and the context runs uncapped (unless the other layer has a usable value).
