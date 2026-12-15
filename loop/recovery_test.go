package loop

import (
	"os"
	"os/exec"
	"path/filepath"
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

func TestRecoveryDurableDiagnosisAndBridge(t *testing.T) {
	l := &Loop{CommonDir: recoveryWorkspace(t)}
	tk := recoveryTicket()
	r := Recovery{Episode: episode(tk, nil), Confirmed: true}
	b := SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{tk}, Recovery: map[string]Recovery{tk.Key: r}}
	l.sprint.board = b
	l.sprint.command = []string{"sh", "-ec", `test "$1" = EX-1 && test "$2" = 2026-12-12T03:14:10.523+0100 && test "$3" = ordinary && echo jira_intent_confirmed`, "sprint"}
	if !l.startRecovery(nil) {
		t.Fatal("no bridge")
	}
	l.finishRecovery(<-l.sprint.checking, nil, 0)
	if b.Recovery[tk.Key].Result != "jira_intent_confirmed" || l.startRecovery(nil) {
		t.Fatal(b.Recovery)
	}
	r.Result = "diagnosing"
	b.Recovery[tk.Key] = r
	l.finishRecoveryAdvice(assessment{ID: tk.Key, Episode: r.Episode, Answer: advice{"waiting", "MR !1", "CI pending"}})
	back, err := ReadBoard(l.CommonDir)
	if err != nil || back.Recovery[tk.Key].Result != "waiting" {
		t.Fatal(back, err)
	}
	l.sprint.board = back
	if l.startRecovery(nil) {
		t.Fatal("diagnosis repeated after restart")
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
	build := bd.Bead{ID: "xx-1.1.1", Kind: contract.KindBuild, Parent: cp.ID, Status: "open", Labels: []string{"paused:not-built"}}
	f := bdtest.New(t, ini, cp, build)
	saved, prior := readSessions, newLiveView
	t.Cleanup(func() { readSessions = saved; newLiveView = prior })
	readSessions = func() (map[string]session.Info, error) { return nil, nil }
	tip := "base"
	newLiveView = func(_ func() *git.EffortSet, _ ...[]bd.Bead) View {
		return fakeView{beads: map[string]bd.Bead{cp.ID: cp, ini.ID: ini}, tips: map[string]string{cp.ID: tip}}
	}
	tk := recoveryTicket()
	tk.Idle = "no-active-stage"
	open := []bd.Bead{ini, cp, build}
	b := SprintBoard{At: time.Now().Add(-time.Minute), Tickets: []jira.SprintTicket{tk}, Stages: map[string]Observation{build.ID: {Ticket: tk.Key, Cause: "paused:not-built"}}}
	b.observeRecovery(SprintBoard{}, idleMap(open))
	old := b
	b.At = time.Now()
	b.observeRecovery(old, idleMap(open))
	if b.Recovery[tk.Key].Result != "" {
		t.Fatal("unchanged build retried")
	}
	offline := old
	offline.GraphError = true
	offline.observeRecovery(old, idleMap(open))
	tip = "fixed"
	again := b
	again.At = time.Now().Add(-time.Second * 5)
	again.observeRecovery(offline, idleMap(open))
	if r := again.Recovery[tk.Key]; r.Confirmed || r.Changed || r.Tip != "base" {
		t.Fatal("first read lost the trusted tip or resumed too early", r)
	}
	b.At = again.At.Add(time.Second)
	tip = "base"
	b.observeRecovery(again, idleMap(open))
	if b.Recovery[tk.Key].Changed {
		t.Fatal("transient change triggered retry")
	}
	tip = "fixed"
	b.observeRecovery(again, idleMap(open))
	r := b.Recovery[tk.Key]
	if r.Result != "checkpoint-changed" {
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
	l.finishRecovery(recoveryResult{tk.Key, r.Episode, "source-unavailable"}, open, 0)
	if !b.Recovery[tk.Key].Changed || b.Recovery[tk.Key].Result != "source-unavailable" {
		t.Fatal("lost pending retry", b.Recovery)
	}
	l.finishRecovery(recoveryResult{tk.Key, r.Episode, "unenrolled"}, open, 0)
	if got := b.Recovery[tk.Key].Result; got != "resumed "+build.ID {
		t.Fatal(got)
	}
	fresh, _ := bd.Show(build.ID)
	if bd.Paused(fresh) || !fresh.HasLabel("sprint:retried") {
		t.Fatal(fresh)
	}
	f.Mutate(build.ID, func(x *bd.Bead) { x.Labels = append(x.Labels, "paused:not-built") })
	if result := resumeChangedBuild(tk, r, open); strings.HasPrefix(result, "resumed") {
		t.Fatal("repeat")
	}
}

type recoveryContext struct{ fakeCtx }
type recoveryHarness struct{ fakeHarness }

func (recoveryContext) Harness() contract.Harness { return recoveryHarness{} }
func (recoveryHarness) Run(_ contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	if !inv.ReadOnly || inv.BeadID != "EX-1" {
		panic("wrong diagnosis scope")
	}
	return contract.Result{Output: `{"decision":"unfinished","source":"EX-1","next":"missing acceptance check"}`}, nil
}

func TestRecoveryDiagnoseThenRecheckBeforeFiling(t *testing.T) {
	h := newProg(t, "[progression]\nenabled=true\nkinds=['signal']\nmax_priority=2\n")
	l := h.l
	l.Ctx = recoveryContext{}
	l.CommonDir = ".git"
	if err := os.MkdirAll(".git/mugicrew", 0700); err != nil {
		t.Fatal(err)
	}
	tk := recoveryTicket()
	id := episode(tk, nil)
	b := SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{tk}, Recovery: map[string]Recovery{tk.Key: {Episode: id, Confirmed: true}}}
	l.sprint.board = b
	result := recoveryResult{tk.Key, id, "unenrolled"}
	l.finishRecovery(result, nil, 0)
	if l.sprint.advice == nil {
		t.Fatal("no checkup")
	}
	a := <-l.sprint.advice
	l.sprint.advice = nil
	l.finishAdvice(a)
	if b.Recovery[tk.Key].Result != "unfinished" {
		t.Fatal(b.Recovery)
	}
	if open, err := bd.OpenList(); err != nil || len(open) > 0 {
		t.Fatal("model filed work", open, err)
	}
	l.finishRecovery(result, nil, 0)
	open, err := bd.OpenList()
	if err != nil || len(open) != 1 || open[0].ExternalRef != "jira-EX-1" {
		t.Fatal("no signal", open, err, b.Recovery)
	}
	h.progress()
	if len(h.startedIDs()) != 1 {
		t.Fatal("new Signal did not enter progression", h.startedIDs())
	}
}

func TestRecoveryAmbiguousMRAndPriorQAGetDiagnosisOnly(t *testing.T) {
	h := newProg(t, "[progression]\nenabled=true\nkinds=['signal']\nmax_priority=2\n")
	l := h.l
	l.Ctx = recoveryContext{}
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
	l.finishRecovery(result, nil, 0)
	if l.sprint.advice == nil {
		t.Fatal("missing checkup")
	}
	a := <-l.sprint.advice
	l.sprint.advice = nil
	l.finishAdvice(a)
	if l.startRecovery(nil) {
		t.Fatal("acted on ambiguous MR")
	}
	if open, err := bd.OpenList(); err != nil || len(open) > 0 {
		t.Fatal(open, err)
	}
}
