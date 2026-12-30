package loop

import (
	"errors"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/liveness"
)

// A blocks edge added after the tick's ready read stops the launch before the claim, and a
// failed read claims nothing. A Checkpoint is not asked: Readmit admits it under a hold.
func TestDispatchRechecksBlockersBeforeTheClaim(t *testing.T) {
	oClaim, oOpen := claimBead, openBlockers
	t.Cleanup(func() { claimBead, openBlockers = oClaim, oOpen })
	blocker := []bd.Bead{{ID: "mc-first", Status: "in_progress"}}
	for name, tc := range map[string]struct {
		kind contract.Kind
		open []bd.Bead
		err  error
		want bool
	}{
		"free critique":      {contract.KindCritique, nil, nil, true},
		"blocked critique":   {contract.KindCritique, blocker, nil, false},
		"blocked build":      {contract.KindBuild, blocker, nil, false},
		"unreadable build":   {contract.KindBuild, nil, errors.New("bd: boom"), false},
		"blocked checkpoint": {contract.KindCheckpoint, blocker, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			b := bd.Bead{ID: "mc-x", Kind: tc.kind, Status: "open"}
			claimed := false
			openBlockers = func(string) ([]bd.Bead, error) { return tc.open, tc.err }
			claimBead = func(bd.Bead) (*liveness.Hold, error) {
				claimed = true
				return nil, errors.New("stop")
			}
			(&Loop{Crew: map[string]contract.Crewmate{ownerOf(b): idleCrew{}}}).dispatch(b)
			if claimed != tc.want {
				t.Errorf("claimed = %v, want %v", claimed, tc.want)
			}
		})
	}
}
