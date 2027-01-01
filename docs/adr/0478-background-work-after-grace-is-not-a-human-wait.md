# ADR 0478: a session whose grace period lapsed on background work is working, not waiting on a human

Amend ADR 0447 §2 ("nothing marks that a period lapsed") and ADR 0471's
policy capacity. When `background_grace` lapses, hitl-run sets `@waiting=turn`
and now also a hidden session option `@bgwork`, in the one tmux call that unsets
`@grace`. The last Stop left background work pending, and nobody has answered
since. `session.Info.Background` reads it, only while the bit is `turn`.

Every edge that ends the state clears it, through the hook's existing grace
edge: `UserPromptSubmit`, a `Stop` with nothing pending, a `StopFailure`, and a
`Stop` with pending work (a new period starts with the bit unset). A spawned or
respawned pane unsets it with `@grace` (`unmarkArgs`). `PermissionRequest`,
elicitations and tool runs leave it, as they leave `@grace`. It lives in tmux, so
an engine restart keeps it. A session stamped by an older binary has no option
and reads as before.

The loop calls such a session `backgroundWait`: a live `turn` with `@bgwork`, no
armed Auto-exit, no Closing and no decision label. It is working: `policySplit`
counts it in `Working` (a pool slot, its command uses the machine) and not in
`Waiting`, so it no longer fills `max_waiting` (`waiting-sessions-full`), and
`noticeTurns` records no awaiting-decision for it. `ps --stages` gives it status
`running`, cause `background-work-pending` (with `:autolaunched`), not
`turn-ended-no-closing-line`. `watch` reports it as `progression.stalled`, cause
`background-work-too-long`, once it has sat `max_turn_minutes` from the turn's
end (`@turnat`, else the first tick that saw it), so a dead or forgotten command
is not hidden; no new setting. With `max_turn_minutes` below 1 it is never
reported.

A human wait is unchanged: a prompt up (`ask`) whatever work is pending, and a
turn carrying the decision label, stay idle-waiting, counted by `max_waiting`
and stalled by the usual rule. The TUI still shows "your turn" for a lapsed
session, as ADR 0447 decided, so a dev server left running cannot hide a
question (`humanWait` reads `@waiting` only).
