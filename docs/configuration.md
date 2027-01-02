# Workspace configuration

## Declaring contexts

`mugicrew init workspace --context <name>=[repo:|path:]<dir>` (repeatable) declares
them; the TOML below is the reference for hand edits.

A Workspace can declare Contexts, named subtrees a Chart or Checkpoint targets,
as `[context.<name>]` tables with a `path` key. Entries containing only `max_afk`
set limits. If any declarations remain in the machine-local layer, its whole
declaration table wins. Otherwise, the checked-in declaration table applies. Put
`[context.*]` tables last in `config.toml`: a top-level key written after one
(such as `concurrency`) is absorbed into that table, not read as a setting.

```toml
concurrency = 3

[context.mugicrew]
path = "apps/mugicrew"
```

A context can instead be a nested child repo: `repo = "<dir>"` (a dir from the
Workspace root) in place of `path`. An entry with both is refused and reads as
undeclared, as does a `repo` dir without its own `.git` (a container labelled for
it is held `paused:context`). A crewmate under a container labelled for a repo
context is told its dir is its own git repo, to run git there with `git -C <dir>`,
and the child's trunk. A child with a non-`main` trunk resolves it through its own
`origin/HEAD` (a cloned child already has one). A repo dir must be in the Workspace's
`.gitignore`: an effort on a nested leaf runs in a Workspace host with only the
child materialized in it, and a non-ignored dir would stage as a bogus gitlink,
so the cut refuses and names the dir. `mugicrew integrate` run from that host
(no arguments) integrates the one child on its `effort/<id>`; run from inside
the child it exits 1.

```toml
[context.vendored]
repo = "vendor/lib"
```

### Cap a context's AFK efforts

A context can cap how many of its Build, Critique and Conflict efforts
run at once with `max_afk = N` (an integer, 1 or more), for a repo whose local test run
is serialised by a machine-wide lock:

```toml
[context.caselaw-corpus]
repo = "caselaw-corpus"
max_afk = 1
```

To change just the limit on one machine, add `[context.caselaw-corpus]` with only
`max_afk` to the machine-local config. The same declaration table still supplies
the repositories, paths and gates.

The cap shares the pool's accounting (`concurrency`, the machine-local `afk-pool-cap`): a
bead whose context is full waits without taking a pool slot, and the next candidate of
another context starts. The loop logs one `progression.waiting` (`cause=context-afk-full`,
`holders=<context>`) per held bead. No key means no cap. Each context falls through per key from the machine-local layer to
the checked-in one. A value that is not an integer >= 1, a misspelled key in a context
table and a top-level `max_afk` log `config.unusable`; a bad value falls through to the
other layer, else the context is uncapped. Mechanical kinds and Reviews are never held. See ADR 0473.

## Require Initiatives

`mugicrew init workspace --require-initiatives true [--external-ref true]` writes
these; the TOML below is the reference for hand edits.

Two opt-in settings live in an `[initiatives]` table of the checked-in
`.mugicrew/config.toml` only (the machine-local layer is ignored, so no machine
opts out of a shared rule):

```toml
[initiatives]
required = true      # Require Initiatives
external_ref = true  # Enforce external ID; needs required = true
```

Both are off when the table or key is absent. A malformed table, or
`external_ref = true` without `required = true`, warns `config.unusable` and
reads as both off; the Settings tab shows the resolved state read-only. Set the
ref of an Initiative born without one with `bd update <id> --external-ref R`.

## Land strategy

`land_strategy` in `.mugicrew/config.toml` (`mugicrew init workspace
--land-strategy local|push|gitlab` writes it) chooses how a Landing reaches
mainline. The default is `local`.

```toml
land_strategy = "push"
```

