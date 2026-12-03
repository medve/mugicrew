# Verify a sequential provider switch

This opt-in acceptance test runs one Mugicrew dispatcher at a time in a fresh,
remote-free Git repository on an Apple Silicon Mac. Local Landing advances the
synthetic branch called `fixture`. The harness stores its Beads graph and Dolt
data under a new private temporary directory and prints that path on startup.

## Prepare the host and reviewer

Put Git, Go (the version in go.mod or later), Node.js 22+, curl, OpenSSL,
`shasum`, bd 1.3.0, Dolt 2.5.0, Docker and the native Codex CLI on PATH. The
Docker runtime must resolve host.docker.internal to the host loopback listener
(verified on OrbStack). Check `codex login status` for a ChatGPT login. Existing
CLI configuration must pass the fixture's first-party routing checks.

From the Mugicrew checkout:

```sh
prepared=$(mktemp -d)
testdata/cutover/prepare.sh "$prepared"
volume=mugicrew-cutover-claude-home
docker volume create "$volume"
docker run --rm -it --read-only --cap-drop ALL --security-opt no-new-privileges \
  --tmpfs /tmp --mount "type=volume,source=$volume,target=/home/worker" \
  "$(cat "$prepared/image-id")" claude auth login --claudeai
node testdata/cutover/run.mjs "$prepared" "$volume"
```

A previously authenticated fixture volume may be reused. The volume holds
Claude's native login and session data. Keep it private. The image runs the
pinned Linux ARM64 Claude binary as a non-root user under immutable managed
policy. The native guard checks the binary hash, policy and subscription before
each model launch. The runner exercises a dummy API key and alternate endpoint
in network-disabled containers and requires refusal by the sign-in policy.
`CUTOVER_DOWNLOADS` can point to a cache containing `claude-linux.tgz` and
`beads-linux.tar.gz`; preparation applies the same integrity checks to cached
and downloaded archives.

## Run and inspect

The runner seeds an open task, its blocked dependent and a separate open manual
Approval. It verifies the default for all kinds, drains the Codex Build, switches
the default to Claude and lets the dispatcher create the Review. After the
Review drains it switches back, restarts Dolt and runs another eligible Codex
Build. Snapshots compare IDs, statuses, dependency and pins on both sides of
each switch and restart. Each stage must launch and exit successfully once.
The two profiles retain their names and declarations.

Inspect the printed task, diff and full checkpoint SHA at the decision prompt.
Enter the requested phrase only if you authorize that exact new fixture commit.
The runner then records the human decision and restarts the dispatcher for local
Landing. It checks the resulting tree, closed Landing and Checkpoint, the other
open Approval, and the absence of a Git remote. An unmatched decision stops the
run before approval. Each new run gets its own graph and requires a new decision.

The printed directory contains routing.json, the before/after snapshots,
stages.json, landing.json and the verified receipt.json. Keep raw logs and CLI transcripts private.
Only the per-run DB server and loops are started and stopped by the driver.
The disposable files and credential volume remain available for inspection.
