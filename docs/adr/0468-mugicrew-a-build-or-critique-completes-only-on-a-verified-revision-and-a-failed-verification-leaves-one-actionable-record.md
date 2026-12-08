# ADR 0468: a Build or Critique completes only on a verified revision, and a failed verification leaves one actionable record

Status: Accepted
Date: 2026-12-08

This ADR records the completion contract commit 3e0dd58 added to `franky`
(`build_result.go`, `session/build.go`) and extends it for repair record amw-ozg.
It amends no earlier ADR. It builds on ADR 0078 (the consecutive-failure pause),
ADR 0104 (`paused:not-built` is lifted only by a counted integrate) and ADR 0415
(close reasons).

## Context

A worker that exits 0 is not evidence that its required checks passed. 3e0dd58
made Franky close a Build, or a Critique that changed code, only after a
structured result naming the exact effort HEAD, every required check, the build
check, the full suite and the self-review, all `passed` (or `not-applicable` with
evidence). The controller publishes that exact tree itself. Two gaps remained.

1. A verified slice that adds nothing because a sibling already delivered the
   scope (observed on amw-5qi.16.2, 2026-12-08) was refused. The integrate step
   accepted an unchanged tree only when this bead's own `Build:` trailer was on
   the Checkpoint, which a no-op leaf never has. The refusal was a hold, so exact
   verification could not advance.
2. Retry exhaustion paused the bead with a one-line `Not built:` comment and no
   attention event, and nothing marked the bead as verification-incomplete.

## Decision

1. **`no_change` claim.** A `verified` result may carry
   `"no_change":{"evidence":"<where the scope already lives>"}`. Franky then
   calls `session.IntegrateVerifiedNoChange`. Git re-proves the claim under the
   container CAS: the clean attested HEAD must be the current effort HEAD and its
   tree must equal the Checkpoint tip's tree. Nothing is committed. A claim whose
   tree differs is `ErrVerificationStale` (one native retry, then a hold). A
   pinned Critique rewrite cannot use it. Without a claim, an unchanged tree
   still needs the bead's own trailer, as before, so an unproven no-op is still
   refused. Every check, the full suite and the self-review are still required on
   that HEAD, and the Checkpoint's Review still runs. Code-changing integrations
   still carry their `Build:` or `Critique:` trailer.
2. **Verification-incomplete label.** Every unverified outcome (a retry, a hold,
   an invalid result, a stale integration) sets `build:verification-incomplete`.
   Only a verified integration clears it, so the state never reads as an
   ordinary wait.
3. **One record and one event per hold.** `holdBuild` pauses `not-built`, writes
   one comment that begins `Not built:` (so ADR 0104's readers still match) and
   adds Cause, Evidence, Attempted, Outcome, Blocker and Next trigger lines, and
   logs one `effort.paused` Warn carrying the same facts. The pause stops
   re-dispatch, so neither repeats per tick, and the bead is `Stranded`, so the
   loop's failure count (ADR 0078) does not add a second pause.
4. **Budget unchanged.** One native retry per bead, persisted as
   `build:verification-retry-used`. A provider limit, a manual or abandoned hold
   and a provider error return before the budget is read, so they consume none.

5. **Conflict uses the same result.** A Conflict rewrites the Checkpoint and
   already publishes through the resolver's own `mugicrew integrate`, a
   replace-CAS whose exits (conflict, landed, off-pin re-pin, no cut point) the
   backstop settles. Moving that publication into Franky would drop those arms,
   so Franky does not publish a second time. It requires the same
   `build_result` (exact HEAD, every check, the full suite, the self-review) and
   binds it with `Repo.VerifyEffortHead`, the check `IntegrateVerifiedBuild`
   uses, plus a check that the attested HEAD is on `checkpoint/<parent>`
   (`session.VerifyConflictResolution`). A missing, failed, partial, dirty,
   stale or unpublished result keeps the Conflict open with
   `build:verification-incomplete`, takes the one native retry, then the single
   hold record of decision 3. `finish` closes `resolved` only after that. A
   Conflict result cannot claim `behind-mainline`; it holds. The prompt asks the
   resolver to verify before it integrates and not to integrate on a failure.

## Not covered

A Review still approves on a clean exit with no zero-Critique evidence beyond its
pinned head (its Approval is bound to that head). It needs its own result
contract and is left for a separate decision. A Conflict's replace-CAS is still
published before Franky reads its result, so a failure reported after integrate
leaves a rewritten but unverified Checkpoint; the bead stays open and held so
that Checkpoint cannot land past an open member. HITL sessions (Signal, Survey,
Errand, Surgery, Discussion) carry no verification contract.

## Consequences

The result stays a worker attestation. The controller checks explicit statuses
and the Git revision, never the semantics of task-specific tests.
