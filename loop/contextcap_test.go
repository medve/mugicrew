package loop

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/liveness"
)

// capFixture seeds a bdtest graph of two Checkpoints, one per context, and Builds under
// them; leaves carry no context: label (ADR 0166), so the cap reads it off the parent. The
// Checkpoints are closed, so they are never in a tick's open list and each read is a bd.Show.
func capFixture(t *testing.T, caps map[string]int) (*bdtest.Fake, map[string]bd.Bead) {
	t.Helper()
	beads := map[string]bd.Bead{
		"cp-a": {ID: "cp-a", Kind: contract.KindCheckpoint, Status: "closed", Labels: []string{"context:corpus"}},
		"cp-b": {ID: "cp-b", Kind: contract.KindCheckpoint, Status: "closed", Labels: []string{"context:web"}},
		"cp-n": {ID: "cp-n", Kind: contract.KindCheckpoint, Status: "closed"},
	}
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("a%d", i)
		beads[id] = bd.Bead{ID: id, Kind: contract.KindBuild, Status: "open", Parent: "cp-a"}
	}
	beads["b1"] = bd.Bead{ID: "b1", Kind: contract.KindBuild, Status: "open", Parent: "cp-b"}
	beads["n1"] = bd.Bead{ID: "n1", Kind: contract.KindBuild, Status: "open", Parent: "cp-n"}
	var all []bd.Bead
	for _, b := range beads {
		all = append(all, b)
	}
	f := bdtest.New(t, all...)
	oCaps := contextCaps
	t.Cleanup(func() { contextCaps = oCaps })
	contextCaps = func(string) map[string]int { return caps }
	return f, beads
}

func pickIDs(bs []bd.Bead) string { return strings.Join(bd.IDs(bs), ",") }

func showCalls(f *bdtest.Fake) (n int) { return callsTo(f, "Show") }

// max_afk = 1 admits one effort per context and falls through to the next
// context's candidate without spending the pool slot on the refused ones.
func TestContextCapLimitsPicksPerContext(t *testing.T) {
	_, b := capFixture(t, map[string]int{"corpus": 1})
	cands := []bd.Bead{b["a1"], b["a2"], b["b1"], b["a3"], b["n1"]}
	cc := newContextCap(nil, nil)
	if got := pickIDs(selectDispatchCapped(cands, 5, 0, nil, cc)); got != "a1,b1,n1" {
		t.Fatalf("picked %q, want a1,b1,n1 (one corpus effort; other contexts uncapped)", got)
	}
	if len(cc.refused) != 2 || cc.refused["a2"].name != "corpus" || cc.refused["a3"].name != "corpus" {
		t.Errorf("refused = %+v, want a2 and a3 on corpus", cc.refused)
	}
}

// An effort already running in the context holds the cap, and the pool still binds first.
func TestContextCapCountsRunningEfforts(t *testing.T) {
	_, b := capFixture(t, map[string]int{"corpus": 2})
	run := b["a1"]
	run.Status = "in_progress"
	cc := newContextCap([]bd.Bead{run, b["b1"]}, nil)
	if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a2"], b["a3"], b["b1"]}, 5, 2, nil, cc)); got != "a2,b1" {
		t.Fatalf("picked %q, want a2,b1: corpus has 1 running + cap 2", got)
	}
	cc = newContextCap(nil, nil)
	if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a1"], b["b1"]}, 1, 0, nil, cc)); got != "a1" {
		t.Fatalf("picked %q, want a1 (pool of 1)", got)
	}
}

// With no max_afk the dispatch is exactly selectDispatch and no bead is read.
func TestContextCapAbsentReadsNothing(t *testing.T) {
	f, b := capFixture(t, nil)
	if cc := newContextCap([]bd.Bead{b["a1"]}, nil); cc != nil {
		t.Fatalf("newContextCap = %+v, want nil", cc)
	}
	if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a1"], b["a2"]}, 5, 0, nil, nil)); got != "a1,a2" {
		t.Fatalf("picked %q, want a1,a2", got)
	}
	if n := showCalls(f); n != 0 {
		t.Errorf("%d bd.Show reads with no cap configured", n)
	}
}

