package loop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	"jayulabs.org/mugicrew/session"
)

type SprintBoard struct {
	Tracked      []jira.SprintTicket  `json:",omitempty"`
	Pending      []Change             `json:",omitempty"`
	Gaps         []string             `json:",omitempty"`
	StaleWatches []WatchGap           `json:",omitempty"`
	Watches      map[string]time.Time `json:",omitempty"`
	handled      []Change
	Project      string
	At           time.Time
	Error        string
	MRError      bool
	GraphError   bool
	peers        []jira.SprintTicket
	Tickets      []jira.SprintTicket
	Stages       map[string]Observation
	Recovery     map[string]Recovery `json:",omitempty"`
}
type Observation struct {
	Ticket, Kind, Cause, Next, Tip string
	Since                          time.Time
}
type sprintPoll struct {
	board     SprintBoard
	followups string
	due       time.Time
	pending   chan SprintBoard
	order     map[string]int
	boost     map[string]int
	command   []string
	checking  chan recoveryResult
}

func boardFile(common string) string { return filepath.Join(common, "mugicrew", "sprint-board.json") }
func ReadBoard(common string) (b SprintBoard, err error) {
	raw, err := os.ReadFile(boardFile(common))
	if err != nil {
		return b, err
	}
	err = json.Unmarshal(raw, &b)
	if !b.Fresh() {
		b.clearRanking()
		for i := range b.Tickets {
			b.Tickets[i].Idle = ""
		}
	}
	return
}
func (b SprintBoard) Fresh() bool {
	age := time.Since(b.At)
	return b.Error == "" && age >= 0 && age <= 10*time.Minute
}

