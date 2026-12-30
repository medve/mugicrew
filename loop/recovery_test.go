package loop

import (
	"errors"
	"io"
	"jayulabs.org/mugicrew/dispatch"
	"jayulabs.org/mugicrew/liveness"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/jira"
	"jayulabs.org/mugicrew/session"
)

func recoveryTicket() jira.SprintTicket {
	return jira.SprintTicket{Key: "EX-1", Status: "In Progress", Updated: "2026-12-12T03:14:10.523+0100", Idle: "no-stage"}
}
func recoveryWorkspace(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Chdir(d)
	if err := exec.Command("git", "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(d, ".git", "mugicrew"), 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(d, ".git")
}

func TestRecoveryConfirmation(t *testing.T) {
	key := "EX-1"
	tk := recoveryTicket()
	first := SprintBoard{At: time.Now().Add(-5 * time.Minute), Tickets: []jira.SprintTicket{tk}}
	first.observeRecovery(SprintBoard{}, nil)
	if first.Recovery[key].Confirmed {
		t.Fatal("first poll")
	}
	for _, change := range []string{"ok", "mr", "graph", "outage", "stale", "revision", "stage", "wait", "blocker", "hold", "unassigned", "missing"} {
		next := SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{tk}}
		old := first
		switch change {
		case "mr":
			old.MRError = true
		case "graph":
			next.GraphError = true
		case "outage":
			old.Error = "incomplete"
		case "stale":
			old.At = old.At.Add(-time.Hour)
		case "revision":
			next.Tickets[0].Updated += "x"
		case "stage":
			next.Tickets[0].Idle = "no-active-stage"
		case "wait":
			next.Tickets[0].MRWait = true
		case "blocker":
			next.Tickets[0].BlocksOn = []string{"EX-2"}
		case "hold":
			next.Tickets[0].Status = "On Hold"
		case "unassigned":
			next.Tickets = nil
		case "missing":
			next.Tickets[0].Updated = ""
		}
		next.observeRecovery(old, nil)
		if next.Recovery[key].Confirmed != (change == "ok") {
			t.Errorf("%s: %+v", change, next.Recovery)
		}
	}
}

func TestRecoveryDurableDeliveryCheck(t *testing.T) {
	l := &Loop{CommonDir: recoveryWorkspace(t)}
	tk := recoveryTicket()
	r := Recovery{Episode: episode(tk, nil), Confirmed: true}
	b := SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{tk}, Recovery: map[string]Recovery{tk.Key: r}}
	l.sprint.board = b
	l.sprint.command = []string{"sh", "-ec", `test "$1" = EX-1 && test "$2" = 2026-12-12T03:14:10.523+0100 && test "$3" = ordinary && echo jira_intent_confirmed`, "sprint"}
	if !l.startRecovery(nil) {
		t.Fatal("no bridge")
	}
	l.finishRecovery(<-l.sprint.checking, nil)
	if b.Recovery[tk.Key].Result != "jira_intent_confirmed" || l.startRecovery(nil) {
		t.Fatal(b.Recovery)
	}
	back, err := ReadBoard(l.CommonDir)
	if err != nil || back.Recovery[tk.Key].Result != "jira_intent_confirmed" {
		t.Fatal(back, err)
	}
	l.sprint.board = back
	if l.startRecovery(nil) {
		t.Fatal("delivery check repeated after restart")
	}
}