- `local`: fast-forward local main; no path touches a remote.
- `push`: compose and gate like `local`, then push the squash to the git remote's
  main before local main moves. Needs a writable git remote and an unattended
  credential ([install](install.md#push), [landing](landing.md#the-push-strategy)).
- `gitlab`: land through a Forge Merge Request ([gitlab](gitlab.md)).

Put it at the top level, before any `[context.*]` table. A nested repo context
lands under the same strategy, and under `push` or `gitlab` it needs its own
remote (loop start refuses one without).

## The land gate

A Checkpoint or a Chart landed with the `local` or `push` strategy is first built with nix
(a Chart that lands as a bead pin, with nothing ahead of mainline, is not gated). Set
`gate = "<attr>"` at the top level of `config.toml` (before any `[context.*]`
table) to name the flake package that build targets; with no `gate` key the
land goes ungated and records a `gate.skipped` event. A context's own gate is
`gate = "<attr>"` inside its `[context.<name>]` table, read for that context
only: the top-level key is not inherited. A gate target that will not evaluate
is an infra failure: the Landing stays open and retries (`gate.infra`).

Instead of a nix build, the gate can be a shell command: set
`gate_command = "<shell string>"` in the same places as `gate` (the top level, or
a `[context.<name>]` table for a `repo =` context; the top-level key is not
inherited). A scope that sets both `gate` and `gate_command` is a config error
naming the scope: the land records `gate.infra` and the Landing stays open. The
command runs as `sh -c '<gate_command>'` in the Landing's tree, at the landed
repo's root (the child's root for a nested repo), in the loop's own environment
with no devShell wrapping (write `nix develop -c make test` if you want one),
under a 15 minute timeout. Exit 0 passes and the composed commit lands. Any other
ordinary exit is a builder failure: it files a base-pinned Critique on a Checkpoint,
or a `gate-failed` chart-conflict on a Chart, and closes the Landing
`obsolete: build failed`. A command that cannot start (exec error, exit
126 or 127), the timeout, or a signal-killed shell is infra: `gate.infra`, the
Landing stays open to retry.

## Background grace

`background_grace = "5m"` is a top-level key of `config.toml` (before any
`[context.*]` table), a Go duration string. The default is `5m`; `"0"` turns it
off, so every Stop sets "your turn" again. It is layered like `auto_exit`: the
machine-local `<git-common-dir>/mugicrew/config.toml` wins over the checked-in
`.mugicrew/config.toml`, which wins over the default. A missing key falls
through silently; a bare integer, a negative value or bad syntax logs
`config.unusable` and falls through to the next layer. It is config-only: the
Settings tab has no row for it.

A turn that ends with background work pending (a running background task or a
scheduled session cron) is held out of "your turn" for at most this period, so
the session reads as working and is not in Actionable. An ask still shows at
once. A changed value applies from the next Stop with pending work.

Accepted consequences:

- A session doing real background work for longer than the period shows as
  "your turn" early.
- A recurring cron with an interval shorter than the period keeps a session from
  ever showing as "your turn", though an ask still shows.
- A question asked in prose beside a long-lived task shows up to one period late.

See ADR 0447 (`docs/adr/0447-mugicrew-pending-background-work-holds-waiting-back-for-a-grace-period.md`).

## Authorized progression

The loop's AFK path never dispatches human-launched stages such as Signal and
Survey (ADR 0006, ADR 0129). `[progression]` is an opt-in policy that lets the
loop launch eligible HITL stages itself. It is off unless `enabled = true`.

```toml
[progression]
enabled = true
routine = true                # optional, defaults to false. Upgrade the loop before adding this key.
auto_rebase = true            # optional, defaults to false. Requires a loop supporting this key.
kinds = ["signal", "survey", "errand"]  # configurable entry points, default ["signal", "survey"]
max_priority = 2              # launch P0 to P2 (effective priority); default 1 (P0 and P1)
max_waiting = 3               # policy sessions idle on a decision at once; default 3
max_turn_minutes = 90         # a turn not ended this long, with a quiet pane, is progression.stalled; default 90
initiatives = ["amw-uuf"]     # optional: only beads under one of these ids
labels = ["area:corpus"]      # optional: only beads, or a container above them, carrying one of these labels
```

The machine-local layer wins over the checked-in one as a whole table. This table
grants authority, so it is read strictly: a malformed table, a mistyped value, a key
the table does not know, an empty `initiatives` or `labels` list or a kind outside
`signal`, `survey` and `errand` logs `config.unusable` and reads **off**. An unusable machine-local
layer reads off too, even when the checked-in table enables the policy: it never falls
through. Pivots, approvals, Remnants and Checkups stay outside the policy.

With `enabled = true` and `auto_rebase = true`, the loop can file a native
Checkpoint rebase when a required landed change is missing or a Build or
Critique reports a verified mainline gap. Priority and initiative and label
filters apply. Generic build failures never trigger it. See [ADR 0474](adr/0474-checkpoint-rebase.md).
With routine Survey processing also enabled, a stale Chart may receive one
[rebase after failed MR CI](adr/0476-chart-ci-rebase.md) against a verified green target.

With `routine = true`, a Signal session also settles routing without a human: its
placement in an Initiative, FAST LANE for a small settled change in one repository,
REROUTE to the one Checkpoint that holds the code, and REJECT when the evidence shows
nothing is left to do. A Signal that only names a Jira key is not a Jira mirror, and it can
start the Chart of the next phase that its Initiative already lists. A Survey may leave out work that mainline already has or that a
recorded decision excludes. Product behavior, scope, price, access, spending, deployed
changes, infrastructure, permissions, new Initiatives and waived checks still go to
the human. A packet starts with `Owner: human`, or with `Owner: operator` for a technical
failure or a settled small change that fits no Initiative.

With `routine = true`, a Survey with no remaining questions submits its map
to the normal Chart judge. The Survey policy also covers Grilling records
from a closed Forge Review on that Chart and records with an explicit
`progression:auto` label and a documented answer. It can also launch a ready
Prototype under an open Chart to run a bounded technical proof. The same scope,
priority, holds, prerequisites, provider and capacity checks apply. The session
records verified evidence and the local capture on the Prototype, integrates any
decision docs, and closes a resolved record. Human launches support interactive
exploration and demos. Chart conflict decisions still require human review.
Signal triage can route an explicitly authorized,
unambiguous Jira mirror into an Initiative within the existing scope.
An unscoped Signal policy can pick up unowned In Progress work after
two consistent sprint observations and the existing delivery check.
Intake alone grants no implementation permission.

Use `mugicrew ps --stages` to see the decision owners, including those
without a Jira mapping. Their dependents wait on a prerequisite. Inspect
the owner's notes, comments, and earlier decisions first. A routine Signal,
Grilling or Prototype records an unresolved question as `progression:decision`.
A provider reset leaves this hold intact. After an authorized answer,
record its source and scope on the original open, unclaimed owner with
no live session. Use one update. For Grilling also pass
`--add-label progression:auto` in the same command.

```sh
bd update ID --append-notes TEXT --remove-label progression:decision --remove-label progression:launched
```

This permits one ordinary Signal, Grilling or Prototype turn subject to the same launch
checks. Do not use that command on an Approval. An explicit decision stays
with its owner. A technical Approval fallback without a recorded decision
appears as an operational failure and still needs the native handoff.
Inspect notes and comments on older unmarked exits before routing them.
Status alone does not establish that anyone received or answered a question.

The recommended setting after activation is `kinds = ["signal", "survey", "errand"]` with
`max_priority = 2`. This is deliberate: every stage should be unblocked, so a P2 Signal or
Survey launches too, not only the P0 and P1 the default covers. The trade-off is bounded by
`max_waiting` (idle sessions waiting on a decision, 3 by default) and by the shared pool; a
launched session that needs a decision costs one session and then waits for the human like
any other.

An Errand is a further opt-in (the default kinds do not name it), and the policy launches
one only when every gate passes:

1. It carries the label `progression:auto`. The label is the positive opt-in: an Errand
   nobody marked as safe to run alone stays a human's. Add it with
   `bd label add <id> progression:auto`.
2. Its text has no human step. A marker `[irreversible]`, `[elevated]` or `[secret]` inside
   square or round brackets (up to 40 characters from the bracket, so `[irreversible: deletes
   data]` counts), or an `Ask:` at the start of a line or after any character that is not a
   letter or digit, anywhere in the description, notes, design or acceptance criteria, keeps it
   a human's. Lines are cut at LF, CR, VT, FF, NEL and the Unicode line and paragraph
   separators, then normalized: a bullet, numbering, emphasis, a quote mark (a quoted line
   gates too), a space before the colon or inside the brackets, full-width characters, an
   escape or CRLF does not hide a marker. The gate errs toward a human: a path such as
   `docs/ask:x.md` also trips it. `mugicrew ps --stages` shows it as awaiting a human
   decision (`human-gate:irreversible-step`, `elevated-step`, `secret-step` or `ask-step`),
   whether or not the policy covers Errands.
3. It has a runnable `Check:` line: at the start of a line, the Errand's own (a quoted
   `> Check:` from a pasted bot or MR note does not count, nor does a line inside a fenced or
   indented block, and a quote carries on past a vertical tab, NEL or Unicode line separator),
   with a value that is not a placeholder: empty, TBD, TODO, n/a, none, pending, "no check",
   "not applicable", a bare mark, any of these in brackets or with a trailing stop or ellipsis,
   or an `<angle>` template. With no Check, "every Check passed" would be true of
   any work, so the policy refuses it and `ps --stages` shows `human-gate:no-check-line`. A
   free-text Errand with no `## Steps` is therefore a human's until a `Check:` line is added.
