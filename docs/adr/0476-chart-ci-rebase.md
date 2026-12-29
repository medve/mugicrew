# ADR 0476: recover a stale Chart once after a failed pipeline

Amend ADRs 0188 §§2,5, 0401 §4, 0262 and 0474 for opted-in Chart Landings.
A merged-results job can scan the history since the MR diff base, including
target commits unrelated to the Chart. Retrying the same job preserves that
range. A green default branch alone neither proves the cause nor clears MR CI.

After the normal retry and runner classification, Jinbe may request one
pinned Nami rebase per MR under the Landing claim and shared land lock. Require routine and
auto_rebase, Survey coverage, priority and scope, no holds, the same MR
source as the Landing pin, a divergent history and successful CI on the
fetched target commit. Skip drafts, armed MRs and trains. After checking target
CI, recheck the policy, holds, blockers and active Forge Reviews before filing
a new request. Keep the request
on the Chart so a restart or moving target cannot renew the allowance.
Reuse the normal Chart review and landing cycle. A read error retries the
read. Missing evidence or another failure retains the diagnostic hold.

The worker CLI, Brook closure, manual pauses and merge permissions stay unchanged.
