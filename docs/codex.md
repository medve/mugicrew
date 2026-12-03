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

Codex runs from the same workspace or task worktree as the existing workflow.
It reads `AGENTS.md` and `AGENTS.override.md` using its own instruction mechanism;
`CLAUDE.md` is configured as a fallback. Crew prompts also ask Codex to read any
applicable legacy `CLAUDE.md` and scoped `.claude/rules` where present. Put
shared requirements in `AGENTS.md`, including rules a Claude-specific hook
used to enforce. Claude plugins, custom hooks, slash commands, permissions
and MCP configuration are not automatically interchangeable. Configure trusted
Codex hooks and integrations separately. Codex workspace trust is not changed.
Repository skills shared with Codex belong in `.agents/skills/<name>/SKILL.md`;
commit them so they are also present in each linked effort worktree. A skill
installed only in Claude is not automatically installed in Codex.

AFK runs use `codex exec --json` in workspace-write (or read-only when
requested), without escalation. If a workspace's worktree, Git admin data or
Beads backing store needs a broader write boundary than the standard Codex
sandbox grants, investigate the denied path; don't turn off the sandbox.
If you explicitly want Codex's reviewer for eligible escalation requests, add
`env = { MUGICREW_CODEX_APPROVE_FOR_ME = "1" }` to a trusted Codex profile.
This requires a CLI that supports `--approve-for-me` and the policy still
reviews each request. It never applies to read-only beads. HITL opens the native Codex TUI
in the existing tmux pane, with normal human approvals. Close the CLI normally
for MugiCrew to settle the bead and publish its local drafts. Codex's own
interactive resume picker is available in the same worktree; MugiCrew's
automatic resume of a dead Codex pane and Claude's waiting/auto-exit hooks are
not yet ported. No Claude usage or price is invented for Codex.

## Debug

Check the MugiCrew event log for `session.failed` and its bounded stderr and
turn summary. A completed Codex turn's final text is passed back to the
crewmate, including its workflow verdict. A launch error, nonzero exit,
missing terminal event or failed turn is reported as an error. The log's
`session` is the Crew run ID; `provider_session` is the actual Codex thread ID.
Use `codex resume THREAD_ID` from the relevant workspace to inspect it. The
legacy MugiCrew transcript viewer is still Claude-specific.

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
