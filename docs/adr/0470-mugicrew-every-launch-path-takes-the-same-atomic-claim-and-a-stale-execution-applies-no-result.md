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
   change, and a refused claim writes nothing, token included. The token is a letter
   followed by 16 hex digits (`c` + 8 random bytes): bd 1.3.4 stores a metadata value that
   reads as a number as a JSON number, so an all-digit token would have come back as a
   number and the fence would have failed open. `bd.ClaimTokenOf` also accepts a number,
   and the bd contract suite pins an all-digit value against real bd.
2. **A hand-run `mugicrew reconcile` that would launch a session takes the same
   claim** (`dispatch.ClaimForRun`: flock, then compare-and-swap) before it launches
   anything, and releases it when it ends. The claim is taken after the verb has checked
   that the bead's kind has an owner, so a refused verb leaves nothing claimed. A bead
   already `in_progress`, or one another dispatcher holds, is refused with the owner and
   what to do (`mugicrew recover` when no live process reads the claim). Nothing is
   launched and no session is "joined". A failure other than a refused claim (the graph
   cannot be read, bd fails) is reported as that error, not as a refusal. `runReconcile`
   resolves the graph first (`inheritGraph`), as every other verb does, so a hand-run
   outside a workspace directory reads the same graph the loop does.
   - `--spec` is a seed leg and the claim comes first: it is taken after the signal-kind
     check and before the body is read or anything is seeded, then held through the crewmate
     launch that follows. `--initiative` and `--checkpoint` seed and launch nothing, so they
     take no claim. Beads that are neither open nor in progress (closed, deferred) take none,
     as the loop never dispatches them.
   - **Inside a claim.** A launcher that holds a claim exports it to the agent it starts:
     `MUGICREW_CLAIM=<token>` (`runInteractive` for `mugicrew signal triage`, `hitl-run`'s env
     handoff for every TUI, checkup, withdraw and progression launch through
     `session.Start`/`Resume`, and the dispatcher's reconcile child). `ClaimForRun` passes an
     `in_progress` bead whose current token equals `MUGICREW_CLAIM`: it is the agent
     reconciling inside the claim that launched it, so it claims nothing and its session ends
     fenced on that token. A token for another bead never matches, and a launcher's own
     inherited token is not forwarded (`launcherOnlyEnv`), so a nested call for a different
     bead is a held bead like any other. A reconcile run by an agent whose session carries no
     token at all (a claim taken before this ADR) keeps the earlier blanket exemption
     (`CalledByAgent`). A hand-run also exports its effort id and its own token, so its
     session's `mugicrew` calls read as inside the claim.
   - **Interrupt.** A hand-run installs a SIGINT, SIGTERM and SIGHUP handler, so Ctrl-C or
     a plain `kill` does not strand an `in_progress` bead for `mugicrew recover`. The session
     the hand-run launched lives for the whole run in its own process group (ADR 0050), so the
     signal never reaches it, and releasing the claim under it would let a second launch start
     beside it. Each backend therefore reports the pid of the session it starts
     (`contract.Invocation.OnStart`; the session leads its own group), and `sessionHarness`
     registers that group for the run and drops it when the backend returns. On a signal the
     handler marks the process as stopping, which refuses any further launch (a session that
     starts in that window is terminated at once), SIGTERMs only the registered groups and
     waits `StopGrace` (2s) for those groups to end. It does not scan the process table and
     does not signal anything else: the bd, git and Forge calls the hand-run has in flight
     keep their own groups so that they survive Ctrl-C (ADR 0050), and another execution's
     processes are not its to stop. Only then does it release the claim, bounded by
     `ReleaseTimeout` (15s, separate from `AbandonTimeout`: a release is a bd read and a write, and
     under load each call alone can take seconds), and exit 128+signal. A session that survives
     SIGTERM keeps the claim in place and the handler records `claim.kept`; the claim is then
     read live only as far as the process table can attribute the survivor to the bead: a
     claude session carries `--name <bead>` in its argv and a worktree-route session has its
     tree as cwd (ADR 0391), but a codex session on a repo-root route has neither, so
     `mugicrew recover` may read that claim as an orphan while the session still runs. The
     handler stops listening after the first signal, so a second one takes its default action.
     SIGHUP is not registered when the caller ignored it (`nohup`): registering would
     re-enable it. SIGKILL and a power loss cannot be handled, and still leave an orphan
     (ADR 0391).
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
     A stale effort on a worktree route also detaches its registered tree (`git checkout
     --detach`): the branch and its commits stay, but the branch is free, so the newer
     execution's next cut is not blocked by a tree that still holds it. A tree that cannot be
     detached is kept and `effort.stale_tree_kept` says so.
   - **HITL launches** are fenced the same way. `hitl-run` reads its token from the env
     handoff; at a clean exit a different token on the bead records `session.superseded`,
     publishes no Draft, settles nothing and exits failed, so the pane and Drafts stay for a
     human. `mugicrew signal triage` does the same before its own publish and unclaim.
     `settleTriage` leaves a bead whose token has changed alone.
   - A newer execution that has already **closed** the bead is still a superseded session:
     `bd.RunSession` returns `ErrSuperseded` rather than reading the closed bead as the
     session's own finish, and franky's Draft tie does not swallow it.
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
- ADR 0052's status compare-and-swap is unchanged; this ADR adds the token it stamps.
- The tests that pin this: `dispatch/fence_test.go` (a race of hand-run and loop launches yields one provider
  session, a superseded session returns no result, a stale effort applies and releases
  nothing, an orphaned claim is not relaunched and keeps its work, an undisturbed effort
  is unchanged), `bd/claimtoken_test.go`, the claim-token row of the bd contract suite
  (also run against real bd, including an all-digit value), `TestRunReconcileRefusesAHeldBead`,
  `TestRunReconcileInheritsTheGraph`, the triage rig tests in `signal_triage_claim_test.go`,
  `session/claimfence_test.go` (the HITL takeover and the token handoff), and the stale cases
  in `loop/loop_test.go` and `run_verb_test.go`.
