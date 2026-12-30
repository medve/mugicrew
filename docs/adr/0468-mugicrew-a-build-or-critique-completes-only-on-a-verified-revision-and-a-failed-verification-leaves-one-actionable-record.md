# ADR 0468: a Build, Critique or Conflict completes only on a verified revision, and a failed verification leaves one actionable record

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
evidence). The controller publishes that exact tree itself. Gaps remained.

1. A verified slice that adds nothing because a sibling already delivered the
   scope (observed on amw-5qi.16.2, 2026-12-08) was refused. The integrate step
   accepted an unchanged tree only when this bead's own `Build:` trailer was on
   the Checkpoint, which a no-op leaf never has.
2. Retry exhaustion paused the bead with a one-line `Not built:` comment and no
   attention event, and nothing marked the bead as verification-incomplete.
3. A Conflict closed `resolved` on any clean worker exit.

## Decision

1. **`no_change` claim.** A `verified` result may carry
   `"no_change":{"evidence":"<where the scope already lives>"}`. Franky accepts
   it only when all of these hold:
   - the evidence, read whole (up to its 1024 characters), names a closed sibling
     member of the same Checkpoint whose close delivered work and whose own
     trailer is on the Checkpoint, or a commit in `mainline..checkpoint/<parent>`
     that carries such a member's trailer (a member's delivery, never plain
     history or a hand commit). The Checkpoint's closed members and the trailers
     ahead of mainline are each read once and the evidence is matched against them
     in memory, so no number of other identifiers in it can refuse it
     (`session.VerifyNoChangeEvidence`);
   - the clean attested HEAD is the current effort HEAD and its tree equals the
     Checkpoint tip's tree (`IntegrateVerifiedNoChange`, re-proved in Git);
   - the container is neither held by a checkout nor landed, the same refusal a
     squash gets, checked under the land lock against the same tip.
   Nothing is committed. A refused claim takes the one native retry. Evidence
   that proves nothing has its own cause, `invalid-no-change-evidence`, and the
   retry text tells the worker to name the delivering commit or bead or drop the
   claim; a tree that differs from the tip, a stale HEAD or a moved tip is
   `ErrVerificationStale`, and the text tells it to re-sync onto the tip. A success writes a `No change: <evidence>` comment
   and `no_change=true` on `integrate.done`. A pinned Critique rewrite cannot use
   the claim, and its prompt does not offer it; if one sends it anyway, the result
   is invalid and takes the one native retry, as a Conflict's does. Without a claim, an unchanged tree
   still needs the bead's own trailer, so an unproven no-op is refused. Every
   check, the full suite and the self-review are still required on that HEAD, and
   the Checkpoint's Review still runs. Code-changing integrations still carry
   their `Build:` or `Critique:` trailer.
2. **Verification-incomplete label.** Every unverified outcome (a retry, a hold, an
   invalid result, a stale integration, a worker that closed its own Build) sets
   `build:verification-incomplete`. A close clears it: a verified integration, a
   Conflict resolved, or a valid verdict, sweep or withdrawal close seen by
   `FinishBuildTree`. A Critique closed `duplicate: <id>` counts as valid when
   <id> is another member of its Checkpoint, not itself a duplicate, and the
   effort has no commits or local edits (added 2026-12-30).