func TestRecoverySignal(t *testing.T) {
	tk := recoveryTicket()
	ini := bd.Bead{ID: "xx-1", Kind: contract.KindInitiative, ExternalRef: "jira-EX-1", Status: "open", Container: true}
	for _, name := range []string{"bare", "owner", "draft", "manual", "race", "closed", "hidden", "other-owner"} {
		t.Run(name, func(t *testing.T) {
			recoveryWorkspace(t)
			x := ini
			var beads []bd.Bead
			if name != "bare" {
				beads = append(beads, x)
			}
			switch name {
			case "manual":
				beads[0].Labels = []string{"paused:manual"}
			case "closed":
				beads[0].Status = "closed"
			case "other-owner":
				x.ID = "xx-2"
				beads = append(beads, x)
			case "draft", "hidden":
				status := "deferred"
				if name == "hidden" {
					status = "open"
				}
				beads = append(beads, bd.Bead{ID: "xx-1.1", Kind: contract.KindLatch, Parent: ini.ID, Status: status})
			}
			f := bdtest.New(t, beads...)
			open, _ := bd.OpenList()
			id := episode(tk, idleMap(open))
			owner := ini.ID
			if name == "bare" || name == "closed" {
				owner = ""
			}
			if name == "race" {
				f.Mutate(ini.ID, func(x *bd.Bead) { x.Labels = []string{"paused:manual"} })
			}
			result := fileRecovery(tk, id, owner)
			success := name == "bare" || name == "owner"
			if strings.HasPrefix(result, "signal ") != success {
				t.Fatalf("%s %s", name, result)
			}
			if success {
				bid := strings.TrimPrefix(result, "signal ")
				signal, err := bd.Show(bid)
				if err != nil || signal.Parent != owner || signal.Kind != contract.KindSignal {
					t.Fatal(signal, err)
				}
				for _, instruction := range []string{"bounded read-only observation", "existing authorization", "browser observation", "actual result and any gap on this Signal", "required independent post-merge review", "its hand-off owns the remaining acceptance checks: do only the review below", "Route a defect that the review finds before you close. Run every check you can run here", "if that command is refused, record the refusal", "start one fresh reviewer subagent on the merged diff", "File no Chart, research, Spec or merge request for a review or evidence alone", "Apart from a sign-in check left to QA below, leave work open", "No new authority"} {
					if !strings.Contains(signal.Description, instruction) {
						t.Errorf("recovery Signal omitted %q", instruction)
					}
				}
				f.Mutate(bid, func(x *bd.Bead) { x.Status = "closed" })
				if got := fileRecovery(tk, id, owner); got != "check-owner" {
					t.Fatal("duplicate signal", got)
				}
			}
		})
	}
}

