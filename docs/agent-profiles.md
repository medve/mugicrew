# Agent Profiles

By default every AFK run and HITL session runs `claude` with no `--model`. To
run a bead kind on a different model or endpoint, declare Agent Profiles in
the OE's catalog or in mugicrew's `config.toml` and map kinds to them (root
ADR 0093, ADR 0122, ADR 0123, ADR 0125, ADR 0309). If you map nothing, nothing changes.

## Codex mode in this fork

See [Codex setup and troubleshooting](codex.md) for routing all session kinds to Codex, login, instruction compatibility and debugging. Claude remains the upstream default when no profile is mapped.

## Use one provider for the entire Workspace

Merge this preset into the Workspace's machine-local
`<git-common-dir>/mugicrew/config.toml` (normally `.git/mugicrew/config.toml`).
Run `git rev-parse --path-format=absolute --git-common-dir` to find the common
directory from any of the Workspace's worktrees. Create the file and directory
if needed. Merge entries into tables you already have.

```toml
[kind_profiles]
default = "openai"

[profiles.openai]
harness = "codex"

[profiles.anthropic]
harness = "claudecode"
```

Run `mugicrew doctor profiles` in the Workspace. The check requires Git and
the selected CLI on `PATH`. It reports the winning profile declaration and
checks the effective profile for every AFK and HITL session kind. If a kind
resolves to a different profile, it gives the winning file and
`kind_profiles.<kind>` key and exits with status 1. Remove the named key and
run the check again.
Removing a local key can expose a shared key for the same kind. Clear local
overrides in the machine-local file and change shared overrides through a
normal Workspace commit and Landing. An override naming the current default
passes today, so clear those too if you want that kind to follow future
default switches. The TUI's Settings → Kind profiles section shows per-kind
mappings and their sources.

To switch new sessions to Claude Code, change just `default` to
`"anthropic"` and run the check again. To switch back, set it to
`"openai"`. New launches read the edit without a restart. Where MugiCrew
supports resume, it looks up the session's recorded profile and still needs
that profile's CLI. See [Codex resume limitations](codex.md#instructions-and-permissions).

MugiCrew's Workspace checks, workflow gates, worktree isolation, Landing
strategy and approval settings apply to either provider. Each provider
manages its own authentication, MCP servers, model IDs, native CLI settings,
permissions and hooks. Use each CLI's native configuration, such as
`.codex/config.toml` for Codex and `.claude/settings.json` for Claude Code.
The preset leaves model selection to the selected CLI. The check validates
routing, the winning profile's environment references and CLI availability.
Authenticate with the selected CLI before launching a session.

## The catalog

The catalog has two layers. Each is an `agent-profiles.toml` of
`[profiles.<name>]` tables:

1. Checked in, at the OE root: `$OE_ROOT/agent-profiles.toml`. The OE
   devShell exports `$OE_ROOT`. If it isn't set, mugicrew uses the Workspace
   root.
2. Machine-local, at `<git-common-dir>/agent-profiles.toml`. It sits outside
   every worktree and is never committed, so machine-specific endpoints and
   keys go here.

A local profile replaces a checked-in profile of the same name **whole**. Its
fields and `env` are not merged with the checked-in one. A local profile with
a new name adds to the catalog.

```toml
[profiles.sonnet]
harness = "claudecode"            # required; claudecode or codex
model   = "sonnet"                # optional; empty or absent = claude's own default
env     = { MAX_THINKING_TOKENS = "8000" }   # optional
```

Each layer loads whole or not at all. Malformed TOML, a profile without
`harness` or an unknown key drops the whole layer. mugicrew then logs
`agent-profiles.unusable {file, reason}` and keeps going with the other
layer. A missing file is not an error. Both files are re-read at every launch,
so an edit takes effect on the next launch without a restart.

`env` values expand `${VAR}` from the environment mugicrew launches from, so
neither file needs to hold a secret. If `VAR` is unset, the profile can't run
(see Refusals). If it is set but empty (`VAR=`), it expands to empty.

Profile env reaches the backend through process env only, never argv or
`--settings`: AFK through the child's environment, HITL through the 0600 pane
env file. Credentials therefore never show in `ps` or the tmux start command.

### A non-Anthropic model through a gateway

A `claudecode` profile can point `claude` at any Anthropic-compatible
endpoint. Set the base URL and a credential in `env`, and set `model` to the
endpoint's model id. Some endpoints reject Claude-only request fields; the
`CLAUDE_CODE_DISABLE_*` flags turn those off. Anthropic does not officially
support this setup.

```toml
[profiles.deepseek]
harness = "claudecode"
model   = "deepseek-chat"
env     = { ANTHROPIC_BASE_URL   = "https://api.deepseek.com/anthropic",
            ANTHROPIC_AUTH_TOKEN = "${DEEPSEEK_API_KEY}",
            CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS = "1",
            CLAUDE_CODE_DISABLE_ADAPTIVE_THINKING  = "1" }
```

## Profiles in config.toml

*Catalog* means only the two `agent-profiles.toml` files above. mugicrew's
`config.toml` layers may also declare `[profiles.<name>]` tables, read by
mugicrew alone (ADR 0309):

1. the machine-local `<git-common-dir>/mugicrew/config.toml`
2. the checked-in `.mugicrew/config.toml`

