package loop

import (
	"errors"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

// A Checkpoint verdict reads Children, Landed and the tip once per Container for the
// view's lifetime, however many beads are judged, and calls the supplied effort func at
// most once.
func TestLiveViewMemoisesPerContainer(t *testing.T) {
	g := stubLoopReads(t, bd.Bead{ID: "cp", Kind: contract.KindCheckpoint, Status: "open"})
	oHead := headOf
	t.Cleanup(func() { headOf = oHead })
	var landedReads, tipReads, effortReads int
	landedBase = func(string) (string, error) { landedReads++; return "", git.ErrNotLanded }
	headOf = func(string) (string, error) { tipReads++; return "tip", nil }
	view := newLive(func() *git.EffortSet { effortReads++; return git.NewEffortSet() })

	cp := bd.Bead{ID: "cp", Kind: contract.KindCheckpoint, Status: "open"}
	for range 3 {
		if v, err := Judge(cp, ModeLoop, []bd.Bead{cp}, Inputs{}, view); err != nil || v.Action != ActionReview {
			t.Fatalf("verdict = %+v, %v; want review", v, err)
		}
	}
	kidReads := callsTo(g, "List")
	if kidReads != 1 || landedReads != 1 || tipReads != 1 || effortReads != 1 {
		t.Errorf("reads children/landed/tip/efforts = %d/%d/%d/%d, want 1 each", kidReads, landedReads, tipReads, effortReads)
	}
}

// A tick over many containers reads all their children at once: one bd children costs seconds
// on a large graph, and a handoff waited for one per container.
func TestCandidatesReadsChildrenOfEveryContainerAtOnce(t *testing.T) {
	cp := func(id string) bd.Bead { return bd.Bead{ID: id, Kind: contract.KindCheckpoint, Status: "open"} }
	ready := []bd.Bead{cp("a"), cp("b"), cp("c")}
	build := bd.Bead{ID: "b.1", Parent: "b", Kind: contract.KindBuild, Status: "closed"}
	openBuild := bd.Bead{ID: "c.2", Parent: "c", Kind: contract.KindBuild, Status: "open"}
	run := func(t *testing.T, fail string) (string, int) {
		g := stubLoopReads(t, append([]bd.Bead{build, openBuild}, ready...)...)
		if fail != "" {
			g.FailOn(fail, "*", errors.New("down"))
		}
		out, err := (&Loop{}).candidates(ready, ready, nil)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(bd.IDs(out), ","), callsTo(g, "List")
	}
	batched, reads := run(t, "")
	if reads != 1 {
		t.Errorf("List calls = %d, want 1 for all containers", reads)
	}
	single, reads := run(t, "Skeleton")
	if reads != 3 {
		t.Errorf("List calls after a failed batch = %d, want one per container", reads)
	}
	if batched != single || batched != "a,b" {
		t.Errorf("candidates = %q batched, %q single; want a,b (c has an open Build)", batched, single)
	}
}

func TestChildReads(t *testing.T) {
	ready := []bd.Bead{
		{ID: "cp", Kind: contract.KindCheckpoint},
		{ID: "cp.1", Parent: "cp", Kind: contract.KindCritique},
		{ID: "other.1", Parent: "other", Kind: contract.KindCritique},
		{ID: "x.1", Parent: "x", Kind: contract.KindBuild},
		{ID: "chart", Kind: contract.KindChart},
		{ID: "held", Kind: contract.KindCheckpoint, Labels: []string{"paused:manual"}},
	}
	if got := strings.Join(childReads(ready), ","); got != "cp,other,chart" {
		t.Errorf("childReads = %q, want cp,other,chart", got)
	}
}
