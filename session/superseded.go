package session

import (
	"fmt"
	"log/slog"
	"slices"

	"jayulabs.org/mugicrew/bd"
)

// Superseded is the session fence (ADR 0470): the session that ran under claim token
// ended, and this re-reads bead id. A different token on it means a newer execution took
// the bead over while the session ran, so the session's result is refused: it records
// session.superseded at Warn and returns an error wrapping bd.ErrSuperseded, and the
// caller applies, publishes and releases nothing. No token, no token on the bead and a
// failed read refuse nothing.
func Superseded(id, token string, attrs []any) error {
	cur, owner, stale := bd.ClaimSuperseded(id, token)
	if !stale {
		return nil
	}
	slog.Warn("session.superseded", append(slices.Clip(attrs), "token", token, "owner", owner, "status", cur.Status, "assignee", cur.Assignee)...)
	return fmt.Errorf("%s: %w (claim %s, now %s)", id, bd.ErrSuperseded, token, owner)
}