func TestRecoveryOnlyRetriesChangedEligibleBuild(t *testing.T) {
	recoveryWorkspace(t)
	ini := bd.Bead{ID: "xx-1", Kind: contract.KindInitiative, ExternalRef: "jira-EX-1", Status: "open", Container: true}
	cp := bd.Bead{ID: "xx-1.1", Kind: contract.KindCheckpoint, Parent: ini.ID, Status: "open", Container: true}
	build := child(cp, "xx-1.1.1", contract.KindBuild, "open")
	build.Labels = []string{"paused:failing"}
	sibling := child(cp, "xx-1.1.2", contract.KindBuild, "in_progress")
	blocked := child(cp, "xx-1.1.0", contract.KindBuild, "open")
	blocked.Labels = []string{"paused:failing"}
	blocked.BlockedBy = []string{build.ID}
	open := []bd.Bead{ini, cp, build, sibling, blocked}
	f := bdtest.New(t, open...)
	saved, prior := readSessions, newLiveView
	t.Cleanup(func() { readSessions = saved; newLiveView = prior })
	readSessions = func() (map[string]session.Info, error) { return nil, nil }
	tip := "base"
	newLiveView = func(_ func() *git.EffortSet, _ ...[]bd.Bead) View {
		return fakeView{beads: idleMap(open), tips: map[string]string{cp.ID: tip}}
	}
	tk := recoveryTicket()
	tk.Idle = "" // A running sibling explains the ticket but does not repair this stage.
	at := time.Now().Add(-time.Minute)
	poll := func(old SprintBoard) SprintBoard {
		at = at.Add(time.Second)
		b := SprintBoard{At: at, Tickets: []jira.SprintTicket{tk}, Stages: map[string]Observation{build.ID: {Ticket: tk.Key, Cause: "paused:failing"}, blocked.ID: {Ticket: tk.Key, Cause: "paused:failing"}}}
		b.observeRecovery(old, idleMap(open))
		return b
	}
	b := poll(poll(SprintBoard{}))
	if len(b.Recovery) > 0 {
		t.Fatal("unchanged build retried")
	}
	tip = "fixed"
	outage := SprintBoard{At: at, Tickets: b.Tickets, MRError: true, Stages: map[string]Observation{build.ID: {Ticket: tk.Key, Cause: "paused:failing"}, blocked.ID: {Ticket: tk.Key, Cause: "paused:failing"}}}
	outage.observeRecovery(b, idleMap(open))
	if outage.Stages[build.ID].Tip != "base" {
		t.Fatal("outage lost previous input")
	}
	b = poll(outage)
	if b.Recovery[tk.Key].Confirmed {
		t.Fatal("one observation")
	}
	b = poll(b)
	r := b.Recovery[tk.Key]
	if !r.Confirmed || r.Build != build.ID || r.Tip != tip {
		t.Fatal(r)
	}
	for _, label := range []string{"paused:manual", bd.VerificationRetryUsedLabel, "sprint:retried", "paused:behind-mainline"} {
		x := build
		x.Labels = append(x.Labels, label)
		if retryableBuild(x) {
			t.Fatal(label)
		}
	}
	l := &Loop{CommonDir: ".git"}
	l.sprint.board = b
	l.finishRecovery(recoveryResult{tk.Key, r.Episode, "source-unavailable"}, open)
	if b.Recovery[tk.Key].Result != "source-unavailable" {
		t.Fatal("lost pending retry")
	}
	l.finishRecovery(recoveryResult{tk.Key, r.Episode, "unenrolled"}, open)
	fresh, _ := bd.Show(build.ID)
	if bd.Paused(fresh) || !fresh.HasLabel("sprint:retried") {
		t.Fatal(fresh, b.Recovery)
	}
	// Exercise the scheduler on the same graph, through dispatch to the effort boundary.
	oldClaim, oldRun, oldTrees := claimBead, runEffort, effortTrees
	t.Cleanup(func() { claimBead, runEffort, effortTrees = oldClaim, oldRun, oldTrees })
	effortTrees = func() (map[string]string, bool) { return nil, true }
	claimBead = func(x bd.Bead) (*liveness.Hold, error) { return nil, bd.Claim(x.ID) }
	var ran string
	runEffort = func(_ contract.Ctx, _ contract.Crewmate, x bd.Bead, _ io.Writer, _ string, _ dispatch.InflightFunc) (dispatch.Outcome, error) {
		ran = x.ID
		return dispatch.Outcome{}, nil
	}
	l.Crew = map[string]contract.Crewmate{"franky": idleCrew{}}
	if err := l.tick(); err != nil {
		t.Fatal(err)
	}
	l.wg.Wait()
	if ran != build.ID {
		t.Fatalf("resumed build did not reach dispatch, ran %q", ran)
	}
	f.Mutate(build.ID, func(x *bd.Bead) { x.Status = "open"; x.Assignee = ""; x.Labels = append(x.Labels, "paused:failing") })
	if result, _ := resumeChangedBuild(tk, r, open); strings.HasPrefix(result, "resumed") {
		t.Fatal("repeat")
	}
}

func TestRecoveryRechecksBeforeFiling(t *testing.T) {
	h := newProg(t, "[progression]\nenabled=true\nroutine=true\nkinds=['signal']\nmax_priority=2\n")
	l := h.l

	l.CommonDir = ".git"
	if err := os.MkdirAll(".git/mugicrew", 0700); err != nil {
		t.Fatal(err)
	}
	tk := recoveryTicket()
	id := episode(tk, nil)
	b := SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{tk}, Recovery: map[string]Recovery{tk.Key: {Episode: id, Confirmed: true}}}
	l.sprint.board = b
	result := recoveryResult{tk.Key, id, "unenrolled"}
	l.finishRecovery(result, nil)
	open, err := bd.OpenList()
	if err != nil || len(open) != 1 || open[0].ExternalRef != "jira-EX-1" {
		t.Fatal("no signal", open, err, b.Recovery)
	}
	h.progress()
	if len(h.startedIDs()) != 1 {
		t.Fatal("new Signal did not enter progression", h.startedIDs())
	}
}