mugicrew reads four files, in this order, and the **first** one that declares a
name wins it whole, with no field or `env` merge (ADR 0304):

1. mugicrew local `config.toml`
2. OE local `<git-common-dir>/agent-profiles.toml`
3. mugicrew shared `.mugicrew/config.toml`
4. OE shared `$OE_ROOT/agent-profiles.toml`

A profile in the machine-local `config.toml` never leaves the machine. One in
`.mugicrew/config.toml` travels with that file. A profile other Applications
should share belongs in the OE catalog.

```toml
[kind_profiles]
build = "local-llama"

[profiles.local-llama]
harness = "claudecode"
model   = "llama-3-70b"
env     = { ANTHROPIC_BASE_URL = "http://localhost:4000" }
```

The bad-table rule differs from the catalog's. A malformed OE file drops its
whole layer and logs `agent-profiles.unusable`. A bad `[profiles.<name>]` table
in a `config.toml` (an unknown key, no `harness`, a field of the wrong type)
affects only its own name, which becomes unrunnable and shadows a same-name
profile in a lower file. It logs `config.unusable {path, key:
"profiles.<name>", reason}` on every read, and the file's other settings still
apply. A launch that resolves to it is refused with `declared unusable:
<defect> (from <path>)`. A name that no file declares reads `not declared`.

`mugicrew doctor` prints one line per declared name, OK or WARN, naming the file
whose table won. It adds a WARN for each mapped name that is `not declared`,
for each bad table that a higher file outranks, and for each dropped OE layer.
With nothing declared anywhere it prints `agent profiles  none declared`,
listing the four paths it read.

As with `[context.*]` tables ([Declaring contexts](configuration.md#declaring-contexts)), put `[profiles.*]` tables last in `config.toml`: a
top-level key written after one (such as `concurrency`) is absorbed into that
table, not read as a setting.

## Mapping kinds to profiles

The mapping lives in a `[kind_profiles]` table in mugicrew's `config.toml`.
Keys are routing kinds as the registry spells them, plus `default`. Values
are declared profile names:

```toml
[kind_profiles]
default  = "sonnet"
build    = "opus"
research = "deepseek"
```

Like `concurrency` and `auto_exit`, each key falls through on its own between
the machine-local `<git-common-dir>/mugicrew/config.toml` and the checked-in
`.mugicrew/config.toml`. A bead's profile is the first of these that is set:

1. local `<kind>`
2. shared `<kind>`
3. local `default`
4. shared `default`
5. the unnamed built-in: `claude` with no `--model`

A line that names the kind beats any `default` line, whichever layer it is in.
A key that is neither a routing kind nor `default` logs
`config.unusable {path, key}` and is ignored on its own. The rest of the table
still applies.

Edit settings by hand in the machine-local file (the local layer). The
checked-in `.mugicrew/config.toml` is the Workspace's shared default and
changes only by landing a commit. Editing it in the main worktree makes main
dirty, and every land, anchor and revert is refused until main is clean.

A HITL session records its profile name (tmux `@profile`). Resume looks that
name up among the declared profiles and ignores the mapping, so a resumed
transcript stays on the profile that wrote it. An edit to that profile
applies on the next resume.

`mugicrew stats --by profile` (and the profile group in the TUI Stats tab)
compares spend and failures per profile. The built-in shows as `(built-in)`.

## Refusals

A mapped profile that can't run is refused. mugicrew **never falls back** to
another layer, to `default` or to the built-in. A profile can't run when:

- its name is not declared in any of the four files (a dropped OE layer
  declares nothing), or it is declared by a bad `[profiles.<name>]` table,
- its `harness` is unsupported, or the matching `claude` or `codex` binary
  is not on `PATH`, or
- an `env` value names an unset `${VAR}`.

What a refusal does depends on the launch:

- **AFK:** before any claim or worktree, the loop pauses the bead
  `paused:profile` and runs no effort. Each tick, the loop lifts the pause
  from any bead whose kind now resolves to a runnable profile and logs
  `effort.resumed {cause: profile}`. Fixing the config is the whole fix.
- **HITL launch:** the TUI flashes `profile <name>: <reason>`. The bead is
  neither claimed nor paused.
- **HITL resume:** the TUI flashes the same way and spawns nothing. The
  session is kept, so resume works once the profile is fixed.

Each refusal logs `profile.unusable` at Warn
`{bead, kind, profile, reason, launch=afk|hitl|resume}`. On AFK it also logs
`effort.paused {cause: profile}`. A model or credential that the endpoint
rejects after the CLI has started is an ordinary failure. AFK logs
`session.failed` and HITL shows the error in the pane.

## Pitfalls

- **`CLAUDE_CONFIG_DIR` in a profile's `env` is unsupported.** mugicrew's
  transcript check and cost metering read mugicrew's own Claude config dir,
  so they would miss the session.
- **An `env` block in `~/.claude/settings.json` overrides profile env.**
  Claude Code ranks settings-file env above process env. For example, a user
  `ANTHROPIC_BASE_URL` there silently wins over a gateway profile. Remove the
  conflicting keys from that file.

See the [sequential native cutover runbook](native-sequential-cutover.md) to verify a switch on a populated disposable queue.
