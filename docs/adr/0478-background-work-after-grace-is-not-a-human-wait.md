# ADR 0478: a session whose grace period lapsed on background work is working, for a bounded time

Amend ADR 0447 §2 ("nothing marks that a period lapsed") and ADR 0471's
policy capacity. When `background_grace` lapses, hitl-run sets `@waiting=turn`
and also a hidden session option `@bgwork`, holding the lapse time in unix
nanoseconds, in the one tmux call that unsets `@grace`. The call is guarded
(`if-shell -F '#{@grace}'`), so a hook that cleared the deadline first wins and
the mark is never set after it. The last Stop left background work pending, and
nobody has answered since. `session.Info.Background` reads the option, only
while the bit is `turn`; `BackgroundAt` is the lapse time (zero for a bare mark).
`background_grace = 0` never sets `@grace`, so it never sets the mark: those
sessions stay human waits, counted by `max_waiting`, as before. If
`background_grace` is at least `max_turn_minutes`, the session becomes a human wait as soon as the
grace period lapses.

Every edge that changes the grace clock clears the mark and `@grace`, with
unconditional `set-option -u` in the same hook call, never decided from an
earlier read the clock could overtake: `UserPromptSubmit`, a `Stop` with nothing
pending, a `StopFailure`, and a `Stop` with pending work (a new period starts
with the bit unset). A spawned or respawned pane unsets it with `@grace`
(`unmarkArgs`). `PermissionRequest`, elicitations and tool runs leave it, as
they leave `@grace`. It lives in tmux, so an engine restart keeps it. A session
stamped by an older binary has no option and reads as before.

**The state is bounded.** The loop calls a session `backgroundWait` while a live
`turn` carries the mark, with no armed Auto-exit, no Closing and no decision
label, and its turn ended (`@turnat`, else the lapse time in the mark) less than
`max_turn_minutes` ago. With `max_turn_minutes` below 1 the default (90) applies,
so the state always ends, and a mark with no clock at all is never a background
wait. While it holds it is working, human-launched sessions included: `policySplit`
counts it in `Working` or `other` (a pool slot, its command uses the machine) and
not in `Waiting`, so it does not fill `max_waiting`; `noticeTurns` records no
awaiting-decision; `ps --stages` gives it `running` with `background-work-pending`
(and `:autolaunched`). Past the limit a dead command or a forgotten dev server
falls back to the human wait it would be without the mark: it frees its slot,
counts toward `max_waiting`, reads `turn-ended-no-closing-line`, and is no longer
"explained" on the sprint board.

`watch` reports `progression.stalled` with cause `background-work-too-long`,
once, at that same limit. It keys on the raw mark, not on `backgroundWait`, so
the fall-back does not also produce `turn-ended-without-closing-line` for the
same lapse.

A human wait is unchanged: a prompt up (`ask`) whatever work is pending, and a
turn carrying the decision label, stay idle-waiting, counted by `max_waiting`
and stalled by the usual rule. The TUI still shows "your turn" for a lapsed
session, as ADR 0447 decided, so a dev server left running cannot hide a
question (`humanWait` reads `@waiting` only).
