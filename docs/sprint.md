# Sprint operations

Enable polling only on the machine that owns the native loop. Add the following to the local Git common directory's `mugicrew/config.toml` and restart the loop.

```toml
[sprint]
project = "EX"
```

The loop uses the current logins of `acli` and `glab`. It reads the user's unfinished issues in open sprints and their authored open MRs. A paginated search identifies other open sprint issues with Blocks links, including unassigned issues. The loop reads link details only for issues reachable downstream from the user's work. These extra issues are graph inputs only. They cannot receive work, QA routing or assessment. By default it never posts to Jira or GitLab. Remove the section and restart to disable polling. A private `sprint-board.json` in the same directory retains the last snapshot and pending QA episodes across restarts.

- `mugicrew ps --board` shows each issue, blockers, open stages, observed age, next action and assessment outcome. Add `--json` for the snapshot and observation timestamp. `ps --stages` remains the live view, including work without a Jira association.
- `mugicrew stats --sprint --json --since 24h` groups retained events by explicit Jira lineage. The time window filters events, so a ticket may have older history, and closed or out-of-sprint tickets remain in the metrics. Missing queue metadata and incomplete token reporting are shown separately. Wait durations are per stage and can overlap. Grilling counts assessed records, not individual sentences. A resumed stage may subsequently close for any reason. Verify its successor and outcome before claiming recovery.
- `mugicrew stalls tests` and `mugicrew stalls incidents` show test and incident details. The existing journal also receives sweep events. No new database is required.

## Dispatch

The loop polls every five minutes. The ordering adapts Chris Green's [rankSprint](https://github.com/SoftwareAssassin2/harness/blob/b929051/src/control/rank.js). See [license](harness-LICENSE). The board shows the number of distinct downstream tickets under BLOCKS and the longest path in edges under DEPTH. A shared descendant counts once. A reachable cycle displays as `cycle`. PRIORITY shows an arrow when a more urgent dependent raises the effective Jira priority.

BOOST is a temporary dispatch priority. An unblocked ticket outside On Hold that blocks one issue receives P2. It receives P1 if its effective Jira priority is High or higher or it blocks at least two distinct issues, directly or transitively. Native priority wins whenever it is more urgent. No promotion changes a stored priority, bypasses eligibility or lifts a hold. AFK work and policy sessions share the same ordering. Within a priority, inherited urgency, QA returns, bugs, depth, downstream count and progress break ties. A failed link read or a snapshot older than ten minutes disables sprint ordering.

The board flags an assigned In Progress ticket with `IDLE no-stage` or `IDLE no-active-stage` when it has no active stage or confirmed wait. A Jira blocker, an explicit hold, a resource wait, a pending decision, a known external prerequisite or an unambiguous MR waiting for CI or approval can explain a wait. Missing MR data suppresses the alert. A new idle reason is recorded as `sprint.idle`. By default the alert starts no session and files no work.

Only idle, unassigned stages with no open dependency or manual hold qualify for advisory diagnosis. Each pass may use one free slot for an independent read-only Grilling or Checkup session, using its configured profile. The result is an internal Beads comment. Read its sources before relying on it. Unsupported or incomplete advice leaves the decision open. Existing deterministic recovery paths still own retries, provider waits and resumptions.

An observed In Testing to In Progress transition with new attributed feedback stays pending while work exists. The loop leaves a deduplicated internal note and can file a verification Signal under an idle open Initiative. A history match at startup is informational. The board compares complete Jira comment pages only. Partial reads keep the episode pending and preserve a known baseline during testing. Older snapshots lack a verified baseline. Confirm authorship, changed evidence, the actual failure and deployment before handing off again. This workflow does not automate human acceptance.

`mugicrew stats --checkpoints --json --since 12h` counts reviews and approval rework by close time, alongside operational events in the same window. First review means the earliest created review among those closed in the window. Checkpoint status is current.

Sprint and Checkpoint stats report dispatch failures in `failed_efforts` and CLI session failures in `failed`. `failed_effort_cost_usd` sums known prices from both successful and failed sessions within those failed efforts. Attribution requires the same bead and effort ID on retained events in the reporting window. `failed_efforts_incomplete_cost` counts efforts with incomplete history or pricing, including starts outside the window.

## Optional idle recovery

