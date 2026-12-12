# MugiCrew Codex fork

- Preserve MugiCrew's task lifecycle and human approval points. Provider code belongs in the harness adapter, not in individual task stages.
- Keep Codex and Claude selectable via Agent Profiles. Never require both CLIs for a single-provider workspace.
- Do not bypass Codex sandbox or hook trust to make automation work.
- Verify modifications in a disposable Git workspace; avoid testing against a real Beads graph or production remotes.
- Run `CGO_ENABLED=0 go test ./...` and build for macOS and Linux. For the authenticated, read-only Codex instruction smoke use `MUGI_CODEX_LIVE=1 go test ./codex -run TestLiveInstructions -v`.
- When designing or repairing MugiCrew, its harnesses or tools, inspect existing CLI commands, events and database records first. Prefer simple deterministic checks, waiting and bounded recovery when the inputs and safe next action are known. Avoid spending model turns on polling, duplicate research or unchanged failures. Use models for judgment and required reviews. Keep approvals and manual holds intact.