// The cap counts and holds only Build, Critique and Conflict: a Landing, a Rollback, an MR
// Watch, a Latch, a Review, a Research and the rest run no worker that waits on the test slot.
func TestContextCapIgnoresOtherKinds(t *testing.T) {
	_, b := capFixture(t, map[string]int{"corpus": 1})
	run := b["a1"]
	run.Status = "in_progress"
	for _, k := range []contract.Kind{contract.KindLanding, contract.KindRollback, contract.KindMRWatch, contract.KindLatch,
		contract.KindReview, contract.KindForgeReview, contract.KindResearch, contract.KindApproval} {
		c := bd.Bead{ID: "c-" + string(k), Kind: k, Status: "open", Parent: "cp-a"}
		cc := newContextCap([]bd.Bead{run}, nil)
		if got := pickIDs(selectDispatchCapped([]bd.Bead{c}, 5, 1, nil, cc)); got != c.ID {
			t.Errorf("%s held by the cap: picked %q", k, got)
		}
		// and a running one of that kind takes no slot of the cap
		other := c
		other.Status = "in_progress"
		cc = newContextCap([]bd.Bead{other}, nil)
		if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a2"]}, 5, 1, nil, cc)); got != "a2" {
			t.Errorf("running %s counted against the cap: picked %q", k, got)
		}
	}
	for _, k := range []contract.Kind{contract.KindCritique, contract.KindConflict} {
		c := bd.Bead{ID: "c-" + string(k), Kind: k, Status: "open", Parent: "cp-a"}
		cc := newContextCap([]bd.Bead{run}, nil)
		if got := pickIDs(selectDispatchCapped([]bd.Bead{c}, 5, 1, nil, cc)); got != "" {
			t.Errorf("%s not held by the cap: picked %q", k, got)
		}
	}
}

// Ancestors come from the tick's open list and cost no read; one missing from it is read
// once per ancestor id, however many siblings sit under it. A quiet tick reads nothing.
func TestContextCapReadsScaleWithAncestors(t *testing.T) {
	f, b := capFixture(t, map[string]int{"corpus": 1})
	var cands []bd.Bead
	for i := 0; i < 20; i++ {
		cands = append(cands, bd.Bead{ID: fmt.Sprintf("x%d", i), Kind: contract.KindBuild, Status: "open", Parent: "cp-a"})
	}
	var running []bd.Bead
	for i := 0; i < 4; i++ {
		running = append(running, bd.Bead{ID: fmt.Sprintf("r%d", i), Kind: contract.KindBuild, Status: "in_progress", Parent: "cp-b"})
	}
	cc := newContextCap(running, nil)
	selectDispatchCapped(cands, 5, 0, nil, cc)
	if n := showCalls(f); n != 2 {
		t.Errorf("%d bd.Show reads for 24 beads under 2 Checkpoints, want 2 (one per ancestor id)", n)
	}

	f2, b2 := capFixture(t, map[string]int{"corpus": 1})
	open := []bd.Bead{b2["cp-a"], b2["cp-b"]}
	open[0].Status, open[1].Status = "open", "open"
	cc = newContextCap(running, open)
	selectDispatchCapped(append(cands, b2["b1"]), 5, 0, nil, cc)
	if n := showCalls(f2); n != 0 {
		t.Errorf("%d bd.Show reads with every ancestor in the open list, want 0", n)
	}
	_ = b
}

// A running effort whose ancestor cannot be read counts against every capped context, so a
// transient read failure never admits one effort too many; the failed read is cached for the tick.
func TestContextCapUnreadableAncestorOfRunningCountsConservatively(t *testing.T) {
	f, b := capFixture(t, map[string]int{"corpus": 1})
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	f.FailOn("Show", "cp-b", errors.New("bd show: dolt busy"))
	run := bd.Bead{ID: "r1", Kind: contract.KindBuild, Status: "in_progress", Parent: "cp-b"}
	cc := newContextCap([]bd.Bead{run}, nil)
	if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a1"]}, 5, 1, nil, cc)); got != "" {
		t.Errorf("picked %q: an unplaceable running effort must hold the capped corpus slot", got)
	}
	if !strings.Contains(buf.String(), "context.unresolved") || !strings.Contains(buf.String(), "bead=r1") {
		t.Errorf("no context.unresolved event naming r1:\n%s", buf.String())
	}
}