3. **One record and one event per hold.** `session.HoldBuild` pauses `not-built`,
   writes one comment that begins `Not built:` (so ADR 0104's readers still match)
   with Cause, Evidence, Attempted, Outcome, Blocker and Next trigger lines, and
   logs one `effort.paused` Warn carrying the same facts. It serves every hold
   Franky writes: exhausted retry, a reported human boundary, a failed
   publication, a worker-closed bead and a behind-mainline check that could not
   be read. The pause stops re-dispatch, so neither repeats per tick.
4. **Retry budget and the loop's failure count.** One native retry per bead,
   persisted as `build:verification-retry-used`. A provider limit, a manual or
   abandoned hold and a provider error return before the budget is read, so they
   consume none. The granted retry returns an error to dispatch, which would
   otherwise count toward ADR 0078's three-failure pause. Dispatch therefore
   marks it `Outcome.VerifyRetry` (open, unpaused, label newly added) and the loop
   neither counts nor resets on it. A hold is `Stranded`, so it adds no second
   `paused:failing` and no second event. For a Conflict, which the backstop
   settles, dispatch marks a pause Franky newly wrote `Stranded` too, and
   a Conflict deferred to the backstop (decision 5) `VerifyRetry` unless the
   backstop paused it.
5. **Conflict uses the same result.** A Conflict rewrites the Checkpoint and
   already publishes through the resolver's own `mugicrew integrate`, a
   replace-CAS whose exits (conflict, landed, off-pin re-pin, no cut point) the
   backstop settles. Moving that publication into Franky would drop those arms,
   so Franky does not publish a second time. It requires the same
   `build_result` and binds it with `Repo.VerifyEffortHead`, the check
   `IntegrateVerifiedBuild` uses, plus checks that the attested HEAD is on
   `checkpoint/<parent>` and that the bead's pinned Base is an ancestor of the
   Checkpoint tip, so a resolver that rebased onto nothing is not resolved
   (`session.VerifyConflictResolution`). A Conflict result cannot claim
   `no_change` or `behind-mainline`; the first is an invalid result and the second
   a hold. A missing, failed, partial, dirty, stale or unpublished result keeps
   the Conflict open with `build:verification-incomplete`, takes the one native
   retry, then the single hold record of decision 3. `finish` closes `resolved`
   only after that. The prompt asks the resolver to verify before it integrates
   and not to integrate on a failure.

   A resolver whose `mugicrew integrate` stopped at a refusal exit (held, landed,
   off-pin, no cut point, a rebase left in the tree) returns with its rewrite off
   the Checkpoint. That is not a failed verification, and the retry is not spent on
   it. If the result is not an explicit `retry` or `hold` and the effort HEAD is not
   contained in the Checkpoint tip, Franky leaves the Conflict open with
   `build:verification-incomplete`, records the deferral (`build:conflict-deferred`),
   writes a one-shot `build:conflict-unpublished` marker and returns an error.
   Dispatch clears any marker a previous run left before it spawns (and fails the
   run if it cannot), so only the run that wrote the marker can use it. It then
   consumes the marker and runs `session.BackstopUnverified`: every refusal arm
   behaves exactly as it did before this ADR (held pauses `integrate-conflict`,
   landed closes it carried, off-pin re-pins or closes it moot, no cut point
   pauses), and a close clears the incomplete and deferral labels. Only a clean
   integrate differs: the bead stays open, with the effort branch kept, for the
   verified result it still needs.

   The deferral path therefore integrates before Franky has a verified result: the
   backstop publishes a rewrite no one has verified. The open Conflict still
   blocks landing, and it closes only on a later verified result. The deferral is
   bounded: a Conflict gets one. Once it is spent, only the arms that leave the
   Conflict open and re-runnable with no state change are bounded: a clean
   integrate and a transient exit end in one `Not built:` record (reason
   `conflict-unpublished`) and one `effort.paused` event. Held, landed, off-pin
   and no-cut-point still run their arms, as before this ADR, because each
   changes the state the next run starts from (a pause, a close, a re-pin). An
   explicit `retry` or `hold` result, a failed worker, a manual hold and a
   provider limit skip the integrate, so only a resolver that stopped at a
   refusal reaches the backstop integrate.

   A Build and a Conflict differ on a dirty tree. A Build's dirty tree is held by
   `FinishBuildTree` as a retained checkout before its result is read, so it is
   a hold, not the granted retry. A Conflict has no such step, so its dirty tree
   fails `VerifyEffortHead` as `ErrVerificationStale` and takes the retry.

6. **The result is read from the end of the final message.** Franky takes the last
   JSON object that carries `build_result` and is followed by nothing but an
   optional closing code fence, so a ` ```json ` fence, prose before the object and
   a pretty-printed object all read. A schema error is reported by field: an
   unknown field names itself and the fields allowed in that object, and a missing
   or wrong field names which one, in the retry text the worker receives. The
   prompts state the exact required fields and ask for no code fence.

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
and the Git revision, never the semantics of task-specific tests. The
no-change evidence check proves the named place exists on the Checkpoint, not that
it implements the slice; independent Review still decides that.