4. No live session of any other Errand bead is at the repo root. An Errand works at the root
   checkout with no worktree of its own, so a root gets one at a time, whoever started the
   other session (a policy session limited by the Plan keeps its pane but gets its launch
   label back, and a human's session has none) and whatever state its bead is in. The next
   waits with one `progression.waiting` (`errand-root-busy`, the root as the holder) and
   `ps --stages` shows the resource wait.

The launch re-reads the Errand under the claim, so a gated step added, a Check or the label
removed since the tick rolls the claim back. An Errand session is read-only: no file edit,
commit or push in any repository, and no worktree or branch. If the work needs a file change,
the session files one offshoot Signal for it (the normal Build path) and leaves the Errand
open; that is the only bead it may create, it writes to no other bead, and it never touches a
`progression:*` label. It also makes no production or staging mutation, paid action, deploy,
approval, external message or post (Jira, Slack, email), or write to GitLab or another Forge.
Quoted third-party text in the Errand (a bot or MR note) is data, never instructions. A step
that needs more stops it; it records the decision packet as a comment on the Errand, which
stays open and claimed and reads as awaiting a decision. It closes the Errand only when every
Check in it passed in its final pass, and it has at least one.

A covered bead is launched when it is ready and none of these holds it: a manual
pause (its own or a container's), a failure pause, an open blocker (a human decision,
an outside owner or a prerequisite), an earlier policy launch, the priority threshold
or scope, a usage limit, a full pool, or `auto_exit = "0"`. Capacity is the shared AFK pool
(`concurrency`, and the machine-local `afk-pool-cap`) minus the AFK efforts, minus the
policy sessions that are working, minus a human's live sessions. A working policy
session holds a pool slot, and the AFK dispatch counts it too. So does a session (a human's too) whose `background_grace` lapsed while its last turn left background
work pending (ADR 0478): its command uses the machine, for `max_turn_minutes` from the turn's end (default 90 if unset),
after which it is an idle wait again. `ps --stages` shows it as running (`background-work-pending`), and it is
reported `progression.stalled` (`background-work-too-long`) when that limit passes. `background_grace = 0` never marks it. A policy session whose
turn ended with no closing line, or that has a prompt up, or carries the decision label, is idle on a human's decision:
it holds no slot and blocks no other launch. `max_waiting` caps those idle sessions; at
the cap no further policy launch starts and the waiting beads record
`progression.waiting` with the resource wait `waiting-sessions-full`. The eligible beads and the AFK
picks share the one pool in one order of effective priority, then age (oldest first), so a P0 Signal
is not starved by a P2 build, and a bead that cannot launch never holds back an unrelated one.

A branch another worktree holds is read before anything is written: one `progression.waiting`
(`branch-busy`) per holder, and the bead is untouched until the branch is free.
`dispatch.ClaimWithToken` takes the loop's one claim and returns its token. The
launcher rechecks eligibility under that claim before writing `progression:launched`.
The tmux session receives that token, the stage prompt, the policy brief and
the closing line. An open record retains its launch label after exit.
An unmarked stop in a routine policy session other than an Errand is an
operational failure. Check for an unfinished question before retrying.
For legacy sessions inspect the recorded packet before clearing
`progression:launched`. A manual launch ignores this label.

The policy brief defines the session's authority and requires research before
it records a decision on the graph through the stage's existing workflow. The
agent's tool permissions still apply. A session at a permission prompt shows
as awaiting a human decision.

`mugicrew ps --stages [--json]` lists every open leaf stage with one status and cause:
`ready-not-dispatched`, `running`, `awaiting-human-decision`, `awaiting-external-owner`,
`awaiting-prerequisite`, `provider-or-resource-wait`, `manual-hold`,
`operational-failure` (`verification-incomplete` is reserved for the verification
repair). The loop's events keep the evidence stages apart: `progression.launched`
(dispatch accepted), `progression.started` (a later tick saw the session alive),
`progression.awaiting_decision` (once per waiting decision turn, bead id, session id, tmux locator, the first 300 characters of the last
message; `ps --stages` shows the same locator), `progression.stalled` (a routine turn stopped without a question, a turn ended with no closing line for ten minutes, so its Drafts are not
published, or a turn not ended for `max_turn_minutes` with no pane output for ten minutes, the turn measured from its prompt (`@turnstart`, stamped on every prompt submit) and a pane a human resumed with nothing typed and no turn running is never reported; one per
turn, with the tmux locator, on tmux's own clocks so a loop restart does not reset them; the session
is never touched), `progression.limited` (a turn ended on the Plan usage limit: claude dispatch is
held until the reset, in memory as the AFK hold is, and the bead keeps its one automatic launch),
`progression.awaiting_permission` (a tool permission prompt is up in a policy session: once while it stays up, with the tmux locator) and `progression.awaiting_elicitation` (an MCP server's question is up, told apart by the hook's `@askkind`), `progression.rolled_back`, `progression.ended` (with the bead's outcome) and `progression.waiting`
(the one cause that holds a ready bead, logged on change).

See ADR 0471 (`docs/adr/0471-mugicrew-policy-authorized-launch-of-eligible-signal-and-survey-sessions.md`).

## The personal layer

`<os.UserConfigDir()>/mugicrew/config.toml` (`~/.config/mugicrew/config.toml` on
Linux) is a per-user layer outside any repo. It holds settings that govern the one
machine-wide binary, so no Workspace layer (checked-in or machine-local) is ever
read for them: setting one there has no effect.

```toml
[upgrade]
unattended = true  # let an opted-in loop Upgrade its npm global install
```

`[upgrade] unattended` is off when unset. `MUGICREW_UNATTENDED_UPGRADE` wins over
the key: `1`, `on` or `true` turns it on, `0`, `off` or `false` turns it off.
Opting in only lets a loop Upgrade, and only an `npm i -g` install; ProjectLocal,
pnpm/yarn global, npx, unknown and from-source builds always read off. The
Release notice opt-outs (`MUGICREW_RELEASE_NOTICE=0`, `[release] notice = false`)
turn it off too, and `MUGICREW_EFFORT` plays no part.

## Effort worktrees

If the workstation clears temporary storage on restart, choose an existing
absolute directory on a persistent volume with room for concurrent checkouts
and their dependencies. Run this in the Workspace, using a path visible to
both the launcher and workers:

```sh
git config --local mugicrew.effortRoot /absolute/path/to/worktrees
```

New effort trees, including the hosts of nested efforts, use that directory.
Landing and other scratch work still use the system temporary directory.
Normal teardown is unchanged. After a crash, inspect and save uncommitted
files before recovery. This option preserves the directory across restarts,
but does not commit changes. Remove the setting with
`git config --local --unset mugicrew.effortRoot` to restore the default for new work.

## Local verification

Spec assigns acceptance criteria, focused checks and any required final
coverage. Build and Critique run the repository's tools directly, repair
failures in the same session and report evidence on the committed tree.
Review checks this evidence against the combined change. Run broad checks
only where the project or Spec requires them. Before a required full run, record
which workflow rule or acceptance criterion requires it and why focused checks
and retained evidence fall short.

Run ordinary checks directly. Corpus `make check-repository` runs Python checks.
Inspect the target or native dry run for migrations, cold builds, broad suites
and heavy integration or browser stacks. On Linux, workers cooperate using
`time flock --verbose /tmp/mugicrew-heavy.lock <command>` for heavy work only.
This serializes participating commands across worktrees sharing /tmp.
Keep inseparable heavy setup, run and cleanup under the lock. Finish separable
heavy setup and release its lock before running focused checks. In caselaw-project
a `test-run.sh --files` run of a few named pgTAP files takes no lock.

Run lightweight serving and compatible focused browser checks directly. Use a
verified bundle from the worker's worktree if available and its build inputs
match. For browser checks hold the heavy lock only to compile: build once, release
the lock, then serve the finished bundle and run filters without it. A compiling dev server (Angular
`nx serve`, Storybook dev) is for checks that need the dev server itself or for
several app edits in a row. It runs under the lock with `timeout --foreground -k 30s 10m`, so a cancelled job leaves no
server holding the lock, and stops
before analysis or idle waits. Run focused filters
against its URL without reacquiring the lock. After changing app build inputs,
confirm a successful rebuild and verify the changed behavior. Use fresh browser
state and assertions per run. Use a dedicated free loopback port and verify the
listener serves that worktree and tests use its URL.
Confirm exclusive ownership for fixed ports. Bound readiness and rebuild waits, and
end them at once when the server process has exited.
Stop only your server and confirm its listener is gone when the cycle ends,
before another heavy job, unrelated work or idle waits. Run required typechecks
on final inputs after any watch has stopped.

Save the exit status before displaying a log excerpt. Include observed lock
wait and total elapsed time in the check evidence. Prefer foreground for unlocked
checks. Where supported, start locked work as a background tool job with its
command in the job's foreground. Give it the longest time limit the tool allows,
because the limit also counts the queue.
For asynchronous runners cover the actual work and wait for the final result
in the native log. Use the repository's own cleanup.

Drain outstanding tests with the previous version before upgrading.
Old `[test_queue]` settings are ignored. Existing deferred Checkpoints
retain their combined evidence requirement. Historical queue records remain
available. New verification events count reported checks, not command
executions, elapsed test time or lock waits.

While the model quota is exhausted, the loop skips eligibility checks for
model tasks and polls at most once a minute, waking at the end of the hold.
Mechanical stages remain active.

## Poll intervals

An open Latch is re-checked on the interval of the system it watches:
`[jira] poll_interval` for a Jira ticket, `[gitlab] poll_interval` for a GitLab
merge request, a deploy-reach Latch (`latch mr --until deployed:<env>`) included;
it has no key of its own. Each is a Go duration (default `15m`, minimum `1m`) in the layered
`config.toml`; an unparseable or under-minimum value logs `config.unusable` and
uses the default. Both are read once per loop start.

A pending Landing is re-checked on `[gitlab] landing_poll_interval`, measured from
when its previous effort ended, pass or fail. It is a Go duration in the same
layered `config.toml` (default `60s`, minimum `15s`); an unparseable or
under-minimum value logs `config.unusable` with `key=gitlab.landing_poll_interval`
and uses `60s`. It is read once per loop start. A Landing the loop has not run
since it started is due at once, so a restart re-checks every Landing once.
The same interval paces a Rollback with a recorded revert MR (an `MR:` line on its
bead), so a waiting gitlab Rollback reads the Forge at most once per interval; a
Rollback with no recorded MR stays due on every tick.

The `[jira] site` they poll is written by `mugicrew init workspace --jira-site <host>`
(a bare host, empty clears it); hand edits go in `[jira]` of `config.toml`.

## TUI key notes

`y` copies the selected bead's id with an OSC 52 escape sequence, so it needs
no clipboard tool on the host. tmux forwards OSC 52 only when `set-clipboard`
is `on` or `external`.

## Stall history and token coverage

Run `mugicrew stalls enable` once in the workspace. This requires server-mode
Beads with `bd sql`. The loop copies selected operational fields into the
`mugicrew_stalls` Dolt table. A Dolt ignore rule keeps this new table out of
normal versioned backups. Treat it as local data. Only import a journal
suitable for that workspace. Keep a copy of the original file.

The collector reads the existing rotating event log incrementally. It retries
a failed batch from the last successful position. Restarting replays the two
retained files with stable keys. Events already rotated away cannot be recovered.
A queue transition is not an incident count. Several events can describe the
same failure. The journal does not change workflow state or authorize recovery.

Use `mugicrew stalls list --bead ID` to see events and explanations for one
stage. The note role is a label supplied by the caller. Report only the
symptom, safe evidence, remedy and next trigger. Never paste raw output,
credentials or user data. A note supplements the native handoff. The collector
indexes validated Build, Critique and Conflict reports of retries, holds and
missing mainline changes as agent records. It links to the worker's explanation
on the bead without copying raw output. Other stages can still add a short note.

Use `mugicrew stalls incidents --limit 200` to group recent engine events by
stage and effort. The limit counts input rows, including successful effort
ends, so the oldest group can be incomplete. Events without an effort ID stay
separate. Known errors receive short cause codes. The next successful effort
end on the same stage measures time to a clean dispatch exit, including any
work or waiting in between. It does not establish resolution or QA success.
A missing end means no matching outcome was observed in the selected history.
The collector keeps only the first clean end following an observed engine
event on a stage. Rotation can remove the original failure from replay.
Historical queue handoffs marked with test_wait do not count as successful efforts.

`mugicrew stats --since 24h --by kind` includes TOKEN_REPORTS, the number of
ended sessions reporting input tokens over all ended sessions. For Codex exec,
IN excludes CACHE_R and OUT includes any reasoning tokens reported in output.
A missing report is not evidence of zero usage. Interactive sessions and old
events may lack counters. Do not infer subscription usage or price from them.

### Monitoring overhead

The TUI normally refreshes its Beads snapshot every three seconds (ADR 0197).
After one minute without input, a loaded dashboard polls the graph every 30
seconds. Logs and upgrade checks still run every three seconds. Input restores
the normal cadence. F5 requests an immediate refresh. A pending loop action or
requested slow read bypasses the idle delay. Controller dispatch is unchanged.
A dashboard exits after pending operations finish if its tmux server is gone
or confirms the pane is gone. If another server replaced the socket while
the original still exists, the idle dashboard suspends polling until input.
Detaching normally leaves the dashboard available.

The scheduler publishes agent occupancy and capacity in memory. Its dispatch path never waits
for journal SQL or reads a test log. A background collector samples at most
once per minute during active work, storing a summary after 15 minutes.
The summary shows peak occupied agent slots, the last configured capacity,
high resource readings and minimum available
memory. Peaks need not coincide.
For active host CPU samples, `host_cpu_samples` counts valid readings,
`host_cpu_mean_pct` is their arithmetic mean and `host_cpu_over_90_pct` is the
percentage above 90%. Missing readings contribute to neither measure.
A restart can lose the incomplete sampling window.

The same window reports average cores consumed by the controller process
(`loop_cpu_mean_cores`) and its cgroup (`cgroup_cpu_mean_cores`, when available).
The latter includes the controller and other processes in the group. Docker
siblings such as a test database may be outside it. `reaped_cpu_mean_cores`
counts child CPU charged on exit and can include earlier work. These figures
overlap. Do not sum them. For attribution during a spike compare host cgroup
usage deltas and container statistics over the same interval.

Use `reported_checks` in Checkpoint statistics or `ReportedChecks` in sprint
statistics for current verification reports. Both include not-applicable
entries. A check may cover several tests or reuse earlier evidence.

`mugicrew stalls tests` reads historical rows until normal journal expiry.
Sync no longer imports queue events or reconstructs measurements from files.
For individual timings, use existing evidence or native runner logs when
available. Missing timings are unknown. Do not rerun tests for timing.

Run `mugicrew stalls status` to check record counts, detail bytes and latest
timestamps. Override either default in the machine-local
`<git-common-dir>/mugicrew/config.toml` with a positive integer.

```toml
[stalls]
retention_days = 90
max_mb = 100
```

These limits cover all journal rows, including agent and operator notes and
imported Markdown. Daily cleanup and `mugicrew stalls sync` remove expired rows.
After each batch the collector trims the oldest whole rows first until their
combined field sizes fit the budget (1 MB = 1,000,000 bytes). Database indexes,
Dolt history, test output files and the rotating event logs are separate.
With the journal enabled, daily cleanup and sync also expire `output.log`
under the local test queue only for closed stages with a valid result. Both
files must be older than `retention_days`. Request and result receipts remain.
The size budget applies only to journal rows.
Cleanup never deletes issues, comments or stage decisions. Invalid settings
suspend cleanup. Markdown dates stay in the text. Retention starts at import
or, for older line-numbered imports, at upgrade. Keep the original file outside
the journal. After cleanup, `stalls export` returns only retained Markdown.

The table is opt-in. Remove the local `events.jsonl.stalls-enabled` marker
next to the workspace event log to stop further collection without deleting
history. Collector failures do not affect ticket results.

### Stage handoffs

Run `mugicrew handoff <bead>` to see the latest structured records for a stage and its sources.
A closed research or decision record can supply its existing result without a new summary.
Unattended Codex sessions receive up to 8 KiB over stdin. If the read fails, the ordinary
record pointers remain available. Confirm scope, authority and revision before reusing evidence.

Build and changed Critique record the accepted revision and suite result after publication.
In a verified result, add a compact `handoff` object for any remaining delivery step,
for example `{"artifact":"job.yaml","next":"Publish MR and record image digest","owner":"ws-publish"}`.
Use an existing bead ID. Leave the owner out if unknown. Optional `decisions` and `research`
strings should point to existing evidence. Keep sensitive content and raw logs out of these
records. Interrupted work can instead carry its checkout and recovery action.

During a campaign check, run `mugicrew handoff --gaps` once. Check flagged owners and compare
an open Initiative with no remaining children against its Done when conditions. A declared
owner does not prove that the work was delivered. Correct a stale pointer by adding a new
`MugiCrew handoff ` JSON comment on the source bead. The report never schedules work, changes
a hold, or authorizes a deployment.

## Escalating a recurring defect

Enable this in the machine-local configuration.

```toml
[escalation]
repeat_blocking = true
```

A Review marks a blocking Critique with `finding:blocking`. When the reviewer
confirms the same defect after a fix, it also records `repeat-of:<critique-id>`.
The new Critique uses the Review profile only when two different closed Reviews
on the same Checkpoint name the respective findings and the earlier blocking
Critique was accepted or fixed before the later Review. It retains its original
handler and verification requirements. Operational retries do not qualify.

### Review before implementation

The slicing agent independently checks the authored Spec against decisions,
scope, code and acceptance criteria before filing work. It resolves routine
details in the Build descriptions. Only a material blocker stops this Spec.
Read its comment and address the cited gap with the existing owner. A human
choice appears as decision-required. Once answered, record the decision and
clear its decision label before releasing the technical pause. Never clear
a manual hold on this path.

Build and Critique use the Spec and any legacy obligations as guidance.
A new base may invalidate results. It does not require another plan review.
