# Developing mugicrew

## Build

```bash
nix build ./apps/mugicrew#mugicrew   # from the OE root
nix build .#mugicrew                 # from apps/mugicrew/
```

Without nix, build it from `apps/mugicrew/`:

```bash
CGO_ENABLED=0 go build .
```

`mugicrew` invokes itself by bare name, so put the binary on `PATH`.

## Test

From `apps/mugicrew/`:

```bash
CGO_ENABLED=0 go test ./...
```

The `git` package's tests need `git` on `PATH`.

A test must not print the process environment or an env handoff file: on a
failure it names the variables involved, without values.

## Disposable provider parity fixture

On macOS or Linux with Go, Git, Beads and Dolt on `PATH`, run:

```bash
CGO_ENABLED=0 MUGICREW_PROVIDER_PARITY=1 go test . -run '^TestProviderParity$' -count=1 -timeout=25m -v
```

The fixture builds MugiCrew and gives each scenario its own clone of one seed,
server-mode Bead Graph, home directory and worktree directory. Beads needs a
local Dolt listener so the Landing can read the graph identity. It uses local
Landing and provider stubs for the interactive and headless CLI protocols.
The Checkpoint Approval uses an explicit simulated operator decision tied to
the reviewed pin. The two failure scenarios exercise a rejected Landing check
and a failed Build session. The verbose output includes an evidence report for
each scenario. Save that output to keep the reports after temporary repositories
are removed.

These runs verify orchestration and CLI protocol handling in fixture mode.
Native provider authentication, agent behavior, and terminal and hook handling
require separate verification.

### Native CLI lane

Run one provider at a time from a foreground terminal on macOS or Linux:

```bash
CGO_ENABLED=0 MUGICREW_PROVIDER_PARITY_NATIVE=codex go test . -run '^TestProviderParityNative$' -count=1 -timeout=45m -v
CGO_ENABLED=0 MUGICREW_PROVIDER_PARITY_NATIVE=claudecode go test . -run '^TestProviderParityNative$' -count=1 -timeout=45m -v
```

Use an already authenticated first-party subscription covered by your plan.
The fixture's Codex shim checks local and effective routing and requires a
ChatGPT login. It repeats the checks at each probe and workflow launch. A
custom model provider, endpoint override, unexpected environment variable,
or configuration the shim cannot verify stops the run before a model request.
The shim uses the existing `CODEX_HOME` for authentication and native
settings and pins the first-party provider and endpoint on the command.
Use tools and hooks limited to the disposable Workspace. The fixture
preserves native sandbox, hook trust, and permission checks. Codex's workflow uses the
[scoped Beads socket](codex.md#beads-over-a-scoped-unix-socket) and requires
versions of Codex, Beads and Dolt that support that route.

The Claude Code native lane reports a blocker before starting the CLI.
`claude auth status` identifies the login, and Claude Code can still apply
managed routing settings when a session starts. The fixture has no pre-request
check that establishes the effective route for those sessions. The Claude Code
stub lane remains available.

The native and stub runners clone the same seed and use the same lifecycle
checks. If native preflight passes, complete Signal triage and Survey in the
CLI and exit each session normally. The real loop then runs the Chart, Spec,
Build and Review work.
Read the packet for the reviewed pin and enter your explicit Checkpoint
Approval in the native session. Exit normally so the fixture can verify the
configured check and the local Landing. This runs the interactive CLI in the
foreground terminal. The TUI's tmux pane behavior is outside this fixture.

The common instruction contract is the portable rule in `AGENTS.md`. Claude
Code's fixture `CLAUDE.md` imports it with `@AGENTS.md`. Codex's fixture
`AGENTS.override.md` repeats the portable rule and supplies a different
answer to the precedence request. The read-only probes compare exact output
apart from the final line ending. The common request produces only the base
token, the precedence request uses the provider-specific winner, and
explicitly invoking the skill adds its suffix. Codex uses
`.agents/skills/mugi-parity/SKILL.md` and `$mugi-parity`. Claude Code uses
`.claude/skills/mugi-parity/SKILL.md` and `/mugi-parity`. A fixture wrapper
checks that the allowed profile variable reaches the chosen CLI on every
invocation. Shared rules and the skill body can carry across providers.
Model IDs, config files, auth, MCP, hook trust and pre-authorized tools follow
each provider's own setup. Broader instruction and tool parity is tracked
separately. [Codex project instructions](https://learn.chatgpt.com/docs/agent-configuration/agents-md) · [Codex skills](https://learn.chatgpt.com/docs/build-skills) · [Claude Code imports](https://code.claude.com/docs/en/memory#import-additional-files) · [Claude Code skills](https://code.claude.com/docs/en/skills)

### Evidence

| Platform | Lane | Observed result |
| --- | --- | --- |
| macOS arm64 | Codex stub | Prior fixture completed Signal through Review, simulated Checkpoint Approval and local Landing with a temporary local adapter for the disposable Dolt graph. The rejected check blocked Landing in the negative case. This run passed profile validation and stopped at the managed sandbox's denial of Dolt's ephemeral loopback bind. |
| macOS arm64 | Claude Code stub | Prior fixture completed the same workflow with the same local graph adapter. The negative case surfaced Build exit 17 without advancing mainline. This run passed profile validation and stopped at the same Dolt bind denial. |
| macOS arm64 | Native Codex | The Spec records a prior operator run that completed the Mac lifecycle. This fixture run authenticated with ChatGPT and passed profile validation, then failed before the first probe response because the host denied Codex app-server initialization. The separate `TestLiveInstructions` smoke hit the same denial. Fixture Review, explicit Approval and Landing were not reached in this run. |
| macOS arm64 | Native Claude Code | Unavailable. `claude` was missing from `PATH`. Authentication, probes and lifecycle stages were not reached. Claude Desktop does not verify CLI availability. |
| Linux | Both stubs, native Codex and native Claude Code | Runtime paths unverified. Linux compilation is tracked separately from fixture results. |

The native report gives the provider, OS, checked stages and a bounded failure
classification. Keep the verbose test output as evidence. Keep the
interactive terminal transcript and native provider logs out of the report.

The macOS arm64 and Linux amd64 static builds passed, and the fixture test
binary cross-compiled for Linux amd64. The focused preflight and profile
tests passed. The full static Go suite reported host-dependent socket and
process-inspection failures plus the transcript pager colour assertion, which
also failed at the pre-change commit.
