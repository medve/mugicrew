# ADR 0470: Every launch path takes the same atomic claim, and a stale execution applies no result

Status: Accepted

Amends: ADR 0423 (hand-run verbs are outside the serializer contract) §1, for the
one leg of `mugicrew reconcile` that launches a crewmate session. Builds on ADR 0052
(the claim is a status compare-and-swap), ADR 0154 (the per-effort flock) and ADR
0391 (orphaned claims).

Repair records amw-2gj (a manual reconcile and the loop launched the same Review) and
the CLW-2255 collision on amw-c8j.4.7, 2026-12-08.

## Context

Four paths launch a session on a bead: the loop's dispatch, the TUI's run-now
(`mugicrew run`), a HITL launch (TUI, `signal triage`, `checkup`) and a hand-run
`mugicrew reconcile`. The first three already claim first: `bd.Claim` is a status
compare-and-swap, and the loop and run-now also take the per-effort flock before it
(`dispatch.Claim`). The fourth claimed nothing (ADR 0423 §1).

On amw-c8j.4.7 a hand-run reconcile (session d511bccc, 15:50:07) left the bead
`open`. The loop's next tick read it as ready, claimed it (15:50:25) and launched
bc368b09 (15:50:50). bc368b09 ended with a "hold" result, so its own session tail
(`franky.holdBuild`, in the reconcile child) paused the bead `not-built`, and the
loop released the claim (15:51:54) while d511bccc was still running. d511bccc's own
finish was then refused ("Build is held by paused:not-built", 16:08:33): its work was
held by a pause the second session wrote.

Two gaps, not one:

1. **Admission.** A launch path that takes no claim is invisible to the others.
2. **Fencing.** Nothing tied a result to the claim that earned it. Every
   result-applying step (the backstop's pause, reopen and close, the publish, a failed
   effort's Draft delete, the claim release) acted on whatever the bead looked like
   when it ran.

## Decision

1. **Every claim carries an execution token.** `bd.Claim` stamps a fresh token in
   the bead's metadata (`mugicrew_claim`) in the same atomic `bd update` as the status
   compare-and-swap. Every launch path that claims therefore stamps without a call-site
   change, and a refused claim writes nothing, token included.
2. **A hand-run `mugicrew reconcile` that would launch a session takes the same
   claim** (`dispatch.ClaimForRun`: flock, then compare-and-swap) before it launches
   anything, and releases it when it ends. A bead already `in_progress`, or one another
   dispatcher holds, is refused with the owner and what to do (`mugicrew recover` when
   no live process reads the claim). Nothing is launched and no session is "joined".
   The seed legs (`--spec` on its own, `--initiative`, `--checkpoint`) and a reconcile
   run by an agent inside a claimed session (`CalledByAgent`) are unchanged, as are
   beads that are neither open nor in progress (closed, deferred), which the loop never
   dispatches. The hand-run puts its effort id in its environment, so its session's own
   `mugicrew` calls read as inside the claim.
3. **An execution is fenced, in the session and in its dispatcher.**
   - The session wrapper every provider session runs through (`sessionHarness`) knows
     the claim token its session runs under (the dispatcher's, handed to the reconcile
     child in `MUGICREW_CLAIM`; a hand-run's own). When the session ends it re-reads the
     bead; a different token means a newer execution took the bead over, so it records
     `session.superseded` at Warn and returns `ErrSuperseded`. `bd.RunSession`, the tail
     of every bead-anchored handler, then hands the handler that error and no result, so
     the handler's own result application (franky's `not-built` hold, the close, the
     Draft tie) never runs.
   - `dispatch.Dispatch` reads its claim's token once, when it starts, and compares it
     with the bead's before each step that applies a result: after the child returns and
     before the integrate backstop (its pauses, reopens, close and teardown), before the
     publish, and inside the claim release. A stale effort writes nothing, keeps its tree,
     branch and Drafts, releases no claim, records `effort.stale` at Warn (`phase`, own
     `token`, current `owner`, `status`, `assignee`) and reports `Outcome.Stale`. The
     loop counts no failure for it and `mugicrew run` exits 1 saying it was superseded.
4. **Missing proof is not staleness.** A bead with no token (a claim taken before this
   ADR), one that is not `in_progress` when the execution starts, and a failed read
   leave the execution unfenced, as before. Only a present, different token fences.
5. **Restart changes nothing.** An orphaned claim (ADR 0391) is still skipped by the
   pool and repaired only by `mugicrew recover`, which keeps its dirty-tree and Draft
   rules. Neither the loop nor a hand-run reconcile launches on it: the claim stays
   `in_progress`, so the hand-run is refused and told to recover. No effect is repeated
   when the earlier one is uncertain.

## Considered and rejected

- **The hand-run joins the running effort.** There is no seam to attach a second
  process to a session, and "join" would make the result's owner ambiguous.
- **A separate lock for hand-run launches.** A second primitive could disagree with the
  first; the flock and the compare-and-swap already decide every other path.
- **Fence by assignee or status.** Every effort runs as one bd actor, and a handler may
  legitimately release or close its own bead before the parent's tail runs, so neither
  identifies the execution.
- **Fence the agent's own `bd` calls inside the session.** The session is a model
  turning shell commands; mugicrew cannot intercept them. The fence covers what
  mugicrew applies on the session's behalf, which is where the 15:51:54 pause came
  from.
- **Fail closed when the token cannot be read.** A transient bd error would then drop a
  finished effort's result; the next step reads again.

## Consequences

- Hand-run `mugicrew reconcile <id>` on a held bead now fails loudly where it used to
  race. An operator who wants to repair a stranded claim runs `mugicrew recover` first.
- Each Dispatch adds one `bd show` at its start and two on its result path, and each
  provider session one `bd show` when it ends.
- A claim taken before this ADR is unfenced until its next claim.
- The tests that pin this: `dispatch/fence_test.go` (a race of hand-run and loop launches yields one provider
  session, a superseded session returns no result, a stale effort applies and releases
  nothing, an orphaned claim is not relaunched and keeps its work, an undisturbed effort
  is unchanged), `bd/claimtoken_test.go`, the claim-token row of the bd contract suite
  (also run against real bd) and `TestRunReconcileRefusesAHeldBead`.
