package loop

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/jira"
)

type Change struct {
	Observed                         time.Time
	ID, Ticket, Kind, Comment, Owner string
	Mention, Delivered               bool
}
type WatchGap struct {
	ID, Ticket string
	Since      time.Time
}

func trackedKeys(prev SprintBoard, open []bd.Bead, followups string) ([]string, bool) {
	var keys []string
	for _, b := range open {
		if k := strings.TrimPrefix(b.ExternalRef, "jira-"); b.Kind == contract.KindInitiative && strings.HasPrefix(k, prev.Project+"-") && jira.Key(k) == k {
			keys = append(keys, k)
		}
	}
	for _, t := range prev.Tickets {
		keys = append(keys, t.Key)
	}
	gap := false
	if followups != "" {
		data, err := os.ReadFile(followups)
		gap = err != nil || len(strings.TrimSpace(string(data))) == 0
		if gap {
			for _, t := range prev.Tracked {
				if t.MentionOnly {
					continue
				}
				keys = append(keys, t.Key)
			}
		}
		re := regexp.MustCompile("\\b" + regexp.QuoteMeta(prev.Project) + "-[0-9]+\\b")
		for line := range strings.SplitSeq(string(data), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "- [ ] ") && !strings.Contains(line, "| jira-comment |") {
				keys = append(keys, re.FindAllString(line, -1)...)
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys), gap
}

func (b *SprintBoard) changes(prev SprintBoard) {
	b.Pending = slices.Clone(prev.Pending)
	b.Impacts = slices.Clone(prev.Impacts)
	old := map[string]jira.SprintTicket{}
	for _, t := range slices.Concat(prev.Tickets, prev.Tracked) {
		old[t.Key] = t
	}
	for group, ts := range [][]jira.SprintTicket{b.Tickets, b.Tracked} {
		for i, t := range ts {
			before := old[t.Key]
			delete(old, t.Key)
			r, p := t.Revision, before.Revision
			add := func(kind, comment, version string, mention bool) {
				id := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{t.Key, kind, comment, version}, "/"))))[:24]
				if !slices.ContainsFunc(b.Pending, func(c Change) bool { return c.ID == id }) {
					b.Pending = append(b.Pending, Change{Observed: b.At, ID: id, Ticket: t.Key, Kind: kind, Comment: comment, Mention: mention})
				}
			}
			if p.Description != "" && r.Assignment != p.Assignment && (!t.MentionOnly || !before.MentionOnly) {
				add("assignee", "", t.Updated+r.Assignment, false)
			}
			if p.Description != "" && !t.MentionOnly {
				if r.Description != p.Description {
					add("description", "", t.Updated+r.Description, false)
				}
				if r.Links != p.Links || t.Parent != before.Parent || !sameKeys(t.BlocksOn, before.BlocksOn) {
					add("dependencies", "", t.Updated+r.Links+b.At.String(), false)
				}
				if t.Status != before.Status {
					add("status", "", t.Updated+t.Status, false)
				}
			}
			wasAssigned := slices.ContainsFunc(prev.Tickets, func(x jira.SprintTicket) bool { return x.Key == t.Key })
			if !prev.At.IsZero() && wasAssigned != (group == 0) {
				kind := "entered-scope"
				if wasAssigned {
					kind = "left-scope"
				}
				add(kind, "", t.Updated+b.At.String(), false)
			}
			if r.Gap {
				b.Gaps = append(b.Gaps, t.Key+" comments")
				ts[i].Revision.Comments = p.Comments
				continue
			}
			for id, c := range r.Comments {
				if t.MentionOnly && !c.Mention {
					continue
				}
				prior, exists := p.Comments[id]
				if exists && prior.Updated == c.Updated {
					continue
				}
				// First observations establish a baseline, but include recent asks and changes during rollout.
				if p.Comments == nil {
					stamp, err := time.Parse("2006-01-02T15:04:05.999-0700", c.Updated)
					if err != nil {
						stamp, err = time.Parse(time.RFC3339Nano, c.Updated)
					}
					if err == nil && stamp.Before(b.At.Add(-24*time.Hour)) && (prev.At.IsZero() || stamp.Before(prev.At)) {
						continue
					}
				}
				kind := "comment"
				if exists {
					kind = "comment-edited"
				}
				add(kind, id, c.Updated, c.Mention)
			}
		}
	}
	for key := range old {
		if !slices.ContainsFunc(prev.Tickets, func(t jira.SprintTicket) bool { return key == t.Key }) {
			continue
		}
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(key+"/exit/"+b.At.String())))[:24]
		b.Pending = append(b.Pending, Change{ID: id, Ticket: key, Kind: "left-scope"})
	}
}

