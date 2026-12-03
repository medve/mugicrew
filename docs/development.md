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