// A persistently unreadable ancestor is read once per tick, however many candidates sit under it.
func TestContextCapCachesFailedAncestorReads(t *testing.T) {
	f, _ := capFixture(t, map[string]int{"corpus": 1})
	f.FailOn("Show", "cp-a", errors.New("bd show: dolt busy"))
	var cands []bd.Bead
	for i := 0; i < 20; i++ {
		cands = append(cands, bd.Bead{ID: fmt.Sprintf("x%d", i), Kind: contract.KindBuild, Status: "open", Parent: "cp-a"})
	}
	cc := newContextCap(nil, nil)
	if got := selectDispatchCapped(cands, 50, 0, nil, cc); len(got) != 20 {
		t.Errorf("picked %d, want all 20 (unplaceable candidates are not held)", len(got))
	}
	if n := showCalls(f); n != 1 {
		t.Errorf("%d bd.Show calls for one unreadable ancestor, want 1", n)
	}
}

// A candidate whose context cannot be read is not held: the cap never holds what it cannot place.
func TestContextCapUnreadableAncestorOfCandidateIsNotHeld(t *testing.T) {
	_, _ = capFixture(t, map[string]int{"corpus": 1})
	orphan := bd.Bead{ID: "o1", Kind: contract.KindBuild, Parent: "gone"}
	cc := newContextCap(nil, nil)
	if got := pickIDs(selectDispatchCapped([]bd.Bead{orphan, orphan}, 9, 0, nil, cc)); got != "o1,o1" {
		t.Fatalf("picked %q", got)
	}
}

// running is the AFK beads that hold a slot: an orphaned claim and a HITL bead count none.
func TestCapRunningExcludesOrphanedAndHITL(t *testing.T) {
	_, b := capFixture(t, map[string]int{"corpus": 1})
	live, orphan := b["a1"], b["a2"]
	live.Status, orphan.Status = "in_progress", "in_progress"
	hitl := bd.Bead{ID: "s1", Kind: contract.KindSignal, Status: "in_progress", Parent: "cp-a"}
	got := capRunning([]bd.Bead{live, orphan, hitl}, map[string]bool{"a2": true})
	if pickIDs(got) != "a1" {
		t.Fatalf("capRunning = %v, want only the live AFK a1", bd.IDs(got))
	}
	if cc := newContextCap(capRunning([]bd.Bead{orphan, hitl}, map[string]bool{"a2": true}), nil); cc.used["corpus"] != 0 {
		t.Errorf("an orphaned or HITL bead held a corpus slot: %v", cc.used)
	}
}

// The tick dispatches through the cap: of two ready corpus Builds under max_afk = 1, one is claimed.
func TestTickAppliesTheContextCap(t *testing.T) {
	oClaim, oRun, oOrph, oTrees, oDecl, oCaps := claimBead, runEffort, readOrphans, effortTrees, declaredContexts, contextCaps
	effortTrees = func() (map[string]string, bool) { return nil, true }
	t.Cleanup(func() {
		effortTrees, declaredContexts, contextCaps = oTrees, oDecl, oCaps
		claimBead, runEffort, readOrphans = oClaim, oRun, oOrph
	})
	readOrphans = func([]liveness.Effort, []int) map[string]bool { return nil }
	declaredContexts = func(string) map[string]string { return map[string]string{"corpus": "corpus"} }
	k := bd.Bead{ID: "k", Kind: contract.KindCheckpoint, Status: "open", Labels: []string{"context:corpus"}}
	b1 := bd.Bead{ID: "b1", Kind: contract.KindBuild, Status: "open", Parent: "k"}
	b2 := bd.Bead{ID: "b2", Kind: contract.KindBuild, Status: "open", Parent: "k"}
	stubLoopReads(t, k, b1, b2)
	var claimed []string
	claimBead = func(b bd.Bead) (*liveness.Hold, error) {
		claimed = append(claimed, b.ID)
		return nil, errors.New("stop")
	}
	run := func(caps map[string]int) []string {
		claimed = nil
		contextCaps = func(string) map[string]int { return caps }
		l := &Loop{Crew: map[string]contract.Crewmate{"franky": nil}}
		if err := l.tick(); err != nil {
			t.Fatal(err)
		}
		l.wg.Wait()
		return claimed
	}
	if got := run(nil); len(got) != 2 {
		t.Fatalf("with no cap claimed %v, want both Builds", got)
	}
	if got := run(map[string]int{"corpus": 1}); len(got) != 1 {
		t.Fatalf("claimed %v, want exactly one corpus Build under max_afk = 1", got)
	}
}

