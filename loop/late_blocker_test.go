package loop

import (
	"errors"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/liveness"
)

// A blocks edge added after the tick's ready read stops the launch before the claim, on
// the stage itself or on its Checkpoint unless it only holds the land, and a failed read
// claims nothing. A Checkpoint is not asked: Readmit admits it under a hold.
func TestDispatchRechecksBlockersBeforeTheClaim(t *testing.T) {
	oClaim := claimBead
	t.Cleanup(func() { claimBead = oClaim })
	for name, tc := range map[string]struct {
		kind    contract.Kind
		own, up []string // the stage's and its Checkpoint's blockers
		boom    bool
		want    bool
	}{
		"free critique":            {kind: contract.KindCritique, want: true},
		"blocked critique":         {kind: contract.KindCritique, own: []string{"mc-first"}},
		"blocked build":            {kind: contract.KindBuild, own: []string{"mc-first"}},
		"closed blocker":           {kind: contract.KindBuild, own: []string{"mc-done"}, want: true},
		"unreadable build":         {kind: contract.KindBuild, boom: true},
		"blocked checkpoint":       {kind: contract.KindCheckpoint, own: []string{"mc-first"}, want: true},
		"pivot on the Checkpoint":  {kind: contract.KindBuild, up: []string{"mc-pivot"}},
		"errand on the Checkpoint": {kind: contract.KindBuild, up: []string{"mc-errand"}, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := bd.Bead{ID: "mc-x", Kind: tc.kind, Status: "open", Parent: "mc-cp", BlockedBy: tc.own}
			g := bdtest.New(t, b,
				bd.Bead{ID: "mc-cp", Kind: contract.KindCheckpoint, Status: "open", BlockedBy: tc.up},
				bd.Bead{ID: "mc-first", Kind: contract.KindCritique, Status: "in_progress"},
				bd.Bead{ID: "mc-done", Kind: contract.KindCritique, Status: "closed"},
				bd.Bead{ID: "mc-pivot", Kind: contract.KindPivot, Status: "open"},
				bd.Bead{ID: "mc-errand", Kind: contract.KindErrand, Status: "open"})
			if tc.boom {
				g.FailOn("Edges", "*", errors.New("bd: boom"))
			}
			claimed := false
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
