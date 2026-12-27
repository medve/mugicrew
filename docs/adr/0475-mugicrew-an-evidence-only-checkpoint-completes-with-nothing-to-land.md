# ADR 0475: an evidence-only Checkpoint completes with nothing to land

Status: Accepted
Date: 2026-12-25
Amends: ADR 0468 (a-build-or-critique-completes-only-on-a-verified-revision…) decision 1,
and extends ADR 0316 (a-task-only-spec-closes-its-empty-checkpoint-as-nothing-to-land).

## Context

Some slices are approved to prove behavior, not to change it. ADR 0468 accepts a
`no_change` claim only when a delivering sibling's trailer is ahead of mainline. A
sole evidence Build has no sibling, so a fully passed result could never complete. The
retry text pushed the worker toward an empty commit or a false citation.

Accepting the Build alone would only move the problem. After Review and Approval the
Checkpoint would get a Landing: an empty squash commit under `local`, or a Merge
Request with no diff under `gitlab`, opened already at the Approval.

## Decision

1. **The slice declares it.** The line `Deliverable: evidence only`, alone on a line
   of the Build's body, says no repository change is wanted. Slicing writes it, or
   Review on an evidence-only Critique. Franky honors it only if it was there when
   the run started and is still there when the result is read.
2. **Franky accepts the claim without a sibling** when the slice declares it, the
   Checkpoint tip is already on mainline, no sibling claims code, and every entry in
   `checks` is `passed` (`not-applicable` proves nothing here). All other gates of ADR
   0468 stay: the build check, coverage and self-review, the clean exact HEAD, the tree
   equal to the tip, and the held, landed, paused and blocked refusals. It records the
   accepted tip as `evidence_only` metadata. With code on the Checkpoint the sibling
   rule applies unchanged. An undeclared, unclaimed or failed no-op is still refused.
3. **Review and Approval are unchanged gates.** Review judges the recorded evidence.
   Under `gitlab` Luffy opens no Merge Request. With auto-approve on, the Approval
   closes approved after its packet check. With it off there is nothing to un-draft, so
   the Approval goes to a human as a recorded decision and their session closes it.
4. **Jinbe closes the Checkpoint** `nothing to land: evidence only at <pin>` where he
   would spawn the Landing, after the same Approval-at-head, drain and blocker checks,
   and not while it or an ancestor is paused. The merged branch is deleted.

`contexts.EvidenceOnly` is the one test Luffy and Jinbe share: an accepted member, no
closed Build claiming code, and the reviewed pin on mainline. An empty Checkpoint
without accepted evidence is never evidence-only.

## Consequences

- A Build sliced before this ADR has no declaration. Someone with authority over the
  slice must add the line before its next run; the worker reports a hold instead.
- A worker could edit its own body in one run and use it in the next. That is as
  visible as any body edit, and Review and Approval still judge the result.