// The wait is one progression.waiting naming the full context, logged once per change, and
// a tick that never reaches the bead (the pool is full) does not forget it.
func TestContextCapWaitEventOncePerChange(t *testing.T) {
	_, b := capFixture(t, map[string]int{"corpus": 1})
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	l := &Loop{}
	run := b["a1"]
	run.Status = "in_progress"
	tick := func(cands, running []bd.Bead, pool, inflight int) {
		cc := newContextCap(running, nil)
		selectDispatchCapped(cands, pool, inflight, nil, cc)
		l.noteContextWaits(cc, cands)
	}
	waiting := func() int { return strings.Count(buf.String(), "progression.waiting") }
	tick([]bd.Bead{b["a2"]}, []bd.Bead{run}, 2, 1)          // refused by the cap: event
	tick([]bd.Bead{b["b1"], b["a2"]}, []bd.Bead{run}, 2, 1) // b1 fills the pool; a2 is not reached
	tick([]bd.Bead{b["a2"]}, []bd.Bead{run}, 2, 1)          // refused again, same context
	if n := waiting(); n != 1 {
		t.Fatalf("%d progression.waiting events over three ticks of one unchanged wait, want 1:\n%s", n, buf.String())
	}
	for _, want := range []string{"bead=a2", "cause=context-afk-full", "holders=corpus", "status=provider-or-resource-wait"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("event lacks %q:\n%s", want, buf.String())
		}
	}
	tick([]bd.Bead{b["a2"]}, nil, 2, 0)            // nothing runs: a2 is admitted and forgotten
	tick([]bd.Bead{b["a2"]}, []bd.Bead{run}, 2, 1) // waits again: a fresh event
	if n := waiting(); n != 2 {
		t.Fatalf("%d events after the wait cleared and returned, want 2", n)
	}
	tick(nil, []bd.Bead{run}, 2, 1) // the bead left the candidates: forgotten
	if len(l.ctxWaits) != 0 {
		t.Errorf("ctxWaits = %v, want none once a2 is no candidate", l.ctxWaits)
	}
}

// max_afk reads from both layers' [context.*] table; a bad value leaves that context uncapped.
func TestContextCapsConfig(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "[context.a]\npath = \"a\"\nmax_afk = 2\n[context.b]\npath = \"b\"\nmax_afk = 0\n[context.c]\npath = \"c\"\nmax_afk = \"x\"\n[context.d]\npath = \"d\"\n")
	got := cfglayer.ContextCaps(root)
	if len(got) != 1 || got["a"] != 2 {
		t.Fatalf("ContextCaps = %v, want only a=2", got)
	}
	if cs := cfglayer.Contexts(root); len(cs) != 4 {
		t.Errorf("max_afk must not disturb the context declarations: %v", cs)
	}
}

// Through the real tick, an orphaned claimed corpus Build holds no cap slot.
func TestTickOrphanedClaimHoldsNoCapSlot(t *testing.T) {
	oClaim, oRun, oOrph, oTrees, oDecl, oCaps := claimBead, runEffort, readOrphans, effortTrees, declaredContexts, contextCaps
	effortTrees = func() (map[string]string, bool) { return nil, true }
	t.Cleanup(func() {
		effortTrees, declaredContexts, contextCaps = oTrees, oDecl, oCaps
		claimBead, runEffort, readOrphans = oClaim, oRun, oOrph
	})
	readOrphans = func([]liveness.Effort, []int) map[string]bool { return map[string]bool{"r1": true} }
	declaredContexts = func(string) map[string]string { return map[string]string{"corpus": "corpus"} }
	contextCaps = func(string) map[string]int { return map[string]int{"corpus": 1} }
	k := bd.Bead{ID: "k", Kind: contract.KindCheckpoint, Status: "open", Labels: []string{"context:corpus"}}
	r1 := bd.Bead{ID: "r1", Kind: contract.KindBuild, Status: "in_progress", Assignee: "gone", Parent: "k"}
	b1 := bd.Bead{ID: "b1", Kind: contract.KindBuild, Status: "open", Parent: "k"}
	stubLoopReads(t, k, r1, b1)
	var claimed []string
	claimBead = func(b bd.Bead) (*liveness.Hold, error) {
		claimed = append(claimed, b.ID)
		return nil, errors.New("stop")
	}
	l := &Loop{Crew: map[string]contract.Crewmate{"franky": nil}}
	if err := l.tick(); err != nil {
		t.Fatal(err)
	}
	l.wg.Wait()
	if len(claimed) != 1 || claimed[0] != "b1" {
		t.Errorf("claimed %v, want b1: an orphaned claim must not hold the corpus slot", claimed)
	}
}