// Do not expose a stale dispatch recommendation via either board format.
func (b SprintBoard) clearRanking() {
	for i := range b.Tickets {
		t := &b.Tickets[i]
		t.Boost, t.Depth, t.BlockedCount, t.Inherited, t.Cycle = 0, 0, 0, "", false
	}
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

// Adapted from Chris Green's rankSprint (b929051). Follow each blocker
// downstream once per root. Shared tails count once even in a diamond.
func rankTickets(ts, peers []jira.SprintTicket) map[string]int {
	priorities := []string{"Highest", "Critical", "Very High", "High", "Medium", "Low", "Very Low", "Lowest"}
	p := map[string]int{}
	children := map[string][]string{}
	for _, t := range slices.Concat(ts, peers) {
		v := slices.Index(priorities, t.Priority)
		if v < 0 {
			v = len(priorities)
		}
		p[t.Key] = v
		for _, k := range t.BlocksOn {
			children[k] = append(children[k], t.Key)
		}
	}
	effective := map[string]int{}
	for i := range ts {
		t := &ts[i]
		best := p[t.Key]
		depth := map[string]int{}
		var visit func(string) int
		visit = func(k string) int {
			if v, seen := depth[k]; seen {
				if v < 0 {
					t.Cycle = true
				}
				return v
			}
			depth[k] = -1
			best = min(best, p[k])
			n := 0
			for _, child := range children[k] {
				n = max(n, 1+visit(child))
			}
			depth[k] = n
			return n
		}
		t.Cycle = false
		t.Depth = visit(t.Key)
		if t.Cycle {
			t.Depth = 0
		} // No finite longest chain.
		t.BlockedCount = len(depth) - 1
		effective[t.Key] = best
		t.Inherited = ""
		if best < p[t.Key] {
			t.Inherited = priorities[best]
		}
		t.Boost = 0
		if t.BlockedCount > 0 && actionable(*t) {
			t.Boost = 2
			if best <= slices.Index(priorities, "High") || t.Depth >= 2 || t.BlockedCount >= 2 {
				t.Boost = 1
			}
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
		return cmp.Or(effective[a.Key]-effective[b.Key], flag(a.Return != "")-flag(b.Return != ""), flag(a.Bug)-flag(b.Bug), b.Depth-a.Depth, b.BlockedCount-a.BlockedCount, b.Progress-a.Progress, num(a.Key)-num(b.Key))
	})
	ranks := map[string]int{}
	for i, t := range ts {
		if actionable(t) {
			ranks[t.Key] = i + 1
		}
	}
	return ranks
}

func actionable(t jira.SprintTicket) bool { return t.Status != "On Hold" && len(t.BlocksOn) == 0 }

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

// Project the latest complete board onto current lineage, including new
// children and containers. Never write Jira priority into a Beads record.
func (s *sprintPoll) bind(open []bd.Bead) {
	s.order, s.boost = nil, nil
	if !s.board.Fresh() || s.board.GraphError || len(s.board.Tickets) == 0 {
		return
	}
	byID := map[string]bd.Bead{}
	for _, b := range open {
		byID[b.ID] = b
	}
	ranks := map[string]int{}
	for i, t := range s.board.Tickets {
		if actionable(t) {
			ranks[t.Key] = i + 1
		}
	}
	s.order, s.boost = map[string]int{}, map[string]int{}
	for _, b := range open {
		if n := ranks[TicketOf(b, byID)]; n != 0 {
			s.order[b.ID] = n
			s.boost[b.ID] = s.board.Tickets[n-1].Boost
		}
	}
}

func (s *sprintPoll) priority(id string, native int) int {
	if target := s.boost[id]; target > 0 {
		return min(native, target)
	}
	return native
}

func (s *sprintPoll) compare(a, b bd.Bead, native func(bd.Bead) int) int {
	rank := func(b bd.Bead) int {
		if n := s.order[b.ID]; n > 0 {
			return n
		}
		return len(s.board.Tickets) + 1
	}
	return cmp.Or(s.priority(a.ID, native(a))-s.priority(b.ID, native(b)), rank(a)-rank(b))
}
func (s *sprintPoll) reorder(bs []bd.Bead, priority func(bd.Bead) int) {
	if len(s.order) == 0 {
		return
	}
	slices.SortStableFunc(bs, func(a, b bd.Bead) int { return s.compare(a, b, priority) })
}

func pollJira(prev SprintBoard, keys []string, gap bool) SprintBoard {
	b := SprintBoard{Project: prev.Project, At: time.Now().UTC()}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	ts, err := jira.ReadSprint(ctx, b.Project, prev.Tickets, prev.At)
	if err != nil {
		b.Error = "jira-read-incomplete"
		return b
	}
	b.Tickets = ts
	b.MRError = jira.ReadMRs(ctx, ts) != nil
	b.peers, err = jira.ReadPeers(ctx, b.Project, prev.peers, prev.At, ts)
	b.GraphError = err != nil
	if gap {
		b.Gaps = append(b.Gaps, "follow-up file")
	}
	var self string
	for _, t := range slices.Concat(ts, prev.Tickets) {
		if t.Revision.Assignment != "" {
			self = t.Revision.Assignment
			break
		}
	}
	keys = slices.DeleteFunc(keys, func(k string) bool {
		return slices.ContainsFunc(ts, func(t jira.SprintTicket) bool { return t.Key == k })
	})
	if self == "" && len(keys) > 0 {
		b.Gaps = append(b.Gaps, "Jira mention identity unavailable")
	}
	b.Tracked, err = jira.ReadTracked(ctx, b.Project, keys, prev.Tracked, prev.At, self)
	if err != nil {
		b.Gaps = append(b.Gaps, "tracked Jira issues")
		for _, t := range slices.Concat(prev.Tracked, prev.Tickets) {
			if slices.Contains(keys, t.Key) {
				t.Revision.Gap = true
				b.Tracked = append(b.Tracked, t)
			}
		}
	}
	skip := slices.Clone(keys)
	for _, t := range ts {
		skip = append(skip, t.Key)
	}
	inbox, err := jira.ReadInbox(ctx, b.Project, skip, prev.Tracked, prev.At)
	if err != nil {
		b.Gaps = append(b.Gaps, "Jira comment inbox")
		for _, t := range prev.Tracked {
			if t.MentionOnly && !slices.Contains(skip, t.Key) {
				t.Revision.Gap = true
				b.Tracked = append(b.Tracked, t)
			}
		}
	} else {
		b.Tracked = append(b.Tracked, inbox...)
	}
	b.changes(prev)
	return b
}
func (l *Loop) sweep(open []bd.Bead) {
	s := &l.sprint
	if s.board.Project == "" {
		var c struct {
			Sprint struct {
				Project   string
				Followups string
				Recovery  []string
			}
		}
		if cfglayer.Decode(cfglayer.LocalPath("."), &c) != cfglayer.Set || !jira.ProjectKey.MatchString(c.Sprint.Project) {
			return
		}
		s.command = c.Sprint.Recovery
		s.followups = c.Sprint.Followups
		b, err := ReadBoard(l.CommonDir)
		if err == nil && b.Project == c.Sprint.Project {
			s.board = b
		} else {
			s.board.Project = c.Sprint.Project
		}
	}
	if s.checking != nil {
		select {
		case result := <-s.checking:
			s.checking = nil
			l.finishRecovery(result, open)
		default:
		}
	}
	if s.pending == nil {
		if time.Now().Before(s.due) {
			return
		}
		s.due = time.Now().Add(5 * time.Minute)
		s.pending = make(chan SprintBoard, 1)
		keys, gap := trackedKeys(s.board, open, s.followups)
		go func(ch chan SprintBoard, b SprintBoard) { ch <- pollJira(b, keys, gap) }(s.pending, s.board)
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
	byID := map[string]bd.Bead{}
	for _, x := range open {
		byID[x.ID] = x
	}
	b.checkWatches(l.CommonDir, byID, s.board)
	if b.Error != "" {
		s.board.Watches, s.board.StaleWatches = b.Watches, b.StaleWatches
		slog.Warn("sprint.unavailable", "cause", b.Error)
		s.board.Error = b.Error
		s.order, s.boost = nil, nil
		if err := s.board.save(l.CommonDir); err != nil {
			slog.Warn("sprint.save_failed")
		}
		return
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
			slog.Info("sprint.stage", "bead", r.ID, "kind", r.Kind, "cause", r.Cause, "status", string(r.Status))
		}
		b.Stages[r.ID] = ob
	}
	for i := range b.Tickets {
		b.Tickets[i].Progress = progress[b.Tickets[i].Key]
	}
	rankTickets(b.Tickets, b.peers)
	if b.GraphError {
		b.clearRanking()
		slog.Warn("sprint.graph_unavailable")
	}
	b.findIdle(rows, byID, s.board)

	b.route(l.CommonDir, open)
	for i, t := range b.Tickets {
		var old jira.SprintTicket
		for _, previous := range s.board.Tickets {
			if t.Key == previous.Key {
				old = previous
				break
			}
		}
		if t.Status == "In Testing" && old.Key != "" && old.Status != "In Testing" {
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
		if t.Status == "In Testing" || t.Return != "" {
			if pendingQA(&t, old, b.At) {
				slog.Info("sprint.qa_return", "bead", t.Key, "cause", "qa-transition", "status", "observed", "ticket", t.Key)
			}
			if t.QAAction == "pending" && newFeedback(t) && !l.leaving() && !b.MRError {
				action, err := qaRoute(t, open)
				if err == nil && action == "verification-signal" {
					t.QAAction = action
					t.Idle = "" // the just-filed Signal appears in the next live graph
				}
			}
			b.Tickets[i] = t
		}
	}
	if len(s.command) > 0 {
		b.observeRecovery(s.board, byID)
	}
	s.board = b
	s.bind(open)
	if err := s.board.save(l.CommonDir); err != nil {
		slog.Warn("sprint.save_failed")
		return
	}
	for _, c := range b.handled {
		_ = os.Remove(receipt(l.CommonDir, c))
		if c.Comment != "" {
			// Discard any pre-upgrade receipt only after confirmed removal is durable.
			_ = os.Remove(receipt(l.CommonDir, Change{ID: c.ID}))
		}
	}
	if len(s.command) > 0 && !l.leaving() && s.checking == nil {
		l.startRecovery(open)
	}
}
func observe(r StageRow, x bd.Bead, ticket string, old Observation, at time.Time) Observation {
	ob := Observation{Ticket: ticket, Kind: r.Kind, Cause: r.Cause, Since: at, Next: "wait for owner"}
	if old.Cause == ob.Cause {
		ob.Since = old.Since
	}
	switch r.Status {
	case StatusManualHold:
		ob.Next = "manual hold"
	case StatusReadyNotDispatched:
		ob.Next = "check eligibility"
	case StatusAwaitingHumanDecision:
		ob.Next = "review decision"
		if len(r.Holders) > 0 {
			ob.Next = "wait for " + strings.Join(r.Holders, ",")
		}
	case StatusOperationalFailure, StatusVerificationIncomplete:
		ob.Next = "diagnose"
		if h := session.HoldOf(x); r.Cause == "paused:not-built" && h.Reason == "technical-repair" && h.Repair != "" {
			ob.Next = "wait for " + h.Repair
		}
	case StatusAwaitingPrerequisite:
		ob.Next = "wait for " + strings.Join(r.Holders, ",")
	case StatusResourceWait:
		ob.Next = "wait for resource"
	case StatusRunning:
		ob.Next = "observe"
	}
	return ob
}

// A ticket can have many stages. One live worker or a confirmed wait
// anywhere in its chain explains why it hasn't advanced. A stalled sibling,
// an unowned claim or a dependency on another idle stage does not.
func (b *SprintBoard) findIdle(rows []StageRow, open map[string]bd.Bead, old SprintBoard) {
	explained := map[string]bool{}
	seen := map[string]bool{}
	for _, r := range rows {
		key := b.Stages[r.ID].Ticket
		seen[key] = true
		// waitOf classifies by the holder's kind, even if that holder
		// has crashed. A sibling needs its own evidence below.
		if r.Status == StatusAwaitingPrerequisite || strings.HasPrefix(r.Cause, "blocked-by-") {
			for _, id := range r.Holders {
				h, ok := open[id]
				if !ok {
					continue
				}
				other := TicketOf(h, open)
				if other != "" && other != key || h.Kind == contract.KindLatch || h.Kind == contract.KindMRWatch {
					explained[key] = true
				}
			}
			continue
		}
		switch r.Status {
		case StatusReadyNotDispatched:
			if r.Cause == "loop-candidate" || strings.HasPrefix(r.Cause, "human-launch-only") {
				explained[key] = true
			}
		case StatusRunning, StatusResourceWait, StatusManualHold, StatusAwaitingExternalOwner:
			explained[key] = true
		case StatusAwaitingHumanDecision:
			if r.Cause != "claim-at-rest" && r.Cause != "autolaunched-session-ended-open" && !strings.HasPrefix(r.Cause, "turn-ended-no-closing-line") {
				explained[key] = true
			}
		}
	}
	for _, x := range open {
		if bd.PausedBy(x, bd.PausedManual) {
			explained[TicketOf(x, open)] = true
		}
	}
	for i := range b.Tickets {
		t := &b.Tickets[i]
		t.Idle, t.Owner = "", ""
		if b.MRError || t.Status != "In Progress" || len(t.BlocksOn) > 0 || explained[t.Key] {
			continue
		}
		if t.MRWait {
			continue
		}
		t.Idle = "no-active-stage"
		if !seen[t.Key] {
			t.Idle = "no-stage"
			if owner, err := duplicateOwner(t.Key, open); err != nil {
				t.Idle = "check-owner"
				b.Gaps = append(b.Gaps, "cannot confirm native owner for "+t.Key)
			} else if owner != "" {
				t.Owner, t.Idle = owner, ""
				continue
			}
		}
		if !slices.ContainsFunc(old.Tickets, func(o jira.SprintTicket) bool { return o.Key == t.Key && o.Idle == t.Idle }) {
			slog.Warn("sprint.idle", "bead", t.Key, "cause", t.Idle)
		}
	}
}

var errOwner = errors.New("unresolved duplicate owner")

// A closed Jira mirror may have been folded into another Initiative. Follow
// its recorded duplicate target, never a ticket key guessed from a title.
func duplicateOwner(key string, open map[string]bd.Bead) (string, error) {
	history, err := bd.HistoryByRef("jira-" + key)
	if err != nil {
		return "", err
	}
	owner := ""
	for _, x := range history {
		target, ok := strings.CutPrefix(x.CloseReason, bd.DuplicateReason+" ")
		if !ok || x.Status != "closed" {
			continue
		}
		ids := strings.Fields(target)
		if len(ids) == 0 || strings.HasPrefix(ids[0], "-") {
			return "", errOwner
		}
		original, err := bd.Show(ids[0])
		if err != nil {
			return "", err
		}
		head := original.Parent
		if open[head].Kind != contract.KindInitiative {
			var found bool
			head, found, err = bd.LiveHead(original.ID)
			if err != nil || !found {
				return "", errOwner
			}
		}
		if !open[head].Open() || owner != "" && owner != head {
			return "", errOwner
		}
		owner = head
	}
	return owner, nil
}
