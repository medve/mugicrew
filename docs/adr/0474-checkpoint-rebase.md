# Opt-in Checkpoint rebase requests

This amends ADR 0262 and ADR 0420 for the loop only. Worker CLI permissions
and Chart filing stay unchanged. The human enables automatic filing through
`progression.auto_rebase` alongside `progression.enabled`.

A missing landed prerequisite or a verified `paused:behind-mainline` report
from Build or Critique can request the existing pinned Conflict. Both stages
use the structured result path in franky/build_result.go. An ordinary
`paused:not-built` is insufficient. Respect scope, priority, blockers and holds.
Skip active publication and busy Checkpoints. Require the base to contain the
identified dependencies. Leave the native review and verification gates intact.

For a technical repair, sprint recovery may pass one request to the same
tick after two healthy observations and a successful delivery check. The
consumer must lack the exact landed repair in its own repository, with no
other missing dependency. Leave `paused:not-built` and the retry allowance
intact until recovery verifies the commit on the consumer's new tip.
Prefer a consumer that can resume immediately. A checked rebase goes first
on its tick so a routine request cannot waste the check. A refusal waits for
changed inputs. Read errors share recovery's existing two-attempt limit.

The loop attempts at most one request per tick. It uses the landing poll
interval for transient failures. An open Conflict or a previous requested
Conflict on the same Checkpoint tip suppresses duplicate work across restarts.
An unchanged failed attempt remains available for diagnosis. The normal
edge-before-release rule links paused members to the rewrite. Only the
behind-mainline label is eligible for release. Record the request in the
Conflict body and in loop.auto_rebase.
