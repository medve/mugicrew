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

### 1. `[context.<name>] max_afk` caps one context's AFK efforts

```toml
[context.caselaw-corpus]
repo = "caselaw-corpus"
max_afk = 1
```

- **Meaning.** At most `max_afk` AFK efforts of that context run at once. It is an
  integer >= 1, an optional key of the context table, read from both layers with the local
  layer winning as a whole table, like `gate`. A value that is not an integer >= 1 logs
  `config.unusable` and leaves that one context uncapped; the rest of the table is
  unaffected. No key means no cap, and then no bead is read for it.
- **Same pool accounting.** The cap is a second condition in `selectDispatch`, after the
  shared pool, the container-step and the owner checks: a candidate whose context is full is
  skipped without spending a pool slot and selection falls through to the next candidate, so
  an unrelated context still fills the pool. The count is the AFK efforts that hold a pool
  slot (`CountInflight`'s set: in progress, `mode:afk`, not orphaned) plus this tick's picks.
  Policy sessions are HITL and count only in the pool, as before.
- **Context of a leaf.** Leaves carry no `context:` label (ADR 0166), so the context is the
  bead's own label, else the nearest ancestor's (at most four reads, cached per tick).
  An unreadable ancestor places the bead in no context: the cap never holds what it cannot
  place.
- **Wait cause.** A bead the cap holds back logs one `progression.waiting` with
  `status=provider-or-resource-wait`, `cause=context-afk-full`, `holders=<context>` and
  `max_afk`, again only when the context it waits on changes. The TUI run-now path and
  `ps --stages` are unchanged: the cap is the loop's dispatch rule.
- **Prompt.** The Build and Critique prompt (`franky/prompts/build.md`) says a wait for a
  shared local test slot is a queue, not a failure: run long suites in the background and
  wait at least 120 minutes for the exit code.

### 2. A landed Checkpoint carries its open Build and Critique members

The loop's straggler backstop (ADR 0124) already reads each closed parent of an open bead
once per tick. For a parent closed `landed: <sha>` it now carries each open `build` or
`critique` member that is not claimed and not a Draft (`strand.CarryOrphans`):

1. File one offshoot Signal under the Checkpoint's Initiative (the member is the cause,
   so `OffshootPlacement` finds the Initiative). Its title is the member's, suffixed
   `: carried after <checkpoint> landed`, its description is the member's followed by a
   paragraph naming `Branch: effort/<id>` and `Head: <sha>` (or that the branch was never
   cut). It is born open, never a Draft: published at once.
2. Close the member `superseded: landed before this member; carried to <signal>`, over any
   open blocker. `effort/<id>` is kept; the Signal names it.

Idempotent: a closed member is not listed again, and a Signal made before a crash (the
member still open) is found by its title on the member's `discovered-from` edges and
reused. A claimed member is left to its own integrate refusal (ADR 0201). A failure logs
`member.carry_failed`, leaves the member open and retries next tick. Each carry logs
`member.carried`. The carried ids are not dispatched in the tick. Under gitlab the
Remnant (ADR 0434) already sweeps a landed Checkpoint's children, so this finds none there.
Other member kinds (Conflict, Review, Approval) keep their own paths.

`superseded:` does not start with `obsolete:`, so the member does not read as swept: it
closes with its own effort and Drafts as a closed member would, and the closed landed
Checkpoint is not held by it (ADR 0201 §3).

### 3. A held Build publishes its Signal Drafts and never drops a Draft unrecorded

When a Build or Critique effort fails and the bead is `paused:not-built` (a verified hold
written by `session.HoldBuild`, which includes an exhausted retry), `effort.fail` first
publishes the effort's `kind:signal` Drafts in one batch (`bd.PublishKind`), recording
`draft.published` with `held=true`, then deletes the rest as before. A hold is a human's
next step, so the offshoot Signal the session filed must reach the Initiative. Every
Draft the delete removes now also records one `draft.discarded` (Warn) with its id and
creator, besides the existing `draft.deleted`. A failure that is not a hold (a native
retry, a crash) still deletes every Draft so the retry does not adopt them (ADR 0059 §6).
A later run-now of the held bead may file its Signal again; the human closes the duplicate.

### 4. A policy-launched session allows the commands its brief names

`contract.Invocation` gains `Allow`, extra `permissions.allow` rules for the HITL launch.
`WithProgressionBrief` sets it from `ProgressionAllow(kind)`, and the claude harness adds
it to the `--settings` it already passes:

| Kind | Rules |
|---|---|
| Signal | `Bash(mugicrew reconcile:*)`, `Bash(mugicrew signal offshoot:*)`, `Bash(bd comments add:*)` |
| Errand | `Bash(mugicrew signal offshoot:*)`, `Bash(bd comments add:*)`, `Bash(bd close:*)` |
| Survey | none |

These are exactly the commands the brief tells the session to run. A rule grants no
authority the brief withholds (an Errand still files no other bead, a Signal still does
not reconcile without a recorded decision); it removes only the prompt the classifier
would raise. No blanket `Bash(*)` or `bd` rule is added, because Claude drops broad rules in
auto mode and they would widen the session. Resume passes no extra rule: a human is attached.
This is not verified against a live auto-mode classifier; the first policy Signal that
reconciles after release is the check.

## Consequences

- A Workspace sets `max_afk = 1` on a context whose test run is serialised, and its Builds
  queue in bd instead of at the lock. The cap does not shorten a suite.
- A landed Checkpoint with an open member stops stalling: one Signal per member, nothing lost.
- A held Build's Signal can duplicate on a later run-now; accepted over losing it.
- Hand-edited machine-local config with a mistyped `max_afk` warns and runs uncapped.
