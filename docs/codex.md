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
filtering depends on the CLI and OS. Linux AFK Builds use the controller
handoff below. For a direct worker that must commit,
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

### Linux AFK Build handoff

Set `MUGICREW_CODEX_HOST_BUILD = "1"` in the environment of the Codex Build profile and dispatch through the loop or Run
Now. The controller needs access to its local Beads graph. The worker uses its
ordinary Codex CLI login. No socket profile or project-root grant is needed
for this handoff.

Give the claimed Build its slice and acceptance criteria, and put one literal
repository-relative file path per line in its **description**. For example:

    Build path: parser/value.go
    Build path: parser/value_test.go

The controller accepts up to 32 existing or new nonexecutable regular files
in existing directories, up to 2 MiB per file. Hidden paths, symlink targets,
deletions, and changes to instruction or review-control files require operator
attention. A labelled Checkpoint also enforces its declared context. A missing
path list holds the Build before the worker runs.

The controller verifies the registered effort worktree, its claim, Checkpoint
and cut ref. The effort starts clean at the Checkpoint tip. The worker gets a
private local checkout on the assigned branch and a packet of at most 64 KiB
containing the slice, its comments, context, and the effective Spec with
completed pivot amendments in filing order. Its Git admin directory and the
controller's graph and publish intent stay outside the writable checkout.
The private checkout also omits versioned Beads and Dolt directories.
Linux workspace-write excludes shared temp directories. A private temporary
directory inside the checkout is available for tests. The adapter disables
apps, plugins, web search and configured MCP servers for the invocation. It
checks the effective server list before launch. Checkout-specific hook or
integration configurations require operator inspection. Codex retains its native
project trust policy.

The worker reports checks and review, then returns the Build ID and base with
its ready verdict. Missing evidence, outstanding human review, a pivot or an
unavailable check calls for a hold. Check and review descriptions are worker
reports. The controller verifies the actual file contents and scope, re-reads
the packet, and publishes a pinned squash through the normal integration
lock and held/landed checks. Jinbe's Review, human Approval, verification and
Landing follow their ordinary routes.

This path supports a local repository or its declared child. An ambiguous nested
child assignment, a Surgery on the Checkpoint, pre-existing effort commits,
unpublished drafts, Git hooks or transforms that require host execution, and
a moved base require inspection. A hold after an effort commit leaves the
branch available for the operator. Inspect the reason in the reconcile output
before retrying.

Run the disposable lifecycle smoke with a real embedded Beads graph and a
deterministic Codex CLI stand-in:

    MUGICREW_BD_TEST=1 CGO_ENABLED=0 go test ./franky -run '^TestDisposableBuildLifecycle$' -count=1 -v

On the worker host, the same smoke can use the authenticated native CLI:

    MUGICREW_BD_TEST=1 MUGI_CODEX_BUILD_LIVE=1 CGO_ENABLED=0 go test ./franky -run '^TestDisposableBuildLifecycle$' -count=1 -v

Both versions dispatch the compiled MugiCrew binary against a fresh graph and
check the Build trailer, effort cleanup, mainline tip and subsequent Review.
The filesystem probe runs independently of the graph and model:

    MUGI_CODEX_SANDBOX_TEST=1 CGO_ENABLED=0 go test ./codex -run '^TestLiveBuildWorktreeBoundary$' -count=1 -v

For a nested repository the host resolves the Checkpoint's declared child,
verifies its registered effort checkout, and applies the same file validation
and pinned integration in that child. An ordinary unpinned Critique can use
the same handoff. Saved edits awaiting verification stay on the effort
branch and do not advance the Checkpoint.