func TestRecoveryAmbiguousMRAndPriorQAStayWithOwner(t *testing.T) {
	h := newProg(t, "[progression]\nenabled=true\nkinds=['signal']\nmax_priority=2\n")
	l := h.l

	l.CommonDir = ".git"
	if err := os.MkdirAll(".git/mugicrew", 0700); err != nil {
		t.Fatal(err)
	}
	tk := recoveryTicket()
	tk.MRs = []string{"unconfirmed MR"}
	tk.QAAction = "verification-signal"
	id := episode(tk, nil)
	l.sprint.board = SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{tk}, Recovery: map[string]Recovery{tk.Key: {Episode: id, Confirmed: true}}}
	l.notify = make(chan struct{}, 1)
	l.sprint.command = []string{"sh", "-ec", `test "$3" = native && echo unenrolled`, "sprint"}
	if !l.startRecovery(nil) {
		t.Fatal("prior QA signal suppressed diagnosis")
	}
	result := <-l.sprint.checking
	select {
	case <-l.notify:
	case <-time.After(time.Second):
		t.Fatal("drain not woken")
	}
	l.finishRecovery(result, nil)
	if l.startRecovery(nil) {
		t.Fatal("acted on ambiguous MR")
	}
	if open, err := bd.OpenList(); err != nil || len(open) > 0 {
		t.Fatal(open, err)
	}
}

func repairDelivered(b bd.Bead, tip string, v View) bool {
	_, delivered := repairAt(b, tip, v)
	return delivered
}

func TestTechnicalRepairRequiresDeliveryToConsumer(t *testing.T) {
	cp := mk("cp", contract.KindCheckpoint, "open")
	x := child(cp, "x", contract.KindCritique, "open")
	x.Labels = []string{"paused:not-built"}
	if retryableBuild(x) {
		t.Fatal("legacy pause")
	}
	g := bdtest.New(t, cp, bdtest.Claimed(x))
	if err := bd.SetMetadataUnder(x.ID, session.HoldKey, session.BuildHold{Reason: "needs-human"}, bd.UnderClaim(x.ID)); err != nil {
		t.Fatal(err)
	}
	x.Metadata = g.Bead(x.ID).Metadata
	if retryableBuild(x) {
		t.Fatal("human hold")
	}
	if err := bd.SetMetadataUnder(x.ID, session.HoldKey, session.BuildHold{Reason: "technical-repair", Repair: "fix"}, bd.UnderClaim(x.ID)); err != nil {
		t.Fatal(err)
	}
	x.Metadata = g.Bead(x.ID).Metadata
	fix := mk("fix", contract.KindCheckpoint, "closed")
	fix.CloseReason = "landed: sha"
	view := fakeView{beads: idleMap([]bd.Bead{cp, fix}), landed: map[string]Trailer{"fix": {Landed: true, Sha: "sha"}}, contains: map[string]bool{"sha@new": true}}
	if !retryableBuild(x) || repairDelivered(x, "old", view) || !repairDelivered(x, "new", view) {
		t.Fatal("wrong repair or tip")
	}
	view.err = "Contains"
	if sha, ok := repairAt(x, "old", view); sha != "" || ok {
		t.Fatal("unknown ancestry treated as stale or delivered")
	}
	view.err = ""
	view.tips = map[string]string{"cp": "old"}
	env := ProgressionEnv{Open: view.beads, Policy: Progression{MaxPriority: 2}}
	if tip, _ := rebaseTarget(x, env, view, "sha"); tip != "old" {
		t.Fatal("technical repair did not qualify")
	}
	env.Policy.Labels = []string{"outside"}
	if tip, _ := rebaseTarget(x, env, view, "sha"); tip != "" {
		t.Fatal("rebase outside policy scope")
	}
	env.Policy.Labels = nil
	x.Priority, cp.Priority = 4, 4
	view.beads[cp.ID] = cp
	if tip, _ := rebaseTarget(x, env, view, "sha"); tip != "" {
		t.Fatal("rebase outside priority range")
	}
	x.Priority = 0
	view.blockers = map[string][]Blocker{x.ID: {blk(fix)}}
	if tip, _ := rebaseTarget(x, env, view, "different"); tip != "" {
		t.Fatal("unrelated missing dependency")
	}
	view.apart = map[string]bool{"fix": true}
	if sha, ok := repairAt(x, "new", view); sha != "" || ok {
		t.Fatal("unrelated repository")
	}
	x.Labels = append(x.Labels, "paused:manual")
	if retryableBuild(x) {
		t.Fatal("manual hold")
	}
}

