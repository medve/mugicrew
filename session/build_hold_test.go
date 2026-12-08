package session

import (
	"errors"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

// The behind-mainline arm that cannot read the Checkpoint is a hold like any other
// Franky writes: the label, one Not built record and one event.
func TestHoldBuildBehindMainlineUnreadableIsOneRecordedHold(t *testing.T) {
	evs := eventlogtest.Capture(t)
	g := bdtest.New(t,
		bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true},
		bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Parent: "ws-cp", Status: "open"})
	repo := t.TempDir()
	projecttest.Git(t, repo, "init", "-b", "main", "--template=")
	t.Chdir(repo)
	prev := containerTip
	t.Cleanup(func() { containerTip = prev })
	containerTip = func(git.Repo, string) (string, error) { return "", errors.New("ref unreadable") }

	err := HoldBuildBehindMainline(g.Bead("ws-b"), "code from mainline is missing")
	if err == nil || !strings.Contains(err.Error(), "could not verify") {
		t.Fatalf("err = %v", err)
	}
	b := g.Bead("ws-b")
	if !bd.PausedBy(b, bd.PausedNotBuilt) || !b.HasLabel(bd.VerificationIncompleteLabel) {
		t.Fatalf("hold = %+v", b.Labels)
	}
	cs, _ := bd.Comments("ws-b")
	records := 0
	for _, c := range cs {
		if strings.HasPrefix(c.Text, "Not built:") {
			records++
			for _, want := range []string{"Cause:", "Evidence:", "Attempted:", "Outcome:", "Blocker:", "Next trigger:"} {
				if !strings.Contains(c.Text, want) {
					t.Errorf("record lacks %q: %s", want, c.Text)
				}
			}
		}
	}
	paused := 0
	for _, e := range *evs {
		if e.Name == "effort.paused" {
			paused++
		}
	}
	if records != 1 || paused != 1 {
		t.Fatalf("records = %d, events = %d, want 1 and 1", records, paused)
	}
}
