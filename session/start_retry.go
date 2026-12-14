package session

import (
	"fmt"

	"jayulabs.org/mugicrew/bd"
)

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
