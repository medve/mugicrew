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
	tip = "fixed"
	b.observeRecovery(old, idleMap(open))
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
	if result := resumeChangedBuild(tk, r, open); result != "resumed "+build.ID {
		t.Fatal(result)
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
