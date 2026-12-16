package loop

import (
	"slices"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/nami"
)

func TestAutomaticRebaseTargets(t *testing.T) {
	cp := mk("cp", contract.KindCheckpoint, "open")
	b := child(cp, "build", contract.KindBuild, "open")
	other := mk("other", contract.KindCheckpoint, "closed")
	v := fakeView{beads: map[string]bd.Bead{"cp": cp, "other": other}, tips: map[string]string{"cp": "tip"}, landed: map[string]Trailer{"other": {Landed: true, Sha: "needed"}}, blockers: map[string][]Blocker{"build": {blk(other)}}}
	e := ProgressionEnv{Policy: Progression{Enabled: true, AutoRebase: true, MaxPriority: 2}, Open: v.beads}
	if tip, req := rebaseTarget(b, e, v); tip != "tip" || !slices.Equal(req, []string{"needed"}) {
		t.Fatal(tip, req)
	}
	v.blockers = nil
	b.Kind = contract.KindCritique
	b.Labels = []string{"paused:behind-mainline"}
	check := func(want bool) {
		t.Helper()
		tip, _ := rebaseTarget(b, e, v)
		if (tip != "") != want {
			t.Fatalf("tip %q want eligible %v", tip, want)
		}
	}
	check(true)
	for _, labels := range [][]string{{"paused:not-built"}, {"paused:behind-mainline", "paused:manual"}, nil} {
		x := b
		x.Labels = labels
		if tip, _ := rebaseTarget(x, e, v); tip != "" {
			t.Fatal(labels)
		}
	}
	e.Policy.Labels = []string{"outside"}
	check(false)
	e.Policy.Labels = nil
	v.beads["cp"] = mk("cp", contract.KindCheckpoint, "open", "paused:manual")
	check(false)
	v.beads["cp"] = cp
	for _, k := range []contract.Kind{contract.KindLanding, contract.KindConflict, contract.KindMRWatch} {
		v.kids = map[string][]bd.Bead{"cp": {child(cp, "kid", k, "open")}}
		check(false)
	}
	v.kids["cp"] = []bd.Bead{{Kind: contract.KindConflict, Status: "closed", Description: nami.RequestedCheckpointBody("cp", "base", "tip")}}
	check(false)
}

func TestLoopRebaseUsesNativeConflictOnce(t *testing.T) {
	cp := mk("mc-cp", contract.KindCheckpoint, "open")
	cp.Container = true
	b := child(cp, "mc-cp.1", contract.KindBuild, "open")
	b.Labels = []string{"paused:behind-mainline"}
	h := newProg(t, "[progression]\nenabled=true\n", cp, b)
	run := func(args ...string) { t.Helper(); projecttest.Git(t, ".", args...) }
	run("config", "user.email", "loop@example.test")
	run("config", "user.name", "loop")
	run("checkout", "-B", "main")
	run("commit", "--allow-empty", "-m", "checkpoint")
	run("branch", "checkpoint/"+cp.ID)
	run("commit", "--allow-empty", "-m", "new mainline")
	tip, err := git.Head("checkpoint/" + cp.ID)
	if err != nil {
		t.Fatal(err)
	}
	v := fakeView{beads: map[string]bd.Bead{cp.ID: cp}, tips: map[string]string{cp.ID: tip}}
	tick := func() { h.l.rebaseBehind(nil, []bd.Bead{cp, b, b}, nil, v) }
	tick()
	if !bd.Paused(h.g.Bead(b.ID)) {
		t.Fatal("default policy lifted pause")
	}
	writeLocal(t, ".", "[progression]\nenabled=true\nauto_rebase=true\n")
	tick()
	tick()
	kids, err := bd.ChildrenOfKind(cp.ID, contract.KindConflict)
	if err != nil || len(kids) != 1 {
		t.Fatalf("children: %+v, %v", kids, err)
	}
	got := h.g.Bead(b.ID)
	if bd.Paused(got) || !slices.Contains(got.BlockedBy, kids[0].ID) {
		t.Fatalf("member %+v", got)
	}
}

func TestRebasePacingDoesNotChangeWatchRetention(t *testing.T) {
	l := &Loop{}
	l.markChecked("rebase:cp")
	l.markChecked("watch")
	l.pruneChecked(nil)
	if len(l.checked) != 1 || l.checked["rebase:cp"].IsZero() {
		t.Fatalf("checked %v", l.checked)
	}
}
