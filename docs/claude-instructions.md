# Share project instructions with Claude Code

Use this setup with the default Claude Code harness or an Agent Profile that
declares `harness = "claudecode"`.

To share a reusable procedure between Agent Profiles, see
[Share a project skill](project-skills.md).

Keep the shared rules in the Workspace root's `AGENTS.md`. Commit a `CLAUDE.md`
beside it with this line outside any code block. You can put Claude-specific
guidance below the import.

```markdown
@AGENTS.md
```

Claude Code expands the `@` import relative to the file containing it. A
Markdown link such as `[Shared rules](AGENTS.md)` is a navigational link. It
requires the agent to open the file unless the CLI discovers it separately.
Direct discovery of `AGENTS.md` requires Claude Code v2.1.277 or later and
depends on the built-in plugin and Project instructions policy. When available,
the default selects `AGENTS.md` only if there is no applicable project
`CLAUDE.md` or `CLAUDE.local.md`. A policy that loads both can discover the file
independently, and a managed-only policy can omit project instructions at
startup. See [Claude Code's discovery and import rules](https://code.claude.com/docs/en/memory#agentsmd).

Commit both files on branches used for linked worktrees. When Claude Code
starts in a nested directory, its documented startup order for `CLAUDE.md`
runs from ancestors to the starting directory, so nearby instructions are
presented later. A nested `CLAUDE.md` below the starting directory is loaded on
demand when Claude works there. Keep nested guidance additive because these
files contribute context and the model resolves any conflicts. A root import
points to the `AGENTS.md` beside that checkout's `CLAUDE.md`. Launch in the
intended worktree and inspect `/memory` or `/context all` to see which files the
installed release included. See [Claude Code's scope rules](https://code.claude.com/docs/en/memory#how-claudemd-files-load).

Use one valid import per target and keep the import chain acyclic. Claude Code
documents a four-hop limit for recursive imports. For a missing, repeated, or
cyclic import, inspect your installed CLI's loaded files and diagnostics before
relying on any resulting answer. Keep portable targets inside the checkout,
including after symlink resolution. Claude Code controls external-import
approvals under its native path, version, and trust rules. Its interactive
session can prompt for approval of an external target. A nested launch can put
an ancestor's import target above the starting directory, so check the native
policy if that target is absent. See [Claude Code's import documentation](https://code.claude.com/docs/en/memory#import-additional-files).

## Verification

`TestProjectInstructionInvocation` uses a recording executable on `PATH` in
a disposable no-remote repository and linked worktree. The fixture observed
the intended starting directory, the original `-p` prompt, `--output-format json`,
`--permission-mode acceptEdits`, `--allowedTools Read,Grep,Glob,Bash,Write,Edit`,
`--settings {"crossSessionInbound":"accept"}`,
the session ID, the test profile's model, and the session name. This is the
complete command after `claude`. The fixture returns a fixed acknowledgement.
Claude Code owns file loading, settings sources, hooks, tools, and approvals.

With an already authenticated `claude` on `PATH`, run the native probe with
your existing Claude Code settings and permission policy.

```sh
CGO_ENABLED=0 MUGI_CLAUDE_LIVE=1 go test ./claudecode -run '^TestLiveProjectInstructions$' -v -count=1 -timeout=3m
```

The probe asks for a verification label from the instructions in context and
requests no tool use. The fixture includes the following cases. The expected
native labels assume project `CLAUDE.md` and its repository-local imports load,
with no independent `AGENTS.md` discovery in the negative cases.

| Fixture | Expected native label |
| --- | --- |
| Primary root with `@AGENTS.md` | `ORBIT/MAPLE/NONE` |
| Nested linked worktree with distinct root, imported, and nearest markers | `COMET/CEDAR/LUNAR` |
| `@MISSING.md` points to an absent file | `ORBIT/UNKNOWN/NONE` |
| `@AGENTS.md` appears twice in `CLAUDE.md` | `ORBIT/MAPLE/NONE` |
| `CLAUDE.md` imports `AGENTS.md`, which imports `CLAUDE.md` | `ORBIT/MAPLE/NONE` |
| Plain Markdown link to `AGENTS.md` | `ORBIT/UNKNOWN/NONE` |

The recording fixture passed all six launches. The native root probe reached
the installed Claude Code 2.1.334 and exited with
`Not logged in · Please run /login`. Native labels and import diagnostics
remain unverified. An exact answer checks marker availability. To check whether
a duplicate entered the context more than once, inspect the native session's
loaded instructions.