func sameKeys(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// Receipts are separate from the loop-owned board. A reply to one revision
// cannot clear a subsequent edit, even if the loop was polling during ack.
func Acknowledge(common, id, evidence string) error {
	if !regexp.MustCompile("^[a-f0-9]{24}$").MatchString(id) || !regexp.MustCompile("^(jira|chat|bead|mr|ci|review):[A-Za-z0-9][A-Za-z0-9.:/#_-]{1,150}$").MatchString(evidence) {
		return fmt.Errorf("expected change ID and one receipt reference (no message text)")
	}
	board, err := ReadBoard(common)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(board.Pending, func(c Change) bool { return c.ID == id })
	if i < 0 {
		return fmt.Errorf("change not pending")
	}
	c := board.Pending[i]
	if c.Comment != "" && !confirmedComment.MatchString(evidence) {
		return fmt.Errorf("Jira comments require explicit user confirmation: chat:confirmed:<reply-reference>")
	}
	path := receipt(common, c)
	f, err := os.CreateTemp(filepath.Dir(path), "receipt-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(evidence)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Link(f.Name(), path); err != nil {
		if prior, e := os.ReadFile(path); e == nil && string(prior) == evidence {
			return nil
		}
	}
	return err
}

var confirmedComment = regexp.MustCompile(`^chat:confirmed:[A-Za-z0-9][A-Za-z0-9.:/#_-]*$`)

func receipt(common string, c Change) string {
	// A pre-upgrade owner receipt must never consume a pending comment.
	prefix := "handled-"
	if c.Comment != "" {
		prefix = "confirmed-"
	}
	return filepath.Join(common, "mugicrew", prefix+c.ID)
}

func (b *SprintBoard) route(common string, open []bd.Bead) {
	b.routeWith(common, open, bd.Comments, bd.AddComment)
}
func (b *SprintBoard) routeWith(common string, open []bd.Bead, read func(string) ([]bd.Comment, error), write func(string, string) error) {
	owners := map[string][]string{}
	for _, x := range open {
		if x.Kind == contract.KindInitiative && x.ExternalRef != "" {
			k := strings.TrimPrefix(x.ExternalRef, "jira-")
			owners[k] = append(owners[k], x.ID)
		}
	}
	for _, t := range slices.Concat(b.Tickets, b.Tracked) {
		if t.Parent != "" && len(owners[t.Key]) == 0 {
			owners[t.Key] = owners[t.Parent]
		}
	}
	// Keep the main loop bounded even on the first day of a busy sprint.
	budget := 4
	var pending, retry []Change
	for n := range min(len(b.Impacts), 4) {
		i := &b.Impacts[n]
		o, known := b.WorkOwners[i.Ticket]
		if known && retainedImpact(i.Change, o) {
			continue
		}
		target := o.destination()
		if !known && len(owners[i.Ticket]) == 1 {
			target = owners[i.Ticket][0]
		}
		if target == "" || o.Held || budget <= 0 || !slices.ContainsFunc(b.Tickets, func(t jira.SprintTicket) bool { return t.Key == i.Ticket }) || slices.Contains(b.Gaps, i.Ticket+" comments") {
			continue
		}
		if target != i.Owner {
			i.Owner = target
			i.Delivered = false
		}
		if !i.Delivered {
			budget--
			i.Delivered = deliverChange(i.Change, read, write)
		}
	}
	for _, c := range b.Pending {
		assigned := slices.ContainsFunc(b.Tickets, func(t jira.SprintTicket) bool { return t.Key == c.Ticket })
		incomplete := slices.Contains(b.Gaps, c.Ticket+" comments") || (!assigned && slices.Contains(b.Gaps, "tracked Jira issues"))
		if raw, err := os.ReadFile(receipt(common, c)); err == nil && len(raw) > 0 && !incomplete {
			slog.Info("sprint.handled", "ticket", c.Ticket, "change", c.ID, "receipt", string(raw))
			b.rememberImpact(c)
			b.handled = append(b.handled, c)
			continue
		}
		candidates := owners[c.Ticket]
		if resolved, ok := b.WorkOwners[c.Ticket]; ok {
			candidates = nil
			if id := resolved.destination(); id != "" {
				candidates = []string{id}
			}
		}
		if len(candidates) == 1 && c.Kind != "left-scope" {
			if c.Owner != candidates[0] {
				c.Owner = candidates[0]
				c.Delivered = false
			}
			if assigned && !incomplete && !b.WorkOwners[c.Ticket].Held && !c.Delivered && budget > 0 {
				budget--
				c.Delivered = deliverChange(c, read, write)
				if !c.Delivered {
					retry = append(retry, c)
					b.Gaps = append(b.Gaps, c.Ticket+" owner delivery")
					continue
				}
			}
		} else {
			c.Owner = ""
			c.Delivered = false
		}
		pending = append(pending, c)
	}
	b.Pending = append(pending, retry...)
}

func deliverChange(c Change, read func(string) ([]bd.Comment, error), write func(string, string) error) bool {
	note := fmt.Sprintf("Jira %s %s %s (change %s). Check the source and latest decisions before continuing. Flag requests for the user to the orchestrator. Preserve all holds and permissions.", c.Ticket, c.Kind, c.Comment, c.ID)
	legacy := note
	if c.Comment != "" || c.Kind == "description" {
		note += fmt.Sprintf(" During owner review, map confirmed scope with mugicrew record-impact %s %s CP:AC[,AC]... for all affected checkpoints. Keep unresolved decisions open. Follow README for external evidence or an explicit human no-code decision.", c.ID, c.Owner)
	}
	existing, err := read(c.Owner)
	return err == nil && (slices.ContainsFunc(existing, func(x bd.Comment) bool { return x.Text == note || x.Text == legacy }) || write(c.Owner, note) == nil)
}
func (b *SprintBoard) checkWatches(common string, byID map[string]bd.Bead, prev SprintBoard) {
	events, _, _, _, err := eventlog.ReadNewest(filepath.Join(common, "mugicrew", "events.jsonl"), 2048)
	if err != nil {
		b.Watches = prev.Watches
		b.StaleWatches = prev.StaleWatches
		b.Gaps = append(b.Gaps, "MR watch events")
		return
	}
	b.Watches = watchTimes(b.At, byID, prev.Watches, events)
	for id, at := range b.Watches {
		if b.At.Sub(at) >= 15*time.Minute {
			if !b.GraphError && b.Error == "" && watchIndependent(byID[id], byID) && slices.ContainsFunc(b.replaced, func(x bd.Bead) bool {
				return x.ID == id && x.Parent == byID[id].Parent && x.Description == byID[id].Description
			}) {
				continue
			}
			b.StaleWatches = append(b.StaleWatches, WatchGap{id, TicketOf(byID[id], byID), at})
		}
	}
}
func watchTimes(now time.Time, byID map[string]bd.Bead, prior map[string]time.Time, events []eventlog.Event) map[string]time.Time {
	out := map[string]time.Time{}
	for id, x := range byID {
		if x.Kind != contract.KindMRWatch || x.Status == "deferred" || !x.Unclosed() {
			continue
		}
		at := prior[id]
		if at.IsZero() {
			at = now
		}
		out[id] = at
	}
	for _, e := range events {
		if at, ok := out[e.Bead]; ok && e.Msg == "mrwatch.observed" && (e.Time.After(at) || prior[e.Bead].IsZero()) {
			out[e.Bead] = e.Time
		}
	}
	return out
}
