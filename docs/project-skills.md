# Share a project skill across Agent Profiles

Keep the skill body and its supporting files under `.claude/skills/<name>/`
at the Workspace root. Give Codex a relative directory symlink in
`.agents/skills/` that resolves to the same skill in the current checkout.
Each selected Agent Profile uses its CLI's native repository discovery.
[Codex skill discovery](https://learn.chatgpt.com/docs/build-skills#where-codex-loads-local-skills)
· [Claude Code skill discovery](https://code.claude.com/docs/en/skills#choose-where-skills-load)

```text
.claude/skills/verify-label/SKILL.md
.agents/skills/verify-label -> ../../.claude/skills/verify-label
```

From the Workspace root, create the directories and link.

```sh
mkdir -p .claude/skills/verify-label .agents/skills
ln -s ../../.claude/skills/verify-label .agents/skills/verify-label
```

Write `name: verify-label` and a task-specific `description` in the
`SKILL.md` YAML front matter. Put the procedure in its Markdown body and
keep any supporting paths relative to the skill directory. Commit the
directory and symlink to every branch that will supply an effort worktree.
Keep the link target inside the checkout. Claude Code can look in the main
checkout when a linked worktree has no root `.claude/skills/` directory, so
check that the worktree contains the skill version you intend to use.
[Claude Code worktree discovery](https://code.claude.com/docs/en/skills#load-skills-in-monorepos-and-subdirectories)

Start the session at the Workspace root or in a nested directory of the
intended checkout. Ask for the task described in the skill metadata so the CLI
can select the skill. Keep always-applicable guidance in the project
instruction files and use the instructions setup for the selected harness.
This layout uses the CLI's existing trust, settings, and approvals. It
requires only the selected CLI and the checked-in files.
[Codex instruction references](codex.md#instructions-and-permissions)
· [Claude Code instruction imports](claude-instructions.md)

## Verify the layout

The static Git fixture checks that each native entry point resolves to the
same file within its checkout. The Claude Code invocation fixture records
the starting directory, neutral prompt, and native AFK arguments. Run both
without provider authentication.

```sh
CGO_ENABLED=0 go test ./codex -run 'Test(ProjectSkillCheckout|ClaudeProjectSkillInvocation)$' -v
```

The opt-in native probes use the installed CLI with its existing settings and
authentication. Codex runs with its read-only sandbox. The Claude probe asks
for a text answer under its existing AFK permission mode. The probes use
disposable Git checkouts without remotes or a Bead Graph.

```sh
CGO_ENABLED=0 MUGI_CODEX_LIVE=1 go test ./codex -run '^TestLiveInstructionsWithProjectSkill$' -v -count=1 -timeout=3m
CGO_ENABLED=0 MUGI_CLAUDE_LIVE=1 go test ./codex -run '^TestLiveClaudeProjectSkill$' -v -count=1 -timeout=3m
```

Each probe asks for a verification label and a baseline label at the primary
root, the linked root, and a nested directory in the linked worktree. Exact
answers check the root, referenced, and applicable scope fields. The
verification label also includes a skill field. The primary and linked
checkouts use different skill fields so a read from the wrong checkout fails
the probe.
