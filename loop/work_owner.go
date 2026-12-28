package loop

import (
	"slices"
	"strings"
	"sync"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/jira"
)

// WorkOwner separates where feedback goes from the Initiative used for rank.
type WorkOwner struct {
	Initiative, Checkpoint string
	Held                   bool
	Unresolved             bool
}

func (o WorkOwner) destination() string {
	if o.Checkpoint != "" {
		return o.Checkpoint
	}
	return o.Initiative
}

// Only follow published membership. An unconnected Signal is not a grant
// to annotate the Initiative mentioned in its title.
func ownerPath(id string, open map[string]bd.Bead) (WorkOwner, error) {
	var o WorkOwner
	for range len(open) + 1 {
		x, ok := open[id]
		if !ok || !x.Open() || x.Draft() {
			return WorkOwner{}, errOwner
		}
		o.Held = o.Held || bd.Paused(x)
		switch x.Kind {
		case contract.KindInitiative:
			o.Initiative = id
			return o, nil
		case contract.KindCheckpoint:
			o.Checkpoint = id
		}
		if x.Parent == "" {
			break
		}
		id = x.Parent
	}
	return WorkOwner{}, errOwner
}

type ownerLookup func(string) (WorkOwner, error)

// Idle detection and feedback routing use the same graph for this sweep.
// Skip the read entirely when neither needs an owner.
func (b *SprintBoard) resolveOwners(rows []StageRow, open map[string]bd.Bead, old SprintBoard) {
	read := sync.OnceValues(bd.ReadFeedback)
	lookup := func(key string) (WorkOwner, error) {
		graph, err := read()
		if err != nil {
			return WorkOwner{}, err
		}
		return resolveOwner(key, open, graph)
	}
	b.findIdle(rows, open, old, lookup)
	b.resolveFeedback(lookup)
}

func resolveOwner(key string, open map[string]bd.Bead, graph bd.Feedback) (WorkOwner, error) {
	var owner WorkOwner
	add := func(id string) error {
		next, err := ownerPath(id, open)
		if err != nil || owner.Initiative != "" && owner.Initiative != next.Initiative || owner.Checkpoint != "" && next.Checkpoint != "" && owner.Checkpoint != next.Checkpoint {
			return errOwner
		}
		if next.Checkpoint != "" || owner.Initiative == "" {
			owner = next
		}
		return nil
	}
	ref := "jira-" + key
	history, err := graph.History(ref)
	if err != nil {
		return WorkOwner{}, err
	}
	// OpenList and history are separate reads. A changed binding must wait
	// for the next sweep, not route both tickets to the same owner.
	for _, x := range open {
		if x.ExternalRef != ref || x.Kind != contract.KindInitiative && x.Kind != contract.KindCheckpoint {
			continue
		}
		if !slices.ContainsFunc(history, func(h bd.Bead) bool {
			return h.ID == x.ID && h.Kind == x.Kind && h.Open() && !h.Draft()
		}) {
			return WorkOwner{}, errOwner
		}
	}
	for _, x := range history {
		if x.ExternalRef != ref {
			return WorkOwner{}, errOwner
		}
		if x.Unclosed() {
			if open[x.ID].ExternalRef != ref || x.Kind != contract.KindInitiative && x.Kind != contract.KindCheckpoint {
				return WorkOwner{}, errOwner
			}
			if err := add(x.ID); err != nil {
				return WorkOwner{}, err
			}
			continue
		}
		target, duplicate := strings.CutPrefix(x.CloseReason, bd.DuplicateReason+" ")
		if !duplicate && x.Kind != contract.KindSignal {
			continue
		}
		origin := x
		if duplicate {
			fields := strings.Fields(target)
			if len(fields) == 0 || strings.HasPrefix(fields[0], "-") {
				return WorkOwner{}, errOwner
			}
			origin, err = graph.Lookup(fields[0])
			if err != nil {
				return WorkOwner{}, err
			}
		}
		heads, err := graph.Heads(origin)
		if err != nil {
			return WorkOwner{}, err
		}
		if len(heads) > 0 {
			for _, head := range heads {
				if err := add(head); err != nil {
					return WorkOwner{}, err
				}
			}
		} else if duplicate {
			// A closed member can still identify an active Initiative. Never
			// infer a Checkpoint from a dead chain.
			if open[origin.Parent].Kind != contract.KindInitiative {
				return WorkOwner{}, errOwner
			}
			if err := add(origin.Parent); err != nil {
				return WorkOwner{}, err
			}
		}
	}
	return owner, nil
}

func (b *SprintBoard) resolveFeedback(lookup ownerLookup) {
	b.WorkOwners = map[string]WorkOwner{}
	changes := append([]Change(nil), b.Pending...)
	for _, i := range b.Impacts[:min(len(b.Impacts), 4)] {
		changes = append(changes, i.Change)
	}
	for _, c := range changes {
		if _, ok := b.WorkOwners[c.Ticket]; ok {
			continue
		}
		if b.GraphError || b.Error != "" {
			b.WorkOwners[c.Ticket] = WorkOwner{Unresolved: true}
			continue
		}
		o, err := lookup(c.Ticket)
		if err != nil {
			b.Gaps = append(b.Gaps, "cannot confirm feedback owner for "+c.Ticket)
			b.WorkOwners[c.Ticket] = WorkOwner{Unresolved: true}
			continue
		}
		if o.Initiative == "" {
			for _, t := range append(append([]jira.SprintTicket(nil), b.Tickets...), b.Tracked...) {
				if t.Key == c.Ticket && t.Parent != "" {
					parent, e := lookup(t.Parent)
					if e != nil {
						o.Unresolved = true
					} else {
						o = parent
					}
					break
				}
			}
		}
		b.WorkOwners[c.Ticket] = o
	}
}
