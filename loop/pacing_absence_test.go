package loop

import (
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
)

func TestPacingSurvivesTransientFrontierAbsence(t *testing.T) {
	originalNow := now
	t.Cleanup(func() { now = originalNow })
	clock := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	now = func() time.Time { return clock }
	for _, kind := range []contract.Kind{contract.KindMRWatch, contract.KindLatch} {
		t.Run(string(kind), func(t *testing.T) {
			l := &Loop{LandingPoll: time.Minute, JiraPoll: 15 * time.Minute, GitlabPoll: 2 * time.Minute}
			b := bd.Bead{ID: "poll", Kind: kind, Status: "open", Description: "Watches: jira CLW-1"}
			research := bd.Bead{ID: "research", Kind: contract.KindResearch, Status: "open", Priority: 2}
			stubLoopReads(t, b, research)
			l.stampChecked(b)
			// The ready snapshot may exclude an in-progress check while its
			// completion concurrently records the pacing timestamp.
			l.pruneChecked(nil)
			if !l.paceNotDue(b) {
				t.Fatal("a transient absence erased the poll delay")
			}
			candidates, err := l.candidates([]bd.Bead{b, research}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			picks := selectDispatch(candidates, 5, 4, nil)
			if len(picks) != 1 || picks[0].ID != research.ID {
				t.Fatalf("polling consumed the last slot instead of research: %v", bd.IDs(picks))
			}
			if kind == contract.KindMRWatch {
				clock = clock.Add(time.Minute)
				if l.paceNotDue(b) {
					t.Fatal("longer retention extended the MR watch's own poll interval")
				}
			}
			clock = clock.Add(16 * time.Minute)
			l.pruneChecked(nil)
			if _, ok := l.checked[b.ID]; ok {
				t.Fatal("expired absent bead retained its pacing timestamp")
			}
			if l.paceNotDue(b) {
				t.Fatal("expired polling delay still holds the bead")
			}
		})
	}
}

func TestZeroPollIntervalsDoNotRetainAbsentStamps(t *testing.T) {
	l := &Loop{}
	b := bd.Bead{ID: "poll", Kind: contract.KindMRWatch}
	l.stampChecked(b)
	l.pruneChecked(nil)
	if len(l.checked) != 0 || l.paceNotDue(b) {
		t.Fatal("zero polling intervals retained or paced an absent bead")
	}
}
