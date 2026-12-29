package loop

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/jira"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSprintRankingAndFallback(t *testing.T) {
	ts := []jira.SprintTicket{{Key: "EX-1", Priority: "Critical", BlocksOn: []string{"EX-3"}}, {Key: "EX-2", Priority: "High", Bug: true}, {Key: "EX-3", Priority: "Medium", BlocksOn: []string{"EX-4"}}, {Key: "EX-4", Priority: "Low"}, {Key: "EX-5", Status: "On Hold", Priority: "Critical"}}
	ranks := rankTickets(ts, nil)
	if ranks["EX-4"] >= ranks["EX-2"] || ranks["EX-1"] != 0 || ranks["EX-5"] != 0 {
		t.Fatal(ranks)
	}
	bs := []bd.Bead{{ID: "EX-2", Priority: 0}, {ID: "EX-4", Priority: 1}}
	s := sprintPoll{board: SprintBoard{At: time.Now(), Tickets: ts}, order: ranks}
	s.reorder(bs, func(b bd.Bead) int { return b.Priority })
	if bs[0].ID != "EX-2" {
		t.Fatal("native urgency lost")
	}
	s.board.Error = "unavailable"
	s.bind(bs)
	s.reorder(bs, func(b bd.Bead) int { return 0 })
	if bs[0].ID != "EX-2" {
		t.Fatal("stale order applied")
	}
	phase := t.TempDir()
	os.Mkdir(filepath.Join(phase, "mugicrew"), 0700)
	if err := s.board.save(phase); err != nil {
		t.Fatal(err)
	}
	if b, e := ReadBoard(phase); e != nil || len(b.Tickets) != 5 {
		t.Fatal(b, e)
	}
}
func TestSweepNoRepeat(t *testing.T) {
	now := time.Now()
	r := StageRow{Kind: "grilling", Stage: Stage{Cause: "decision-record-open", Status: StatusAwaitingHumanDecision}}
	x := bd.Bead{Updated: now}
	ob := observe(r, x, "EX-1", Observation{}, now)
	if next := observe(r, x, "EX-1", ob, now.Add(time.Hour)); next.Next != "review decision" || next.Since != now {
		t.Fatal(next)
	}
}

func TestQATransition(t *testing.T) {
	old := jira.SprintTicket{Key: "EX-1", Status: "In Testing", Feedback: []string{"21@first"}}
	cur := jira.SprintTicket{Key: "EX-1", Status: "In Progress", Return: "2026-12-12", Feedback: []string{"21@first"}}
	now := time.Now()
	pendingQA(&old, jira.SprintTicket{}, now)
	partial := jira.SprintTicket{Key: old.Key, Status: old.Status}
	pendingQA(&partial, old, now)
	if !pendingQA(&cur, partial, now) || newFeedback(cur) {
		t.Fatal("unchanged feedback")
	}
	missing := cur
	missing.Feedback = nil
	if pendingQA(&missing, cur, now) || newFeedback(missing) || missing.QAAction != "pending" {
		t.Fatal("incomplete page lost the return or triggered work")
	}
	after := missing
	after.Feedback = []string{"21@edited"}
	after.Return = "history"
	if pendingQA(&after, missing, now.Add(time.Hour)) || !newFeedback(after) || after.Return != cur.Return || after.QAAction != "pending" {
		t.Fatal("late feedback ignored")
	}
	if !pendingQA(&after, old, now.Add(time.Hour)) || after.Return == cur.Return {
		t.Fatal("return collision")
	}
}

func TestSprintUsesAuthoritativeParent(t *testing.T) {
	x := bd.Bead{ID: "x", Title: "EX-1 follow-up", Parent: "p"}
	if TicketOf(x, map[string]bd.Bead{"p": {ID: "p", ExternalRef: "jira-EX-2"}}) != "EX-2" || TicketOf(x, nil) != "" {
		t.Fatal("title overrode lineage")
	}
}

