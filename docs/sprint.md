# Sprint operations

Enable polling only on the machine that owns the native loop. Add the following to the local Git common directory's `mugicrew/config.toml` and restart the loop.

```toml
[sprint]
project = "EX"
```

The loop uses the current logins of `acli` and `glab`. It reads unfinished issues assigned to the current user in open sprints, plus authored open MRs. It never posts to Jira or GitLab. Remove the section and restart to disable polling. A private `sprint-board.json` in the same directory retains the last snapshot and pending QA episodes across restarts.

- `mugicrew ps --board` shows each issue, blockers, open stages, observed age, next action and assessment outcome. Add `--json` for the snapshot and observation timestamp. `ps --stages` remains the live view, including work without a Jira association.
- `mugicrew stats --sprint --json --since 24h` groups retained events by explicit Jira lineage. The time window filters events, so a ticket may have older history, and closed or out-of-sprint tickets remain in the metrics. Missing queue metadata and incomplete token reporting are shown separately. Wait durations are per stage and can overlap. Grilling counts assessed records, not individual sentences. A resumed stage may subsequently close for any reason. Verify its successor and outcome before claiming recovery.
- `mugicrew stalls tests` and `mugicrew stalls incidents` show test and incident details. The existing journal also receives sweep events. No new database is required.

## Dispatch

The loop polls every five minutes. A failed Jira read discards the ranking. The ordering adapts Chris Green's [rankSprint](https://github.com/SoftwareAssassin2/harness/blob/b929051/src/control/rank.js) and propagates urgency across explicit Jira Blocks edges. See [license](harness-LICENSE). Native priority and eligibility remain authoritative. Among peers the order uses inherited Jira priority, return history, bugs, dependencies, stage progress and ticket number. Held or blocked tickets receive no boost. Manual ranking in the native graph is preserved.

Only idle, unassigned stages with no open dependency or manual hold qualify for advisory diagnosis. Each pass may use one free slot for an independent read-only Grilling or Checkup session, using its configured profile. The result is an internal Beads comment. Read its sources before relying on it. Unsupported or incomplete advice leaves the decision open. Existing deterministic recovery paths still own retries, provider waits and resumptions.

An observed In Testing to In Progress transition with new attributed feedback stays pending while work exists. The loop leaves a deduplicated internal note and can file a verification Signal under an idle open Initiative. A history match at startup is informational. Confirm authorship, changed evidence, the actual failure and deployment before handing off again. This workflow does not automate human acceptance.

## Verification

New Chart-authored Specs require a plain line such as `Acceptance IDs: AC1 AC2`. Map each ID to its source, cheapest credible check and evidence location. A single check or browser walkthrough can cover multiple criteria. Record affected Figma states, screenshots, documentation and both sides of service contracts as applicable.

Only an intermediate Build with an open hard-dependent Build in the same Checkpoint and a Spec manifest may declare `full_suite.status` as `deferred`. Mandatory per-change checks remain mandatory. Parallel siblings, final Builds and conflicts cannot defer. A passing local suite must cover the integrated Git tree before a protected review can pass. Changes to that tree invalidate the receipt. Review verifies scope and environment and records one reference per criterion at the pinned commit. A missing result goes back as a Critique. Approval stays unified. CI-only and deployed checks remain separate requirements.
