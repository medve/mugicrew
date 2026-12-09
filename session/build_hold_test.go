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

// A hold whose pause write failed says so: the record must not claim a held bead that
// is not held, and no attention event is logged for a pause that never happened.
func TestHoldBuildRecordsAFailedPauseWrite(t *testing.T) {
	evs := eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"})
	g.FailOn("AddLabels", "ws-b", errors.New("bd down"))
	err := HoldBuild(g.Bead("ws-b"), "retry-exhausted", "local-check", "suite still failing")
	if err == nil || !strings.Contains(err.Error(), "bd down") {
		t.Fatalf("err = %v, want the pause failure joined", err)
	}
	cs, _ := bd.Comments("ws-b")
	if len(cs) != 1 {
		t.Fatalf("records = %d, want 1", len(cs))
	}
	if strings.Contains(cs[0].Text, "Outcome: held as paused:not-built") || !strings.Contains(cs[0].Text, "FAILED") {
		t.Fatalf("record claims a hold that was not written: %s", cs[0].Text)
	}
	for _, e := range *evs {
		if e.Name == "effort.paused" {
			t.Fatal("effort.paused logged for a pause that failed")
		}
	}
}

// An unmapped reason still leaves a complete record, never blank Attempted, Blocker and
// Next trigger lines.
func TestHoldBuildUnmappedReasonStillLeavesAnActionableRecord(t *testing.T) {
	eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"})
	_ = HoldBuild(g.Bead("ws-b"), "brand-new-reason", "some-cause", "something stopped")
	cs, _ := bd.Comments("ws-b")
	if len(cs) != 1 {
		t.Fatalf("records = %d, want 1", len(cs))
	}
	for _, field := range []string{"Attempted:", "Blocker:", "Next trigger:"} {
		line := ""
		for _, l := range strings.Split(cs[0].Text, "\n") {
			if strings.HasPrefix(l, field) {
				line = strings.TrimSpace(strings.TrimPrefix(l, field))
			}
		}
		if line == "" {
			t.Errorf("%s is blank in: %s", field, cs[0].Text)
		}
	}
}

// A written hold is a typed hold error (contract.ErrHeld) with its message unchanged; a hold
// whose pause write failed is not one, so dispatch never publishes for a bead that is not held.
func TestHoldBuildReturnsATypedHoldOnlyWhenWritten(t *testing.T) {
	eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"})
	err := HoldBuild(g.Bead("ws-b"), "retry-exhausted", "local-check", "suite still failing")
	if !errors.Is(err, contract.ErrHeld) || err.Error() != "suite still failing" {
		t.Fatalf("err = %v (held=%v), want the typed hold with its message", err, errors.Is(err, contract.ErrHeld))
	}
	g2 := bdtest.New(t, bd.Bead{ID: "ws-c", Kind: contract.KindBuild, Status: "open"})
	g2.FailOn("AddLabels", "ws-c", errors.New("bd down"))
	if err := HoldBuild(g2.Bead("ws-c"), "retry-exhausted", "x", "y"); errors.Is(err, contract.ErrHeld) {
		t.Errorf("a failed pause write returned a hold: %v", err)
	}
}

// A retained checkout of an unclosed Build is a hold (the bead is paused not-built), so its
// effort's Signal Drafts publish; a closed bead is not held, and a failed pause is not a hold.
func TestRetainBuildTreeReturnsATypedHoldOnlyForAnUnclosedPausedBead(t *testing.T) {
	eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"},
		bd.Bead{ID: "ws-c", Kind: contract.KindBuild, Status: "closed"},
		bd.Bead{ID: "ws-d", Kind: contract.KindBuild, Status: "open"})
	if err := retainBuildTree(g.Bead("ws-b"), "/wt", "/wt", false); !errors.Is(err, contract.ErrHeld) {
		t.Errorf("unclosed Build: err = %v, want a typed hold", err)
	}
	if err := retainBuildTree(g.Bead("ws-c"), "/wt", "/wt", false); err != nil {
		t.Errorf("closed Build: err = %v, want none", err)
	}
	g.FailOn("AddLabels", "ws-d", errors.New("bd down"))
	if err := retainBuildTree(g.Bead("ws-d"), "/wt", "/wt", false); err == nil || errors.Is(err, contract.ErrHeld) {
		t.Errorf("failed pause write: err = %v, want an untyped error", err)
	}
}
