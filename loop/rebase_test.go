package loop

import (
	"errors"
	"slices"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/jira"
	"jayulabs.org/mugicrew/nami"
	"jayulabs.org/mugicrew/rebase"
	"jayulabs.org/mugicrew/session"
)

func TestAutomaticRebaseTargets(t *testing.T) {
	cp := mk("cp", contract.KindCheckpoint, "open")
	b := child(cp, "build", contract.KindBuild, "open")
	other := mk("other", contract.KindCheckpoint, "closed")
	v := fakeView{beads: map[string]bd.Bead{"cp": cp, "other": other}, tips: map[string]string{"cp": "tip"}, landed: map[string]Trailer{"other": {Landed: true, Sha: "needed"}}, blockers: map[string][]Blocker{"build": {blk(other)}}}
	e := ProgressionEnv{Policy: Progression{Enabled: true, AutoRebase: true, MaxPriority: 2}, Open: v.beads}
	if tip, req := rebaseTarget(b, e, v, ""); tip != "tip" || !slices.Equal(req, []string{"needed"}) {
		t.Fatal(tip, req)
	}
	v.blockers = nil
	b.Kind = contract.KindCritique
	b.Labels = []string{"paused:behind-mainline"}
	check := func(want bool) {
		t.Helper()
		tip, _ := rebaseTarget(b, e, v, "")
		if (tip != "") != want {
			t.Fatalf("tip %q want eligible %v", tip, want)
		}
	}
	check(true)
	for _, labels := range [][]string{{"paused:not-built"}, {"paused:behind-mainline", "paused:manual"}, nil} {
		x := b
		x.Labels = labels
		if tip, _ := rebaseTarget(x, e, v, ""); tip != "" {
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
	tick := func() { h.l.rebaseBehind(nil, []bd.Bead{cp, b, b}, nil, v, nil) }
	tick()
	if !bd.Paused(h.g.Bead(b.ID)) {
		t.Fatal("default policy lifted pause")
	}
	writeLocal(t, ".", "[progression]\nenabled=true\nauto_rebase=true\n")
	// Even with two eligible checkpoints, the tick can file only one request.
	next := cp
	next.ID = "mc-next"
	other := child(next, "mc-next.1", contract.KindBuild, "open")
	other.Labels = b.Labels
	h.g.Seed(next, other)
	run("branch", "checkpoint/"+next.ID, tip)
	v.beads[next.ID], v.tips[next.ID] = next, tip
	for want := range 2 {
		h.l.rebaseBehind(nil, []bd.Bead{cp, b, next, other}, nil, v, nil)
		if kids, err := bd.ChildrenOfKind(next.ID, contract.KindConflict); err != nil || len(kids) != want {
			t.Fatalf("second checkpoint after tick %d: %v, %v", want+1, kids, err)
		}
	}
	kids, err := bd.ChildrenOfKind(cp.ID, contract.KindConflict)
	if err != nil || len(kids) != 1 {
		t.Fatalf("children: %+v, %v", kids, err)
	}
	got := h.g.Bead(b.ID)
	if bd.Paused(got) || !slices.Contains(got.BlockedBy, kids[0].ID) {
		t.Fatalf("member %+v", got)
	}
}

func TestRecoveryPrefersDeliveredRepair(t *testing.T) {
	tk := recoveryTicket()
	tk.Idle = ""
	fix := mk("fix", contract.KindCheckpoint, "closed")
	fix.CloseReason = "landed: sha"
	a, b := mk("a", contract.KindCheckpoint, "open"), mk("b", contract.KindCheckpoint, "open")
	one := child(a, "a.1", contract.KindBuild, "open")
	one.Labels = []string{"paused:not-built"}
	one.Metadata = bd.Meta{session.HoldKey: []byte(`{"Reason":"technical-repair","Repair":"fix"}`)}
	two := one
	two.ID, two.Parent = "b.1", b.ID
	open := []bd.Bead{a, b, one, two}
	newProg(t, policyOn+"auto_rebase = true\n", open...)
	v := fakeView{beads: idleMap(append(open, fix)), tips: map[string]string{"a": "old", "b": "new"},
		landed: map[string]Trailer{"fix": {Landed: true, Sha: "sha"}}, contains: map[string]bool{"sha@new": true}}
	prior := newLiveView
	t.Cleanup(func() { newLiveView = prior })
	newLiveView = func(func() *git.EffortSet, ...[]bd.Bead) View { return v }
	previous := SprintBoard{}
	for i, want := range []string{"", one.ID, two.ID, two.ID} {
		stages := map[string]Observation{one.ID: {Ticket: tk.Key}, two.ID: {Ticket: tk.Key}}
		v.contains["sha@new"] = i >= 2
		next := SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{tk}, Stages: stages}
		next.observeRecovery(previous, idleMap(open))
		if got := next.Recovery[tk.Key].Build; got != want {
			t.Fatalf("poll %d selected %q, want %q", i, got, want)
		}
		previous = next
	}
}

func TestRecoveryRequestsRepairRebaseBeforeRetry(t *testing.T) {
	tk := recoveryTicket()
	tk.Idle = ""
	ini := mk("xx-1", contract.KindInitiative, "open")
	ini.ExternalRef = "jira-" + tk.Key
	cp := child(ini, "xx-1.1", contract.KindCheckpoint, "open")
	cp.Container = true
	b := child(cp, "xx-1.1.1", contract.KindBuild, "open")
	b.Labels = []string{"paused:not-built"}
	signal := mk("xx-2", contract.KindSignal, "closed")
	spec := mk("xx-3", contract.KindSpec, "closed")
	fix := mk("xx-4", contract.KindCheckpoint, "closed")
	spec.CausedBy, fix.CausedBy = signal.ID, spec.ID
	h := newProg(t, policyOn, ini, cp, bdtest.Claimed(b), signal, spec)
	// Use real ancestry and trailers in newProg's disposable repository.
	priorHead, priorBase := headOf, landedBase
	headOf, landedBase = git.Head, git.LandedBase
	t.Cleanup(func() { headOf, landedBase = priorHead, priorBase })
	if err := bd.SetMetadataUnder(b.ID, session.HoldKey, session.BuildHold{Reason: "technical-repair", Repair: signal.ID}, bd.UnderClaim(b.ID)); err != nil {
		t.Fatal(err)
	}
	b.Metadata = h.g.Bead(b.ID).Metadata
	h.g.Seed(b)
	run := func(args ...string) { t.Helper(); projecttest.Git(t, ".", args...) }
	run("config", "user.email", "loop@example.test")
	run("config", "user.name", "loop")
	run("checkout", "-B", "main")
	run("commit", "--allow-empty", "-m", "old consumer")
	branch := "checkpoint/" + cp.ID
	run("branch", branch)
	run("commit", "--allow-empty", "-m", "landed repair", "-m", git.TrailerFor(string(fix.Kind), fix.ID))
	old, err := git.Head(branch)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := git.Head("main")
	if err != nil {
		t.Fatal(err)
	}
	fix.CloseReason = bd.LandedReason + " " + sha
	h.g.Seed(fix)
	open := []bd.Bead{ini, cp, b}
	l := h.l
	l.CommonDir = ".git"
	l.sprint.board.At = time.Now().Add(-time.Minute)
	poll := func() Recovery {
		next := SprintBoard{At: l.sprint.board.At.Add(time.Second), Tickets: []jira.SprintTicket{tk},
			Stages: map[string]Observation{b.ID: {Ticket: tk.Key, Cause: "paused:not-built"}}}
		next.observeRecovery(l.sprint.board, idleMap(open))
		l.sprint.board = next
		return next.Recovery[tk.Key]
	}
	poll()
	if poll().Build != "" {
		t.Fatal("rebase was not opted in")
	}
	writeLocal(t, ".", "[progression]\nenabled=true\nauto_rebase=true\n")
	if first := poll(); first.Confirmed || first.Build != b.ID {
		t.Fatal("expected one observation without a blocks edge", first)
	}
	b.BlockedBy = []string{fix.ID} // the same proof with a closed blocks edge
	open[2] = b
	h.g.Seed(b)
	r := poll()
	if !r.Confirmed || r.Tip != old {
		t.Fatalf("landed repair missing from the consumer was ignored: %+v", r)
	}
	check := func(want int) {
		t.Helper()
		kids, err := bd.ChildrenOfKind(cp.ID, contract.KindConflict)
		if err != nil || len(kids) != want || !bd.Paused(h.g.Bead(b.ID)) || h.g.Bead(b.ID).HasLabel("sprint:retried") {
			t.Fatalf("conflicts=%v err=%v, want %d and no retry", kids, err, want)
		}
	}
	check(0) // still awaiting the delivery check
	res := recoveryResult{tk.Key, r.Episode, "unenrolled"}
	// New information invalidates the same delivery response.
	for _, change := range []string{"manual", "stale", "owner", "MR", "tip"} {
		wait := child(ini, "held", contract.KindBuild, "open")
		switch change {
		case "manual":
			wait.Labels = []string{"paused:manual"}
		case "stale":
			l.sprint.board.GraphError = true
		case "owner":
			l.sprint.board.Tickets[0].Owner = "other"
		case "MR":
			l.sprint.board.Tickets[0].MRs = []string{"!1"}
		case "tip":
			run("branch", "-f", branch, sha)
		}
		if req := l.finishRecovery(res, append(open, wait)); req != nil {
			t.Fatalf("%s did not invalidate request", change)
		}
		check(0)
		l.sprint.board.GraphError, l.sprint.board.Tickets[0], l.sprint.board.Recovery[tk.Key] = false, tk, r
	}
	run("branch", "-f", branch, old)
	req := l.finishRecovery(res, open)
	if req == nil || req.sha != sha || req.tip != old {
		t.Fatal("expected request pinned to consumer and repair", req)
	}
	l.rebaseBehind(nil, open, []bd.Bead{child(cp, "other", contract.KindBuild, "open")}, newLiveView(nil, open), req)
	check(0)
	t.Run("bound delivery rechecks after failure", func(t *testing.T) {
		saved := rebase.Real
		t.Cleanup(func() { rebase.Real = saved; l.sprint.board.Recovery[tk.Key] = r; l.checked = nil })
		for _, fail := range []bool{true, false} {
			l.checked = nil
			l.sprint.board.Recovery[tk.Key] = r
			rebase.Real.Strategy = func() (string, error) { return "", errors.New("unavailable") }
			rebase.Real.HasBranch = func(git.Repo, string) bool { return fail }
			l.rebaseBehind(nil, open, nil, newLiveView(nil, open), req)
			got := l.sprint.board.Recovery[tk.Key]
			if fail && (got.Result != "source-unavailable" || got.Attempts != 1) || !fail && got.Result != "check-checkpoint" {
				t.Fatalf("failed read %t left recovery unchanged: %+v", fail, got)
			}
			check(0)
		}
	})
	closed := child(ini, "old", contract.KindBuild, "closed")
	closed.Labels = []string{"paused:manual"}
	h.g.Seed(closed)
	// The delivery response cannot authorize a rebase after a quota hold.
	l.limitedUntil = time.Now().Add(time.Minute)
	l.sprint.checking = make(chan recoveryResult, 1)
	l.sprint.checking <- res
	if err := l.tick(); err != nil {
		t.Fatal(err)
	}
	l.wg.Wait()
	l.limitedUntil = time.Time{}
	check(0)
	// An ordinary behind-mainline request is eligible too, but unlike the
	// verified repair it can be processed next tick without a fresh check.
	ordinary := mk("later", contract.KindCheckpoint, "open")
	ordinary.Container = true
	other := child(ordinary, "later.1", contract.KindBuild, "open")
	other.Labels = []string{"paused:behind-mainline"}
	run("branch", "checkpoint/"+ordinary.ID, old)
	h.g.Seed(ordinary, other)
	l.markChecked("rebase:" + cp.ID) // A recent sibling check cannot consume the repair's turn.
	l.sprint.checking = make(chan recoveryResult, 1)
	l.sprint.checking <- res
	if err := l.tick(); err != nil {
		t.Fatal(err)
	}
	l.wg.Wait()
	check(1)
	if !bd.Paused(h.g.Bead(other.ID)) {
		t.Fatal("also requested an ordinary rebase")
	}
	kids, _ := bd.ChildrenOfKind(cp.ID, contract.KindConflict)
	l.checked = nil // no pacing memory after a restart
	for _, status := range []string{"open", "closed"} {
		h.g.Mutate(kids[0].ID, func(x *bd.Bead) { x.Status = status })
		l.sprint.board.Recovery[tk.Key] = r
		if req := l.finishRecovery(res, open); req != nil {
			t.Fatalf("second request with %s conflict: %+v", status, req)
		}
		check(1)
	}
	run("branch", "-f", branch, sha)
	if poll().Confirmed {
		t.Fatal("new tip must be confirmed separately")
	}
	r = poll()
	l.finishRecovery(recoveryResult{tk.Key, r.Episode, "unenrolled"}, open)
	if fresh := h.g.Bead(b.ID); bd.Paused(fresh) || !fresh.HasLabel("sprint:retried") {
		t.Fatalf("repair reached consumer but retry missing: %+v", r)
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
