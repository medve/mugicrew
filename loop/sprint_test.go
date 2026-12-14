package loop

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/jira"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSprintRankingAndFallback(t *testing.T) {
	ts := []jira.SprintTicket{{Key: "EX-1", Priority: "Critical", BlocksOn: []string{"EX-3"}}, {Key: "EX-2", Priority: "High", Bug: true}, {Key: "EX-3", Priority: "Medium", BlocksOn: []string{"EX-4"}}, {Key: "EX-4", Priority: "Low"}, {Key: "EX-5", Status: "On Hold", Priority: "Critical"}}
	ranks := rankTickets(ts)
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
	ob.Assessment = "supported"
	if observe(r, x, "EX-1", ob, now.Add(time.Hour)).Assessment == "" || assessmentKind(r) == "" {
		t.Fatal("repeated work")
	}
	x.Updated = now.Add(time.Hour)
	if observe(r, x, "EX-1", ob, x.Updated).Assessment != "" {
		t.Fatal("stale advice")
	}
	r.Cause = "paused:manual"
	if assessmentKind(r) != "" {
		t.Fatal("manual pause touched")
	}
}

func TestQATransition(t *testing.T) {
	old := jira.SprintTicket{Key: "EX-1", Status: "In Testing", Feedback: []string{"21@first"}}
	cur := jira.SprintTicket{Key: "EX-1", Status: "In Progress", Return: "2026-12-12", Feedback: []string{"21@first"}}
	now := time.Now()
	if !pendingQA(&cur, old, now) || newFeedback(cur) {
		t.Fatal("unchanged feedback")
	}
	after := cur
	after.Feedback = []string{"21@edited"}
	after.Return = "history"
	if pendingQA(&after, cur, now.Add(time.Hour)) || !newFeedback(after) || after.Return != cur.Return || after.QAAction != "pending" {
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
