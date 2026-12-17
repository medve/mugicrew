package loop

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/jira"
	"strings"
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

func resolveOwner(key string, open map[string]bd.Bead) (WorkOwner, error) {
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
	for _, x := range open {
		if x.ExternalRef != ref {
			continue
		}
		if x.Kind == contract.KindInitiative || x.Kind == contract.KindCheckpoint {
			if err := add(x.ID); err != nil {
				return WorkOwner{}, err
			}
		}
	}
	history, err := bd.HistoryByRef(ref)
	if err != nil {
		return WorkOwner{}, err
	}
	for _, x := range history {
		if x.ExternalRef != ref {
			return WorkOwner{}, errOwner
		}
		if x.Unclosed() {
			if x.Kind != contract.KindInitiative && x.Kind != contract.KindCheckpoint {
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
			origin, err = bd.Show(fields[0])
			if err != nil {
				return WorkOwner{}, err
			}
		}
		heads, err := bd.FeedbackHeads(origin)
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

func duplicateOwner(key string, open map[string]bd.Bead) (string, error) {
	o, err := resolveOwner(key, open)
	if err == nil && o.Checkpoint == "" && open[o.Initiative].ExternalRef == "jira-"+key {
		return "", nil
	}
	return o.Initiative, err
}

func (b *SprintBoard) resolveFeedback(open map[string]bd.Bead) {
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
		o, err := resolveOwner(c.Ticket, open)
		if err != nil {
			b.Gaps = append(b.Gaps, "cannot confirm feedback owner for "+c.Ticket)
			b.WorkOwners[c.Ticket] = WorkOwner{Unresolved: true}
			continue
		}
		if o.Initiative == "" {
			for _, t := range append(append([]jira.SprintTicket(nil), b.Tickets...), b.Tracked...) {
				if t.Key == c.Ticket && t.Parent != "" {
					parent, e := resolveOwner(t.Parent, open)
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