func TestDuplicateSprintOwner(t *testing.T) {
	tk := recoveryTicket()
	dup := mk("dup", contract.KindSignal, "closed")
	dup.ExternalRef = "jira-EX-1"
	dup.CloseReason = "duplicate: first"
	owner := mk("ini", contract.KindInitiative, "open")
	owner.ExternalRef = "jira-EX-2"
	first := child(owner, "first", contract.KindSignal, "closed")
	bdtest.New(t, dup, owner, first)
	b := SprintBoard{Tickets: []jira.SprintTicket{tk}}
	b.resolveOwners(nil, idleMap([]bd.Bead{owner}), SprintBoard{})
	if b.Tickets[0].Idle != "" || b.Tickets[0].Owner != "ini" {
		t.Fatal(b.Tickets)
	}
}

func TestSweepFeedbackReadsOnceAndRefreshes(t *testing.T) {
	ini := mk("ini", contract.KindInitiative, "open")
	old := child(ini, "old", contract.KindCheckpoint, "closed")
	old.ExternalRef = "jira-EX-1"
	alias := mk("alias", contract.KindSignal, "closed")
	alias.ExternalRef, alias.CloseReason = "jira-EX-2", "duplicate: old"
	cp := child(ini, "cp", contract.KindCheckpoint, "open")
	store := bdtest.New(t, ini, old, alias, cp)
	if err := store.Supersede(old.ID, cp.ID); err != nil {
		t.Fatal(err)
	}
	sweep := func() SprintBoard {
		tk := recoveryTicket()
		tk.Key = "EX-2"
		b := SprintBoard{Tickets: []jira.SprintTicket{tk, {Key: "EX-3", Parent: tk.Key}},
			Pending: []Change{{Ticket: "EX-3"}, {Ticket: tk.Key, Delivered: true, Owner: old.ID}}}
		before := len(store.Calls())
		b.resolveOwners(nil, idleMap([]bd.Bead{ini, cp}), SprintBoard{})
		if calls := store.Calls()[before:]; !slices.Equal(calls, []string{"Skeleton"}) {
			t.Fatal(calls)
		}
		return b
	}
	b := sweep()
	if b.Tickets[0].Owner != ini.ID || b.WorkOwners["EX-2"].Checkpoint != cp.ID || b.WorkOwners["EX-3"].Checkpoint != cp.ID {
		t.Fatal(b.Tickets, b.WorkOwners)
	}
	store.Mutate(alias.ID, func(x *bd.Bead) { x.CloseReason = "duplicate: missing" })
	b = sweep()
	if b.Tickets[0].Idle != "check-owner" || !b.WorkOwners["EX-2"].Unresolved || !b.WorkOwners["EX-3"].Unresolved {
		t.Fatal("stale owner", b.Tickets, b.WorkOwners)
	}
}

func TestSweepDoesNotRouteAChangedReference(t *testing.T) {
	ini := mk("ini", contract.KindInitiative, "open")
	ini.ExternalRef = "jira-EX-1"
	store := bdtest.New(t, ini)
	open := idleMap([]bd.Bead{ini})
	// The assignment changed between OpenList and the history read.
	store.Mutate(ini.ID, func(x *bd.Bead) { x.ExternalRef = "jira-EX-2" })
	b := SprintBoard{Pending: []Change{{Ticket: "EX-1"}, {Ticket: "EX-2"}}}
	b.resolveOwners(nil, open, SprintBoard{})
	for _, key := range []string{"EX-1", "EX-2"} {
		if got := b.WorkOwners[key]; !got.Unresolved || got.destination() != "" {
			t.Errorf("routed %s using inconsistent data: %+v", key, got)
		}
	}
}

