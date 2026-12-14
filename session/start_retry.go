package session

import (
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/bd"
)

func codexStartupPane(sock, pane string) (string, bool) {
	const state = `#{session_attached}/#{pane_dead}/#{pane_in_mode}/#{window_panes}/#{@resumed}/#{@closing}/#{@waiting}`
	if sock == "" || pane == "" {
		return "", false
	}
	out, err := codexPaneOutput(sock, "display-message", "-p", "-t", pane, state,
		";", "capture-pane", "-J", "-p", "-t", pane, "-S", "-4")
	status, screen, ok := strings.Cut(string(out), "\n")
	return screen, err == nil && ok && status == "0/0/0/1///"
}

// CheckStartRetry confirms the original claim still owns the same launch.
// An unconfirmed claim or a pause leaves the failed startup as it stands.
func CheckStartRetry(id, token string) error {
	if token == "" {
		return fmt.Errorf("startup retry refused: no claim token for %s", id)
	}
	b, err := bd.Show(id)
	if err != nil {
		return err
	}
	if b.Status != "in_progress" || bd.ClaimTokenOf(b) != token {
		return fmt.Errorf("startup retry refused: claim on %s changed", id)
	}
	if bd.Paused(b) {
		return fmt.Errorf("startup retry refused: %s is paused", id)
	}
	ancestor, err := bd.PausedAncestor(b, bd.Show)
	if err != nil {
		return err
	}
	if ancestor != "" {
		return fmt.Errorf("startup retry refused: ancestor %s is paused", ancestor)
	}
	return nil
}