func TestAdmissionReasonsDoNotChangeSelection(t *testing.T) {
	_, b := capFixture(t, map[string]int{"corpus": 2})
	w := bd.Bead{ID: "watch", Kind: contract.KindMRWatch, Status: "open"}
	cands := []bd.Bead{b["a1"], b["a2"], b["a3"], w, b["b1"]}
	l := &Loop{}
	for range 2 {
		cc := newContextCap(nil, nil)
		reasons := map[string]string{}
		picked := selectTracked(cands, 4, 1, nil, cc, reasons)
		if pickIDs(picked) != "a1,a2,watch" || reasons["a3"] != "context" || reasons["b1"] != "pool" {
			t.Fatal(pickIDs(picked), reasons)
		}
		l.noteAdmission(time.Unix(100, 0), cands, cands, reasons, map[string]bool{"a1": true, "watch": true}, 3, cc)
		if l.admission["a2"].reason != "policy" || l.admission["watch"].reason != "dispatch" {
			t.Fatal(l.admission)
		}
	}
	reasons := map[string]string{"a1": "quota"}
	l.noteAdmission(time.Unix(100, 0), cands[:1], cands, reasons, nil, 4, nil)
	if len(l.admission) != 1 || l.admission["a1"].reason != "quota" {
		t.Fatal(l.admission)
	}
	if got := pickIDs(selectTracked(cands, 4, 0, nil, newContextCap(nil, nil), map[string]string{})); got != "a1,a2,watch,b1" {
		t.Fatal(got)
	}
}

func TestTimedAdmissionWithAndWithoutWatch(t *testing.T) {
	_, b := capFixture(t, map[string]int{"corpus": 2})
	watch := bd.Bead{ID: "watch", Kind: contract.KindMRWatch, Status: "open"}
	locked := bd.Bead{ID: "locked", Kind: contract.KindCheckpoint}
	start := time.Unix(100, 0).UTC()
	var buf bytes.Buffer
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	for _, poll := range []bool{false, true} {
		l := &Loop{}
		now := start
		for n := range 2 {
			running := []bd.Bead{b["a1"], b["a2"]}
			if n == 1 {
				running = running[:1]
			}
			cands := []bd.Bead{locked, b["a3"]}
			if poll {
				cands = append(cands, watch)
			}
			reasons := map[string]string{}
			cc := newContextCap(running, nil)
			picked := selectTracked(cands, 4, len(running)+1, map[string]bool{"checkpoint/locked": true}, cc, reasons)
			sent := map[string]bool{}
			for _, x := range picked {
				sent[x.ID] = true
			}
			if reasons["locked"] != "branch" || sent["watch"] != poll || sent["a3"] != (n == 1) || cc.available["a3"] != n {
				t.Fatal(sent, reasons, cc.available)
			}
			candidateAt := now
			now = now.Add(time.Millisecond)
			l.noteAdmission(candidateAt, cands, cands, reasons, sent, 3-len(running), cc)
			if !strings.Contains(buf.String(), candidateAt.Format(time.RFC3339Nano)) {
				t.Fatal("candidate time lost")
			}
			if sent["a3"] && now.Sub(start) != time.Minute+time.Millisecond {
				t.Fatal("poll changed admission")
			}
			now = start.Add(time.Minute)
		}
	}
}