func TestSweepFeedbackReadFailureDoesNotRouteToDirectOwner(t *testing.T) {
	ini := mk("ini", contract.KindInitiative, "open")
	ini.ExternalRef = "jira-EX-1"
	open := []bd.Bead{ini}
	store := bdtest.New(t, ini)
	store.FailOn("Skeleton", "*", errors.New("timeout"))
	b := SprintBoard{Tickets: []jira.SprintTicket{recoveryTicket()}, Pending: []Change{{Ticket: "EX-1", ID: "change"}}}
	b.resolveOwners(nil, idleMap(open), SprintBoard{})
	b.route(t.TempDir(), open)
	if o := b.WorkOwners["EX-1"]; !o.Unresolved || b.Tickets[0].Idle != "check-owner" || b.Pending[0].Owner != "" || b.Pending[0].Delivered {
		t.Fatal(b.Tickets, b.WorkOwners, b.Pending)
	}
	if calls := store.Calls(); !slices.Equal(calls, []string{"Skeleton"}) {
		t.Fatal(calls)
	}
}

func TestSweepConfirmsTheWholeFeedbackPath(t *testing.T) {
	a := mk("a", contract.KindInitiative, "open")
	b := mk("b", contract.KindInitiative, "open")
	b.Labels = []string{"paused:manual"}
	ref := mk("ref", contract.KindSignal, "closed")
	ref.ExternalRef = "jira-EX-1"
	cp := child(a, "cp", contract.KindCheckpoint, "open")
	cp.CausedBy = ref.ID
	open := []bd.Bead{a, b, cp}
	for name, change := range map[string]func(*bdtest.Fake){
		"moved":  func(f *bdtest.Fake) { f.Mutate(cp.ID, func(x *bd.Bead) { x.Parent = b.ID }) },
		"draft":  func(f *bdtest.Fake) { f.Mutate(cp.ID, func(x *bd.Bead) { x.Status = "deferred" }) },
		"closed": func(f *bdtest.Fake) { f.Mutate(a.ID, func(x *bd.Bead) { x.Status = "closed" }) },
		"paused": func(f *bdtest.Fake) { f.Mutate(a.ID, func(x *bd.Bead) { x.Labels = b.Labels }) },
	} {
		t.Run(name, func(t *testing.T) {
			f := bdtest.New(t, a, b, ref, cp)
			change(f)
			board := SprintBoard{Tickets: []jira.SprintTicket{recoveryTicket()}, Pending: []Change{{Ticket: "EX-1"}}}
			board.resolveOwners(nil, idleMap(open), SprintBoard{})
			board.route(t.TempDir(), open)
			if o := board.WorkOwners["EX-1"]; !o.Unresolved || board.Pending[0].Delivered {
				t.Fatal(o, board.Pending)
			}
		})
	}
}

func TestFeedbackConvergingPathsKeepAnyHold(t *testing.T) {
	a := mk("a", contract.KindInitiative, "open")
	cp := child(a, "cp", contract.KindCheckpoint, "open")
	ref := mk("ref", contract.KindSignal, "closed")
	ref.ExternalRef = "jira-EX-1"
	x := child(cp, "x", contract.KindBuild, "open")
	z := child(cp, "z", contract.KindBuild, "open")
	z.CausedBy = ref.ID
	for _, held := range []*bd.Bead{&x, &z} {
		x.Labels, z.Labels = nil, nil
		held.Labels = []string{"paused:manual"}
		f := bdtest.New(t, a, cp, ref, x, z)
		if err := f.Supersede(ref.ID, x.ID); err != nil {
			t.Fatal(err)
		}
		graph, err := bd.ReadFeedback()
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range []bd.Feedback{{}, graph} {
			o, err := resolveOwner("EX-1", idleMap([]bd.Bead{a, cp, x, z}), g)
			if err != nil || o.Checkpoint != cp.ID || !o.Held {
				t.Errorf("hold on %s lost: %+v, %v", held.ID, o, err)
			}
		}
	}
}

