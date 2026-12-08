# ADR 0472: An effort tip already on a checkpoint branch is integrated

Status: Accepted
Date: 2026-12-08
Amends: ADR 0394 (a-closed-effort-whose-tip-is-its-cut-ref…) §1 and §4.

Checkpoint amw-spd.5 (CLW-3875) sat with every child closed and no Review filed. Its closed Conflict amw-spd.5.2 left `effort/amw-spd.5.2` at e3dcb800, a commit `checkpoint/amw-spd.5` carries, while `refs/mugicrew/cut/amw-spd.5.2` stayed at the older cut. Tip != cut ref, so the branch read as held (`MembersDrainedOver`), the Checkpoint verdict was undrained, no Review was due, and the loop's reap (§5, tip == cut ref) never deleted it. No event is logged for an undrained verdict, so nothing showed it.

## Decision

1. **A tip reachable from a `checkpoint/` branch of the same repo is integrated**, whatever its cut ref says. Such a branch has no commit the container lacks. `BranchRefs` adds it to the Integrated set with one `for-each-ref --contains` per branch that is not already integrated by §1 of ADR 0394.
2. The loop's reap (ADR 0394 §5) then deletes it once its bead is closed and no worktree has it checked out.
3. A branch with a commit no checkpoint carries still holds the drain. A failed read leaves the branch held.

## Scope and cost (review of 3bc2710)

- **Own Checkpoint only.** The tip is checked only against `checkpoint/<a>` for each strict dotted-prefix ancestor `a` of the bead id that exists (amw-spd.5.2 checks checkpoint/amw-spd.5), with `git merge-base --is-ancestor`. A tip on another initiative's Checkpoint, or an id with no Checkpoint ancestor, keeps today's behaviour.
- **Cost.** One merge-base per held effort per existing ancestor Checkpoint, none for an effort without one. This is a bounded exception to Spec D1/D7's one-read rule and to ADR 0394 §4's no-per-branch-git-call stance.
- **Overrides ADR 0394 §4.** A branch with no cut ref whose tip is on its own Checkpoint now reads integrated. A failed read (any git failure other than "not an ancestor") reads held.
- **Not stable.** Reachability holds only while the Checkpoint keeps the commit. If the Checkpoint is later rewritten (rebase, replace), the branch reads held again; a reap that already ran is not undone.
