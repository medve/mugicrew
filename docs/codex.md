# Codex mode (MVP)

MugiCrew still owns the bead graph, worktrees, task routing, review and approval
gates. Codex replaces the model process, not the workflow. The default remains
Claude Code, so an existing workspace does not silently change providers.

## Try an isolated workspace

Use macOS or Linux with Git, tmux, Beads (`bd`) and Dolt as in
[Install](install.md). For building from source use the Go version in go.mod:

    CGO_ENABLED=0 go build -o /your/bin/mugicrew .
    export PATH=/your/bin:$PATH
    codex login status

Use `codex login` if needed. Codex uses the credentials/configuration of its own
CLI. This fork does not create or require an API key. On macOS, if the installed
ChatGPT desktop app already includes its CLI but your shell cannot find it:

    export PATH="/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin:$PATH"

Start in a scratch Git workspace, run `mugicrew init` and `mugicrew init workspace`
(see the install guide), then add the following tables to the existing workspace
config, merging tables rather than repeating existing headings:

    [kind_profiles]
    default = "openai"

    [profiles.openai]
    harness = "codex"
    # model = "..."  # omit to use the configured Codex default

Keep these tables last. Remove any per-kind mappings if you want **every** stage
on Codex: an existing per-kind mapping beats the default. Swap the mapping to a
Claude profile (or remove the mapping) to go back. Configuration stays
provider-neutral, so a future mixed crew need not change the task state machine.
Exercise `mugicrew doctor`, then open the TUI and take a small Signal through
triage, research/spec, build, review and approval. Start with local landing and
a disposable repository, not a production project.

## Instructions and permissions