func TestRouteFoldedJiraMirror(t *testing.T) {
	ini := mk("ini", contract.KindInitiative, "open")
	ini.ExternalRef = "jira-EX-2"
	cp := child(ini, "cp", contract.KindCheckpoint, "open")
	signal := mk("sig", contract.KindSignal, "closed")
	signal.ExternalRef = "jira-EX-1"
	signal.CloseReason = "duplicate: cp"
	bdtest.New(t, ini, cp, signal)
	open := []bd.Bead{ini, cp}
	b := SprintBoard{Tickets: []jira.SprintTicket{recoveryTicket()}, Pending: []Change{{Ticket: "EX-1", ID: "change"}}}
	for range 2 {
		b.resolveOwners(nil, idleMap(open), SprintBoard{})
		b.route(t.TempDir(), open)
	}
	notes, err := bd.Comments("cp")
	if err != nil || len(notes) != 1 || b.Pending[0].Owner != "cp" || !b.Pending[0].Delivered || TicketOf(cp, idleMap(open)) != "EX-2" {
		t.Fatal(b, notes, err)
	}
	b.resolveOwners(nil, idleMap([]bd.Bead{ini}), SprintBoard{})
	b.route(t.TempDir(), []bd.Bead{ini})
	if b.Pending[0].Delivered || b.Pending[0].Owner != "" {
		t.Fatal("routed to absent checkpoint")
	}
}

func TestFeedbackNoBindingFromTitleOrCycle(t *testing.T) {
	sig := mk("sig", contract.KindSignal, "open")
	sig.ExternalRef = "jira-EX-1"
	sig.Title = "EX-2 duplicate of cp"
	bdtest.New(t, sig)
	if _, err := resolveOwner("EX-1", idleMap([]bd.Bead{sig}), bd.Feedback{}); err == nil {
		t.Fatal("inferred a binding")
	}
	sig.Parent = sig.ID
	if _, err := ownerPath(sig.ID, idleMap([]bd.Bead{sig}), bd.Feedback{}); err == nil {
		t.Fatal("accepted cycle")
	}
}

func TestFeedbackPartialHeldAndConflicting(t *testing.T) {
	a := mk("a", contract.KindInitiative, "open")
	a.ExternalRef = "jira-EX-1"
	a.Labels = []string{"paused:manual"}
	b := mk("b", contract.KindInitiative, "open")
	b.ExternalRef = a.ExternalRef
	open := idleMap([]bd.Bead{a, b})
	bdtest.New(t, a, b)
	if _, err := resolveOwner("EX-1", open, bd.Feedback{}); err == nil {
		t.Fatal("two destinations")
	}
	if o, err := ownerPath("a", open, bd.Feedback{}); err != nil || !o.Held {
		t.Fatal(o, err)
	}
	board := SprintBoard{GraphError: true, Pending: []Change{{Ticket: "EX-1"}}}
	board.resolveOwners(nil, open, SprintBoard{})
	if o, ok := board.WorkOwners["EX-1"]; !ok || o.destination() != "" {
		t.Fatal("partial graph")
	}
}

func TestDirectInitiativeStillNeedsRecovery(t *testing.T) {
	a := mk("ini", contract.KindInitiative, "open")
	a.ExternalRef = "jira-EX-1"
	bdtest.New(t, a)
	b := SprintBoard{Tickets: []jira.SprintTicket{recoveryTicket()}}
	b.resolveOwners(nil, idleMap([]bd.Bead{a}), SprintBoard{})
	if b.Tickets[0].Idle != "no-stage" {
		t.Fatal(b.Tickets)
	}
}
func TestFeedbackForkedLineage(t *testing.T) {
	a := mk("ini", contract.KindInitiative, "open")
	s := mk("sig", contract.KindSignal, "closed")
	s.ExternalRef = "jira-EX-1"
	x := child(a, "x", contract.KindCheckpoint, "open")
	y := child(a, "y", contract.KindCheckpoint, "open")
	x.CausedBy = s.ID
	y.CausedBy = s.ID
	bdtest.New(t, a, s, x, y)
	if _, err := resolveOwner("EX-1", idleMap([]bd.Bead{a, x, y}), bd.Feedback{}); err == nil {
		t.Fatal("chose one of two checkpoints")
	}
}