func TestQAReturnWaitsForUnrelatedChild(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := exec.Command("git", "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	ini := bd.Bead{ID: "xx-1", Status: "open", Kind: contract.KindInitiative, Container: true, ExternalRef: "jira-EX-1"}
	other := bd.Bead{ID: "xx-1.1", Parent: ini.ID, Kind: contract.KindErrand, Title: "other", Status: "open"}
	ini.Parent = "xx-parent"
	f := bdtest.New(t, ini, other, bd.Bead{ID: ini.Parent, Kind: contract.KindInitiative, Status: "open", Labels: []string{"paused:manual"}})
	ticket := jira.SprintTicket{Key: "EX-1", Return: "episode-1"}
	if _, err := qaRoute(ticket, []bd.Bead{ini}); err != nil {
		t.Fatal(err)
	}
	if cs, err := bd.Comments(ini.ID); err != nil || len(cs) != 0 {
		t.Fatal("inherited pause ignored", cs, err)
	}
	f.Mutate(ini.Parent, func(x *bd.Bead) { x.Labels = nil })
	for range 2 {
		if action, err := qaRoute(ticket, []bd.Bead{ini}); err != nil || action != "pending" {
			t.Fatal(action, err)
		}
	}
	if cs, err := bd.Comments(ini.ID); err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	f.Mutate(other.ID, func(x *bd.Bead) { x.Status = "closed" })
	for range 2 {
		if action, err := qaRoute(ticket, []bd.Bead{ini}); err != nil || action != "verification-signal" {
			t.Fatal(action, err)
		}
	}
	if children, err := bd.ListChildren(ini.ID); err != nil || len(children) != 2 {
		t.Fatal(children, err)
	}
}

func TestNearestInitiativeOwnsStage(t *testing.T) {
	outer := bd.Bead{ID: "parent", Kind: contract.KindInitiative, ExternalRef: "jira-EX-3"}
	inner := bd.Bead{ID: "child", Kind: contract.KindInitiative, Parent: outer.ID, ExternalRef: "jira-EX-1"}
	stage := bd.Bead{ID: "build", Parent: inner.ID, Title: "EX-2 dependency"}
	if got := TicketOf(stage, map[string]bd.Bead{outer.ID: outer, inner.ID: inner}); got != "EX-1" {
		t.Fatal(got)
	}
}

func TestSprintDependencyGraph(t *testing.T) {
	owned := []jira.SprintTicket{
		{Key: "EX-1", Priority: "Low"},
		{Key: "EX-2", Priority: "Medium", BlocksOn: []string{"EX-6"}},
		{Key: "EX-3", Priority: "High", Status: "On Hold"},
	}
	peers := []jira.SprintTicket{
		{Key: "EX-4", Priority: "Medium", BlocksOn: []string{"EX-1", "EX-1"}},
		{Key: "EX-5", Priority: "Medium", BlocksOn: []string{"EX-1"}},
		{Key: "EX-6", Priority: "Critical", BlocksOn: []string{"EX-4", "EX-5", "EX-1"}},
		{Key: "EX-7", Priority: "Critical", BlocksOn: []string{"EX-3"}},
	}
	ranks := rankTickets(owned, peers)
	if len(ranks) != 1 || ranks["EX-1"] == 0 {
		t.Fatal(ranks)
	}
	for _, x := range owned {
		if x.Key == "EX-1" {
			if x.Depth != 3 || x.BlockedCount != 4 || x.Inherited != "Critical" || x.Boost != 1 || x.Cycle {
				t.Fatal(x)
			}
		} else if x.Boost != 0 {
			t.Fatal("boosted held work", x)
		}
	}
	owned = []jira.SprintTicket{{Key: "EX-1", BlocksOn: []string{"EX-4"}}}
	if len(rankTickets(owned, peers)) != 0 || !owned[0].Cycle || owned[0].BlockedCount != 3 || owned[0].Boost != 0 {
		t.Fatal(owned)
	}
}

func TestSprintPromotionAcrossDispatchPaths(t *testing.T) {
	s := sprintPoll{board: SprintBoard{At: time.Now(), Tickets: []jira.SprintTicket{{Key: "EX-2", Boost: 1}}}}
	root := bd.Bead{ID: "ini", Kind: contract.KindInitiative, Priority: 3, ExternalRef: "jira-EX-2"}
	low := bd.Bead{ID: "new", Parent: root.ID, Priority: 3, Created: time.Now()}
	ordinary := bd.Bead{ID: "mid", Priority: 2}
	urgent := bd.Bead{ID: "urgent", Priority: 0}
	all := []bd.Bead{ordinary, low, urgent, root}
	native := func(b bd.Bead) int { return b.Priority }
	s.bind(all)
	got := s.byEffectivePriority(all[:3], all)
	if got[0].ID != urgent.ID || got[1].ID != low.ID || s.priority(low.ID, 3) != 1 || s.priority(low.ID, 0) != 0 {
		t.Fatal(got)
	}
	if selected := s.mergeByUrgency([]bd.Bead{ordinary}, []bd.Bead{low}, native); !selected[0].policy {
		t.Fatal(selected)
	}
	if selected := s.mergeByUrgency([]bd.Bead{low}, []bd.Bead{ordinary}, native); selected[0].policy {
		t.Fatal(selected)
	}
	s.board.GraphError = true
	s.bind(all)
	if s.priority(low.ID, 3) != 3 || s.byEffectivePriority(all[:3], all)[1].ID != ordinary.ID {
		t.Fatal("incomplete graph changed priority")
	}
	s.board.GraphError = false
	s.board.At = time.Now().Add(-11 * time.Minute)
	s.bind(all)
	if s.priority(low.ID, 3) != 3 || low.Priority != 3 {
		t.Fatal("stale boost")
	}
}

func TestSprintIdleEvidence(t *testing.T) {
	bdtest.New(t)
	tests := []struct {
		name  string
		stage Stage
		idle  bool
	}{
		{"live", Stage{Status: StatusRunning}, false},
		{"queue", Stage{Status: StatusResourceWait}, false},
		{"decision", Stage{Status: StatusAwaitingHumanDecision, Cause: "decision-record-open"}, false},
		{"claim", Stage{Status: StatusAwaitingHumanDecision, Cause: "claim-at-rest"}, true},
		{"exited", Stage{Status: StatusAwaitingHumanDecision, Cause: "autolaunched-session-ended-open"}, true},
		{"failure", Stage{Status: StatusOperationalFailure}, true},
		{"frontier", Stage{Status: StatusAwaitingPrerequisite, Cause: "off-ready-frontier"}, true},
		{"internal", Stage{Status: StatusAwaitingPrerequisite, Holders: []string{"a"}}, true},
		{"external", Stage{Status: StatusAwaitingPrerequisite, Holders: []string{"b"}}, false},
		{"manual", Stage{Status: StatusManualHold}, false},
	}
	open := map[string]bd.Bead{"a": {ID: "a", ExternalRef: "jira-EX-1"}, "b": {ID: "b", ExternalRef: "jira-EX-2"}}
	b := SprintBoard{Tickets: []jira.SprintTicket{{Key: "EX-1", Status: "In Progress"}}, Stages: map[string]Observation{"a": {Ticket: "EX-1"}, "sibling": {Ticket: "EX-1"}}}
	for _, tt := range tests {
		b.resolveOwners([]StageRow{{ID: "a", Stage: tt.stage}, {ID: "sibling", Stage: Stage{Status: StatusOperationalFailure}}}, open, SprintBoard{})
		if (b.Tickets[0].Idle != "") != tt.idle {
			t.Fatal(tt.name, b.Tickets)
		}
	}
	b.Tickets = append(b.Tickets, jira.SprintTicket{Status: "On Hold"}, jira.SprintTicket{Status: "In Progress", BlocksOn: []string{"EX-2"}}, jira.SprintTicket{Status: "In Progress", MRWait: true})
	b.resolveOwners(nil, open, SprintBoard{})
	if b.Tickets[0].Idle != "no-stage" || b.Tickets[1].Idle+b.Tickets[2].Idle+b.Tickets[3].Idle != "" {
		t.Fatal(b.Tickets)
	}
	b.MRError = true
	b.resolveOwners(nil, open, SprintBoard{})
	if b.Tickets[0].Idle != "" {
		t.Fatal("unconfirmed idle")
	}
}

// Naming an Errand's blockers must not make its ticket look active.
func TestSprintBlockedClaimStaysIdle(t *testing.T) {
	for _, holder := range []string{"near", "far", "lt"} {
		x := bd.Bead{ID: "x", Kind: contract.KindErrand, Status: "in_progress", Parent: "i1", BlockedBy: []string{holder}}
		open := idleMap([]bd.Bead{x,
			{ID: "i1", Kind: contract.KindInitiative, Status: "open", ExternalRef: "jira-EX-1"},
			{ID: "i2", Kind: contract.KindInitiative, Status: "open", ExternalRef: "jira-EX-2"},
			{ID: "near", Kind: contract.KindResearch, Status: "open", Parent: "i1"},
			{ID: "far", Kind: contract.KindResearch, Status: "open", Parent: "i2"},
			{ID: "lt", Kind: contract.KindLatch, Status: "open", Parent: "i1"},
		})
		b := SprintBoard{Tickets: []jira.SprintTicket{{Key: "EX-1", Status: "In Progress"}}, Stages: map[string]Observation{"x": {Ticket: "EX-1"}}}
		b.resolveOwners([]StageRow{{ID: "x", Stage: ProgressionEnv{Open: open}.runningHITL(x)}}, open, SprintBoard{})
		if b.Tickets[0].Idle != "no-active-stage" {
			t.Error("blocker hid a lost claim", holder)
		}
	}
}

func TestSprintHolderKindIsNotActivity(t *testing.T) {
	for _, kind := range []contract.Kind{contract.KindSignal, contract.KindErrand} {
		for _, ref := range []string{"jira-EX-1", ""} {
			h := bd.Bead{ID: "holder", Kind: kind, ExternalRef: ref, Status: "open"}
			b := SprintBoard{Tickets: []jira.SprintTicket{{Key: "EX-1", Status: "In Progress"}}, Stages: map[string]Observation{"child": {Ticket: "EX-1"}}}
			b.resolveOwners([]StageRow{{ID: "child", Stage: waitOf([]bd.Bead{h})}}, map[string]bd.Bead{h.ID: h}, SprintBoard{})
			if b.Tickets[0].Idle == "" {
				t.Fatal("failed or unowned holder hid idle work", kind, ref)
			}
		}
	}
}