Set `recovery` in the private local `[sprint]` section to an argument array for the workspace's trusted delivery command, including its nonblocking lock. Omit the option to keep observation only. The loop appends the issue key, exact Jira updated timestamp and ownership mode (`ordinary` or `native`). It checks one issue per poll in the background after two complete observations of the same idle state. Unchecked issues go first in sprint order.

Only the established delivery owner may move a reviewed ordinary issue to In Testing. It must confirm the assignee, open sprint, exact In Progress revision, all reviewed merges, child evidence and any pending write. It prints one decision. Only `unenrolled` permits local recovery. Missing or ambiguous data never counts as permission. Source failures have one retry.

A stopped Build can return to normal dispatch once after a changed checkpoint, subject to the usual eligibility checks. Exhausted verification retries stay held. Other unexplained stops get one read-only Checkup through the configured profile. A finding of unfinished work or missing delivery review can file a verification Signal only if no stage exists and another delivery check still finds no enrollment. Existing claims, manual holds, approvals, confirmed waits and other owners remain intact. The board records the result under `Recovery` in JSON and alongside IDLE in text. Check `ps --stages` for actual dispatch.

## Verification

New Chart-authored Specs require a plain line such as `Acceptance IDs: AC1 AC2`. Map each ID to its source, cheapest credible check and evidence location. A single check or browser walkthrough can cover multiple criteria. Record affected Figma states, screenshots, documentation and both sides of service contracts as applicable.

Only an intermediate Build with an open hard-dependent Build in the same Checkpoint and a Spec manifest may declare `full_suite.status` as `deferred`. Mandatory per-change checks remain mandatory. Parallel siblings, final Builds and conflicts cannot defer. A passing local suite must cover the integrated Git tree before a protected review can pass. Changes to that tree invalidate the receipt. Review verifies scope and environment and records one reference per criterion at the pinned commit. A missing result goes back as a Critique. Approval stays unified. CI-only and deployed checks remain separate requirements.

## Changes and requests

The sprint poll compares descriptions (including inline acceptance criteria),
links, parents, assignees, statuses and comment revisions. It stores fingerprints
and comment references without message bodies. The first poll includes comments
from the last day. Later polls keep each observed edit pending until acknowledged.
The mention flag comes from Jira's structured user mention. Review every changed
comment for requests, including untagged questions. Check a reported coverage gap
before concluding there were no changes.

Open initiatives with Jira references and an optional local checklist extend
read-only observation beyond the assigned sprint. Set `followups` under
`[sprint]` to the path of a Markdown file with unchecked `- [ ] EX-123` rows.
These additional reads never admit tickets to dispatch or QA. Only assigned
sprint tickets get automatic owner notes. A unique initiative
for the ticket or Jira parent gets a reference to the change. Holds stay in place.
Ambiguous owners and missing owners require inspection on `ps --board`.

After confirming the outcome, run `mugicrew ack-change <id> <reference>`.
For a new or edited comment, first show the user the link, author, impact
and next action. Keep the revision pending until the user explicitly confirms
handling it. Use `chat:confirmed:<reply-reference>` for that reply. A later
edit requires fresh confirmation. Owner notification and ordinary work proceed
independently unless a conflict or decision blocks that specific step.
For other changes use a reference such as `bead:ex-123.4`, `jira:12345`, `chat:12345`,
`ci:12345`, `mr:repo/123` or `review:12345`. The next complete poll
records the receipt and clears just that revision. A receipt records the
reviewer's confirmation. It does not verify the referenced system.

The board also flags open MR Watches without a confirmed MR read for 15
minutes. Check both the Landing and the Watch before acting. A successful
read confirms contact with the forge, not a successful pipeline.

Each poll also searches recently updated project issues assigned to the
viewer or containing a potential mention. The window covers at least a day
and extends to the previous snapshot after a polling pause. On other people's
issues outside existing follow-ups, only a Jira mention of the viewer or
literal @ followed by their full display name creates a notification.
Search depends on Jira indexing and visibility. This search covers comments. Mentions in descriptions,
nicknames, email addresses and plain names split across rich-text nodes
are outside its coverage.
The viewer needs at least one visible assignment in the project to resolve
their identity. An incomplete lookup appears as a Jira comment inbox gap.
Inbox discoveries do not enter sprint ranking, dispatch or QA.
A jira-comment acknowledgment row alone does not subscribe the viewer to
all future replies on someone else's issue. Keep a separate open follow-up
when waiting for a reply that may omit a mention.