Codex runs from the session's worktree. Under native instruction discovery,
each directory from the checkout root to the starting directory contributes
the first available file in the order `AGENTS.override.md`, `AGENTS.md`, then
MugiCrew's configured `CLAUDE.md` fallback. Instructions from a closer
directory take precedence over broader ones.
[Codex instruction discovery](https://learn.chatgpt.com/docs/agent-configuration/agents-md)

To keep one source of shared rules, put them in `CLAUDE.md` and add this
standalone Markdown comment to `AGENTS.md`. Use `AGENTS.override.md` instead
if you want the include to remain active in a directory with an override.

```markdown
<!-- mugicrew:include ./CLAUDE.md -->
```

The comment must occupy a line of its own outside lists, quotes, and code
blocks. In a new AFK or HITL session, MugiCrew uses Codex's native
`debug prompt-input` diagnostic to verify that Codex loaded the checkout's
instructions before resolving includes. Includes stay inactive when the project
is untrusted, `project_doc_max_bytes` is zero, or the diagnostic cannot confirm
the complete ordered checkout instructions. A possible instruction file in an
ancestor above the checkout makes the source ambiguous because Codex can use
different project root markers. MugiCrew reads each selected source and
include target through Codex's native sandbox using the launch's configuration.
If a selected source cannot be read, all includes stay inactive. An unreadable
include target stays inactive on its own.
Included text inherits the scope of the native file
that started the include. That native file wins within its scope. Within the
included guidance, later files in depth-first directive order take precedence.
A lower-priority file's directives are inactive. With only `CLAUDE.md` in a directory, the
native fallback loads it without a directive. An ordinary Markdown link such
as `[Shared rules](CLAUDE.md)` is a link for readers and does not import rules.

Paths are relative to the file containing the directive. Both the reference
and its resolved target must name `CLAUDE.md`. Use paths without spaces.
MugiCrew resolves them in the checkout where the session starts, including
when it is a linked worktree.
Repeated includes within the same scope load once. Missing files, cycles,
paths that leave the checkout, and files assigned to both native and included
scopes or included from more than one scope stop the launch. The adapter
excludes Git metadata and `.codex` directories. Use UTF-8 text. Included text
and its source labels have a combined 32 KiB limit.

Crew prompts also ask Codex to read applicable scoped `.claude/rules`.
Claude plugins, custom hooks, slash commands, permissions
and MCP configuration are not automatically interchangeable. Configure trusted
Codex hooks and integrations separately. Codex workspace trust is not changed.
For one versioned skill discoverable by both harnesses, see
[Share a project skill](project-skills.md).

AFK runs use `codex exec --json` in workspace-write (or read-only when
requested), without escalation. If a workspace's worktree, Git admin data or
Beads backing store needs a broader write boundary than the standard Codex
sandbox grants, investigate the denied path; don't turn off the sandbox.
If you explicitly want Codex's reviewer for eligible escalation requests, add
`env = { MUGICREW_CODEX_APPROVE_FOR_ME = "1" }` to a trusted Codex profile.
This requires a CLI that supports `--approve-for-me` and the policy still
reviews each request. It never applies to read-only beads. HITL opens the native Codex TUI
in the existing tmux pane, with normal human approvals. After the configured
`auto_exit` delay, the progression loop submits `/exit` to a detached Codex pane
it launched when the pane shows MugiCrew's closing banner, Codex's completed-turn
footer, and the empty Codex composer. A hold, an attached viewer, or an
unrecognized pane leaves the CLI open. On normal exit, MugiCrew settles the
bead and publishes its local drafts. Codex's own interactive resume picker is
available in the same worktree. No Claude usage or price is invented for Codex.

## Debug

`mugicrew stats` reports observed Codex input, cached input and output tokens.
Exec reads the CLI's completed-turn events. Interactive accounting covers
fresh Codex sessions launched in a MugiCrew tmux pane. On clean exit it reads
the CLI usage footer once, falling back to cumulative usage from a local
rollout when the native exit message names the exact thread and its recorded
worktree and start time match. Resumes, foreground sessions outside the managed
pane and sessions without verifiable usage leave a gap in `TOKEN_REPORTS`.
Interactive totals use the `codex-default` model bucket because the TUI can
switch models within a session. Codex does not contribute price or API time.

Check the MugiCrew event log for `session.failed` and its bounded stderr and
turn summary. A completed Codex turn's final text is passed back to the
crewmate, including its workflow verdict. A launch error, nonzero exit,
missing terminal event or failed turn is reported as an error. The log's
`session` is the Crew run ID; `provider_session` is the actual Codex thread ID.
Use `codex resume THREAD_ID` from the relevant workspace to inspect it. The
legacy MugiCrew transcript viewer is still Claude-specific.

### Operator-approved external container isolation

For a runtime whose operator explicitly authorizes the container as the sole
technical isolation boundary, a **machine-local** Codex profile may set:

    env = { MUGICREW_CODEX_CONTAINER_RUNTIME = "your-worker-container" }

The value is the exact Docker container name. This is an explicit permission
change, not a remedy to enable automatically when the native sandbox fails.
The adapter verifies Linux, Docker's container marker, and that its own hostname
mount belongs to the running named container. Docker CLI inspection must be
available; only container ID, name and running status are retrieved. A missing
or mismatched identity fails closed. Docker environments that do not expose the
hostname mount in this form are unsupported by this opt-in.

AFK, interactive, resume and instruction probes then request per-command
`danger-full-access` with `approval_policy="on-request"` and the user approval
reviewer. Some CLI exec versions override the requested approval policy to
`never`; check the effective session metadata. This preserves the user approval path for requests the CLI actually
raises. It does not guarantee that the CLI asks about every MCP mutation:
verify configured tool filters against the installed CLI before exposing
connected writers. This deliberately avoids full-access plus `never`, which
Codex treats as approval for MCP tools. This does not change global
Codex configuration, trust, Docker security settings or approval beads. It
cannot be combined with `MUGICREW_CODEX_APPROVE_FOR_ME`. Socket and assigned-Git
permission profiles are bypassed because the process already has container
access, including nested repository worktrees. The Beads connection environment
still selects the graph; this option does not configure that connection.

Read-only stages retain explicit no-mutation instructions, including when
resuming, but **are not technically read-only** in this mode. Container access
does not enforce the user's restrictions on production, secrets, Git pushes or
external messages. Claude permissions and hooks are not imported; do not claim
equivalent command enforcement without separately checking configured Codex
rules and integrations. The container-name check prevents accidental execution
in the wrong runtime; it is not protection against someone controlling Docker.
Leave this variable unset to retain the normal Codex sandbox and socket policy.

### Beads over a scoped Unix socket

When AFK Codex cannot dial the local Dolt server, use Dolt's documented
Unix-socket transport on a supported CLI. Bind Dolt to localhost and give it
one socket in a private directory for this workspace. In the **machine-local**
MugiCrew Codex profile, set both values to the same canonical absolute path:

    env = { BEADS_DOLT_SERVER_SOCKET = "/absolute/private/location/beads.sock",
            MUGICREW_CODEX_BEADS_SOCKET = "/absolute/private/location/beads.sock" }

The adapter then selects a native Codex profile derived from workspace-write.
It allows the one socket rather than general TCP, retains the normal
filesystem policy and keeps automatic approval off. It refuses a missing,
noncanonical or mismatched socket and cannot combine with automatic approval.
Read-only discussions keep their original policy. Don't commit a local socket
path or shared credentials. Test from a disposable graph first; Unix socket
filtering depends on the CLI and OS. For an AFK Build that must commit,
also explicitly set `MUGICREW_CODEX_PROJECT_ROOT` to the canonical workspace
root in this machine-local profile. MugiCrew grants write access only after it
verifies the subprocess is on that bead's linked `effort/<id>` worktree. It
permits the assigned ref, its reflog and lock, the worktree's private Git
metadata, and that workspace's shared object storage. Mainline and sibling
refs, hooks and Git configuration aren't granted. Normal MugiCrew integration
and human approval remain the orchestrator's job. Nested repositories that
do not match this root do not get these grants.

### AFK Research handoff

Codex commits the research document on the leaf's assigned effort branch and
returns the standard `Wrote <path>: <summary>` pointer. MugiCrew verifies the
named Markdown document is the only changed file and is a regular committed
file, integrates it via the stock Git route, and indexes the approved result
on the parent Chart before closing the Research bead. The Codex process does
not get write access to the Chart ref or workspace landing locks. This handoff
does not change the existing Claude research workflow.

## Reasoning effort

Set `MUGICREW_CODEX_EFFORT` in a Codex profile's `env` table to `low`, `medium`,
`high` or `xhigh`. The adapter passes the value as `model_reasoning_effort` to
exec, interactive sessions, resumes and instruction probes. Omit the setting
to inherit the CLI default. The profile name alone does not set effort.
