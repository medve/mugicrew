package loop

import (
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/dispatch"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/liveness"
)

type watchCrew struct {
	idleCrew
	read func(watch, parent bd.Bead) error
}

func (c watchCrew) ObserveMRWatch(watch, parent bd.Bead) error { return c.read(watch, parent) }

func TestTickWithPendingLandingAndMRWatch(t *testing.T) {
	for _, tc := range []struct {
		name, parentPause, landingPause, landingStatus, landingMR, watchMR string
		readErr                                                            error
		claimsLanding                                                      bool
		wantReads                                                          int
		wantClaims                                                         []string
	}{
		{name: "active", landingMR: "!7", claimsLanding: true, wantClaims: []string{"ws-land"}},
		{name: "Landing claim denied", landingMR: "!7", wantReads: 1, wantClaims: []string{"ws-land"}},
		{name: "paused Landing", landingPause: bd.PausedUnmet, landingMR: "!7", wantReads: 1},
		{name: "paused parent", parentPause: bd.PausedFailing, landingMR: "!7", wantReads: 1, wantClaims: []string{"ws-land"}},
		{name: "manual parent hold", parentPause: bd.PausedManual, landingMR: "!7"},
		{name: "read fails", landingPause: bd.PausedUnmet, landingMR: "!7", readErr: errors.New("unavailable"), wantReads: 1},
		{name: "different Landing MR", landingMR: "!8", wantReads: 1, wantClaims: []string{"ws-land"}},
		{name: "stale claim", landingStatus: "in_progress", landingMR: "!7", wantReads: 1},
		{name: "Watch missing MR", landingPause: bd.PausedUnmet, landingMR: "!7", watchMR: "missing", wantClaims: []string{"ws-watch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oStrategy, oClaim, oRun := git.LandStrategyName, claimBead, runEffort
			t.Cleanup(func() { git.LandStrategyName, claimBead, runEffort = oStrategy, oClaim, oRun })
			git.LandStrategyName = func() (string, error) { return git.LandStrategyGitlab, nil }
			cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open"}
			land := bd.Bead{ID: "ws-land", Kind: contract.KindLanding, Status: "open", Parent: cp.ID, Description: "MR: " + tc.landingMR}
			w := bd.Bead{ID: "ws-watch", Kind: contract.KindMRWatch, Status: "open", Parent: cp.ID, Description: "MR: !7"}
			if tc.parentPause != "" {
				cp.Labels = []string{"paused:" + tc.parentPause}
			}
			if tc.landingPause != "" {
				land.Labels = []string{"paused:" + tc.landingPause}
			}
			if tc.landingStatus != "" {
				land.Status = tc.landingStatus
			}
			if tc.watchMR == "missing" {
				w.Description = ""
			}
			g := stubLoopReads(t, cp, land, w)
			var claimed []string
			claimBead = func(b bd.Bead) (*liveness.Hold, error) {
				claimed = append(claimed, b.ID)
				if tc.claimsLanding && b.ID == land.ID {
					return nil, nil
				}
				return nil, errors.New("stop before claim")
			}
			runEffort = func(contract.Ctx, contract.Crewmate, bd.Bead, io.Writer, string, dispatch.InflightFunc) (dispatch.Outcome, error) {
				return dispatch.Outcome{}, nil
			}
			reads := 0
			crew := watchCrew{read: func(watch, parent bd.Bead) error {
				reads++
				if watch.ID != w.ID || parent.ID != cp.ID || git.RecordedMR(watch.Description) != 7 {
					t.Errorf("read for Watch %v parent %v", watch, parent)
				}
				return tc.readErr
			}}
			l := &Loop{LandingPoll: time.Hour, Crew: map[string]contract.Crewmate{"jinbe": crew}}
			for i := range 2 {
				claimed = nil
				if err := l.tick(); err != nil {
					t.Fatal(err)
				}
				l.wg.Wait()
				want := tc.wantClaims
				if i == 1 && tc.claimsLanding {
					want = nil // The Landing ran on the first tick and is paced.
				}
				if !slices.Equal(claimed, want) {
					t.Fatalf("claim attempts = %v, want %v", claimed, want)
				}
			}
			if reads != tc.wantReads {
				t.Errorf("status reads = %d, want %d", reads, tc.wantReads)
			}
			if l.paceNotDue(w) {
				t.Fatal("a skipped claim or read-only attempt paced claimed reconciliation")
			}
			if tc.name == "paused Landing" || tc.name == "read fails" {
				land.Status = "closed"
				g.Seed(land)
				claimed = nil
				if err := l.tick(); err != nil {
					t.Fatal(err)
				}
				l.wg.Wait()
				if !slices.Contains(claimed, w.ID) || reads != tc.wantReads {
					t.Errorf("after Landing closes: claim attempts %v, reads %d", claimed, reads)
				}
			}
		})
	}
}

func TestMRWatchStatusReadKeepsLoopNonblocking(t *testing.T) {
	oStrategy := git.LandStrategyName
	t.Cleanup(func() { git.LandStrategyName = oStrategy })
	git.LandStrategyName = func() (string, error) { return git.LandStrategyGitlab, nil }
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open"}
	land := bd.Bead{ID: "ws-land", Kind: contract.KindLanding, Status: "open", Parent: cp.ID, Labels: []string{"paused:unmet"}}
	w1 := bd.Bead{ID: "ws-watch1", Kind: contract.KindMRWatch, Status: "open", Parent: cp.ID, Description: "MR: !7"}
	w2 := bd.Bead{ID: "ws-watch2", Kind: contract.KindMRWatch, Status: "open", Parent: cp.ID, Description: "MR: !8"}
	other := bd.Bead{ID: "ws-other", Kind: contract.KindLatch, Status: "open"}
	known := []bd.Bead{cp, land, w1, w2, other}
	stubLoopReads(t, known...)
	started := make(chan string, 4)
	release := make(chan struct{}, 4)
	crew := watchCrew{read: func(watch, _ bd.Bead) error {
		started <- watch.ID
		<-release
		return nil
	}}
	l := &Loop{LandingPoll: time.Hour, Crew: map[string]contract.Crewmate{"jinbe": crew}}
	t.Cleanup(func() {
		close(release)
		l.wg.Wait()
	})
	check := func() {
		t.Helper()
		got, err := l.candidates([]bd.Bead{w1, w2, other}, known, nil)
		got, checkWatches := l.filterCoveredWatches(got, known)
		checkWatches()
		if err != nil || !slices.Equal(bd.IDs(got), []string{other.ID}) {
			t.Fatalf("candidates during status polling = %v, %v", bd.IDs(got), err)
		}
	}
	awaitRead := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("status read for %q, want %q", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("status read for %q did not start", want)
		}
	}
	check()
	awaitRead(w1.ID)
	check()
	release <- struct{}{}
	l.wg.Wait()
	select {
	case got := <-started:
		t.Fatalf("started another status read while the first was running: %s", got)
	default:
	}
	check()
	awaitRead(w2.ID)
}
