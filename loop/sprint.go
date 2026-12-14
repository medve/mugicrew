package loop

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/jira"
)

type SprintBoard struct {
	Project string
	At      time.Time
	Error   string
	MRError bool
	Tickets []jira.SprintTicket
	Stages  map[string]Observation
}
type Observation struct {
	Ticket, Kind, Cause, Next, Episode, Assessment string
	Since                                          time.Time
}
type sprintPoll struct {
	board   SprintBoard
	due     time.Time
	pending chan SprintBoard
	advice  chan assessment
	order   map[string]int
}

func boardFile(common string) string { return filepath.Join(common, "mugicrew", "sprint-board.json") }
func ReadBoard(common string) (b SprintBoard, err error) {
	raw, err := os.ReadFile(boardFile(common))
	if err != nil {
		return b, err
	}
	err = json.Unmarshal(raw, &b)
	return
}
func (b SprintBoard) save(common string) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	path := boardFile(common)
	f, err := os.CreateTemp(filepath.Dir(path), "board-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// Adapted from Chris Green's harness rankSprint (b929051). Native priority
// remains authoritative. Inherit urgency along Blocks edges before sorting.
func rankTickets(ts []jira.SprintTicket) map[string]int {
	priorities := []string{"Highest", "Critical", "Very High", "High", "Medium", "Low", "Very Low", "Lowest"}
	p := map[string]int{}
	dependents := map[string]bool{}
	for _, t := range ts {
		v := slices.Index(priorities, t.Priority)
		if v < 0 {
			v = len(priorities)
		}
		p[t.Key] = v
		for _, d := range t.BlocksOn {
			dependents[d] = true
		}
	}
	for range ts {
		changed := false
		for _, t := range ts {
			for _, d := range t.BlocksOn {
				if v, ok := p[d]; ok && p[t.Key] < v {
					p[d] = p[t.Key]
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	flag := func(x bool) int {
		if x {
			return 0
		}
		return 1
	}
	num := func(k string) int { _, n, _ := strings.Cut(k, "-"); v, _ := strconv.Atoi(n); return v }
	slices.SortStableFunc(ts, func(a, b jira.SprintTicket) int {
		return cmp.Or(p[a.Key]-p[b.Key], flag(a.Return != "")-flag(b.Return != ""), flag(a.Bug)-flag(b.Bug), flag(dependents[a.Key])-flag(dependents[b.Key]), b.Progress-a.Progress, num(a.Key)-num(b.Key))
	})
	ranks := map[string]int{}
	for i, t := range ts {
		if t.Status != "On Hold" && len(t.BlocksOn) == 0 {
			ranks[t.Key] = i + 1
		}
	}
	return ranks
}

// TicketOf only trusts explicit Jira references. A child may mention a dependency in its title.
func TicketOf(b bd.Bead, byID map[string]bd.Bead) string {
	ticket := ""
	for range len(byID) + 1 {
		if k, ok := strings.CutPrefix(b.ExternalRef, "jira-"); ok {
			if k == "" || jira.Key(k) != k {
				return ""
			}
			if b.Kind == contract.KindInitiative {
				return k
			}
			ticket = k
		}
		if b.Parent == "" {
			return ticket
		}
		var ok bool
		if b, ok = byID[b.Parent]; !ok {
			return ""
		}
	}
	return ""
}
func (s *sprintPoll) reorder(bs []bd.Bead, priority func(bd.Bead) int) {
	if len(s.order) == 0 || s.board.Error != "" || time.Since(s.board.At) > 10*time.Minute {
		return
	}
	rank := func(b bd.Bead) int {
		if n := s.order[b.ID]; n != 0 {
			return n
		}
		return len(s.board.Tickets) + 1
	}
	slices.SortStableFunc(bs, func(a, b bd.Bead) int { return cmp.Or(priority(a)-priority(b), rank(a)-rank(b)) })
}
func pollJira(prev SprintBoard) SprintBoard {
	b := SprintBoard{Project: prev.Project, At: time.Now().UTC()}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ts, err := jira.ReadSprint(ctx, b.Project, prev.Tickets, prev.At)
	if err != nil {
		b.Error = "jira-read-incomplete"
		return b
	}
	b.Tickets = ts
	b.MRError = jira.ReadMRs(ctx, ts) != nil
	return b
}
func (l *Loop) sweep(open []bd.Bead, inflight int) {
	s := &l.sprint
	if s.board.Project == "" {
		var c struct{ Sprint struct{ Project string } }
		if cfglayer.Decode(cfglayer.LocalPath("."), &c) != cfglayer.Set || !jira.ProjectKey.MatchString(c.Sprint.Project) {
			return
		}
		b, err := ReadBoard(l.CommonDir)
		if err == nil && b.Project == c.Sprint.Project {
			s.board = b
		} else {
			s.board.Project = c.Sprint.Project
		}
	}
	if s.advice != nil {
		select {
		case a := <-s.advice:
			s.advice = nil
			l.finishAdvice(a)
		default:
		}
	}
	if s.pending == nil {
		if time.Now().Before(s.due) {
			return
		}
		s.due = time.Now().Add(5 * time.Minute)
		s.pending = make(chan SprintBoard, 1)
		go func(ch chan SprintBoard, b SprintBoard) { ch <- pollJira(b) }(s.pending, s.board)
		return
	}
	var b SprintBoard
	select {
	case b = <-s.pending:
		s.pending = nil
	default:
		return
	}
	rows, err := Stages(l.limitHeld())
	if err != nil {
		b.Error = "stages-read-incomplete"
	}
	if b.Error != "" {
		slog.Warn("sprint.unavailable", "cause", b.Error)
		s.board.Error = b.Error
		s.order = nil
		if err := s.board.save(l.CommonDir); err != nil {
			slog.Warn("sprint.save_failed")
		}
		return
	}
	byID := map[string]bd.Bead{}
	for _, x := range open {
		byID[x.ID] = x
	}
	progress := map[string]int{}
	b.Stages = map[string]Observation{}
	for _, r := range rows {
		x, ok := byID[r.ID]
		if !ok {
			continue
		}
		ticket := TicketOf(x, byID)
		n := slices.Index([]string{"signal", "survey", "grilling", "chart", "spec", "build", "critique", "review", "approval", "errand"}, r.Kind)
		progress[ticket] = max(progress[ticket], n)
		old := s.board.Stages[r.ID]
		ob := observe(r, x, ticket, old, b.At)
		if old.Cause != ob.Cause {
			if old.Cause != "" && old.Next != "observe" {
				slog.Info("sprint.wait_ended", "bead", r.ID, "cause", old.Cause, "dur_ms", b.At.Sub(old.Since).Milliseconds())
			}
			slog.Info("sprint.stage", "bead", r.ID, "cause", r.Cause, "status", string(r.Status))
		}
		b.Stages[r.ID] = ob
	}
	for i := range b.Tickets {
		b.Tickets[i].Progress = progress[b.Tickets[i].Key]
	}
	ranks := rankTickets(b.Tickets)
	s.order = map[string]int{}
	for id, ob := range b.Stages {
		s.order[id] = ranks[ob.Ticket]
	}
	for i, t := range b.Tickets {
		if t.Status == "In Testing" && slices.ContainsFunc(s.board.Tickets, func(old jira.SprintTicket) bool { return old.Key == t.Key && old.Status != "In Testing" }) {
			var start time.Time
			for _, x := range byID {
				if TicketOf(x, byID) == t.Key && !x.Created.IsZero() && (start.IsZero() || x.Created.Before(start)) {
					start = x.Created
				}
			}
			attrs := []any{"bead", t.Key, "cause", "testing"}
			if !start.IsZero() && b.At.After(start) {
				attrs = append(attrs, "dur_ms", b.At.Sub(start).Milliseconds())
			}
			slog.Info("sprint.testing", attrs...)
		}
		if t.Return != "" {
			for _, old := range s.board.Tickets {
				if t.Key == old.Key {
					if pendingQA(&t, old, b.At) {
						slog.Info("sprint.qa_return", "bead", t.Key, "cause", "qa-transition", "status", "observed", "ticket", t.Key)
					}
					break
				}
			}
			if t.QAAction == "pending" && newFeedback(t) && !l.leaving() && !b.MRError {
				action, err := qaRoute(t, open)
				if err == nil && action == "verification-signal" {
					t.QAAction = action
				}
			}
			b.Tickets[i] = t
		}
	}
	s.board = b
	if err := s.board.save(l.CommonDir); err != nil {
		slog.Warn("sprint.save_failed")
		return
	}
	sessions, err := readSessions()
	if err == nil && !l.leaving() && !l.limitHeld() && s.advice == nil && newProgressionEnv(ProgressionSetting("."), open, sessions, false, inflight).Free > 0 {
		l.startAdvice(rows, byID, ranks)
	}
}
func observe(r StageRow, x bd.Bead, ticket string, old Observation, at time.Time) Observation {
	ob := Observation{Ticket: ticket, Kind: r.Kind, Cause: r.Cause, Since: at, Episode: fmt.Sprintf("%s/%d", r.Cause, x.Updated.UnixNano()), Next: "wait for owner"}
	if old.Cause == ob.Cause {
		ob.Since = old.Since
	}
	if old.Episode == ob.Episode {
		ob.Assessment = old.Assessment
	}
	switch r.Status {
	case StatusManualHold:
		ob.Next = "manual hold"
	case StatusReadyNotDispatched:
		ob.Next = "check eligibility"
	case StatusAwaitingHumanDecision:
		ob.Next = "verify decision"
	case StatusOperationalFailure, StatusVerificationIncomplete:
		ob.Next = "diagnose"
	case StatusAwaitingPrerequisite:
		ob.Next = "wait for " + strings.Join(r.Holders, ",")
	case StatusResourceWait:
		ob.Next = "wait for resource"
	case StatusRunning:
		ob.Next = "observe"
	}
	return ob
}