func TestRepairSignalDelivery(t *testing.T) {
	recoveryWorkspace(t)
	ini := mk("xx-1", contract.KindInitiative, "open")
	ini.ExternalRef = "jira-EX-1"
	cp := child(ini, "xx-1.1", contract.KindCheckpoint, "open")
	x := child(cp, "xx-1.1.1", contract.KindCritique, "open")
	x.Labels = []string{"paused:not-built"}
	sig := mk("sig", contract.KindSignal, "closed")
	chart := mk("chart", contract.KindChart, "closed")
	spec := mk("spec", contract.KindSpec, "closed")
	fix := mk("fix", contract.KindCheckpoint, "closed")
	spec.CausedBy, fix.CausedBy = sig.ID, spec.ID
	fix.CloseReason = "landed: sha"
	g := bdtest.New(t, ini, cp, bdtest.Claimed(x), sig, spec, fix)
	if err := bd.SetMetadataUnder(x.ID, session.HoldKey, session.BuildHold{Reason: "technical-repair", Repair: sig.ID}, bd.UnderClaim(x.ID)); err != nil {
		t.Fatal(err)
	}
	x.Metadata = g.Bead(x.ID).Metadata
	g.Seed(x)
	open := []bd.Bead{ini, cp, x}
	v := fakeView{beads: idleMap([]bd.Bead{cp, sig, chart, spec, fix}), tips: map[string]string{cp.ID: "new"}, landed: map[string]Trailer{fix.ID: {Landed: true, Sha: "sha"}}, contains: map[string]bool{"sha@new": true}}
	if !repairDelivered(x, "new", v) || repairDelivered(x, "old", v) {
		t.Error("direct Spec must require delivery to this consumer")
	}
	chart.CausedBy = sig.ID
	g.Seed(chart)
	if repairDelivered(x, "new", v) {
		t.Error("ambiguous Signal")
	}
	spec.CausedBy = chart.ID
	g.Seed(spec)
	if !repairDelivered(x, "new", v) {
		t.Error("charted repair")
	}
	other := fix
	other.ID = "other"
	v.beads[other.ID] = other
	v.landed[other.ID] = v.landed[fix.ID]
	g.Seed(other)
	if repairDelivered(x, "new", v) {
		t.Error("two delivered Checkpoints")
	}
	other.CausedBy = ""
	g.Seed(other)
	g.FailOn("Edges", spec.ID, os.ErrNotExist)
	if repairDelivered(x, "new", v) {
		t.Error("failed lookup")
	}
	g.Heal("Edges", spec.ID)
	chart.CausedBy = ""
	g.Seed(chart)
	if repairDelivered(x, "new", v) {
		t.Error("missing successor")
	}
	spec.CausedBy = sig.ID
	g.Seed(chart, spec)

	saved, prior := readSessions, newLiveView
	t.Cleanup(func() { readSessions, newLiveView = saved, prior })
	readSessions = func() (map[string]session.Info, error) { return nil, nil }
	newLiveView = func(_ func() *git.EffortSet, _ ...[]bd.Bead) View { return v }
	tk := recoveryTicket()
	tk.Idle = ""
	poll := func(old SprintBoard) SprintBoard {
		b := SprintBoard{At: old.At.Add(time.Second), Tickets: []jira.SprintTicket{tk}, Stages: map[string]Observation{x.ID: {Ticket: tk.Key, Cause: "paused:not-built"}}}
		b.observeRecovery(old, idleMap(open))
		return b
	}
	seed := poll(SprintBoard{At: time.Now().Add(-time.Minute)})
	tk.MRs = []string{"!1"}
	if len(poll(seed).Recovery) > 0 {
		t.Fatal("active MR")
	}
	tk.MRs = nil
	first := poll(seed)
	b := poll(first)
	r := b.Recovery[tk.Key]
	if first.Recovery[tk.Key].Confirmed || !r.Confirmed || r.Build != x.ID {
		t.Fatal("expected two observations", r)
	}
	v.beads[spec.ID] = mk(spec.ID, contract.KindSpec, "open")
	if result, _ := resumeChangedBuild(tk, r, open); result != "check-checkpoint" || !bd.Paused(g.Bead(x.ID)) {
		t.Fatal("delivery changed before retry")
	}
	v.beads[spec.ID] = spec
	l := &Loop{CommonDir: ".git"}
	l.sprint.board = b
	l.finishRecovery(recoveryResult{tk.Key, r.Episode, "unenrolled"}, open)
	if fresh := g.Bead(x.ID); bd.Paused(fresh) || !fresh.HasLabel("sprint:retried") {
		t.Fatal("eligible repair did not resume", b.Recovery)
	}
}
