package bd

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Feedback reads just the identity and links used to route feedback. Its
// zero value reads live, including when recovery rechecks under the land lock.
type Feedback struct {
	beads  map[string]SkeletonBead
	refs   map[string][]string
	parent map[string]string
	next   map[string][]string
}

// ReadFeedback uses one snapshot for a sprint survey. Embedded bd supports
// the original point reads only. Other failures must not imply no owner.
func ReadFeedback() (Feedback, error) {
	sk, err := core.Skeleton()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.TrimSpace(string(exit.Stderr)) == "Error: 'bd sql' is not yet supported in embedded mode" {
			return Feedback{}, nil
		}
		return Feedback{}, err
	}
	f := Feedback{sk.beadMap(), map[string][]string{}, map[string]string{}, map[string][]string{}}
	for _, b := range sk.Beads {
		if b.ExternalRef != "" {
			f.refs[b.ExternalRef] = append(f.refs[b.ExternalRef], b.ID)
		}
	}
	for _, e := range sk.Edges {
		switch e.Type {
		case "parent-child":
			if p, ok := f.parent[e.From]; ok && p != e.To {
				// Keep ref and successor links so Lookup fails on this child.
				delete(f.beads, e.From)
			}
			f.parent[e.From] = e.To
		case "caused-by":
			f.next[e.To] = append(f.next[e.To], e.From)
		case "supersedes":
			f.next[e.From] = append(f.next[e.From], e.To)
		}
	}
	return f, nil
}

// Confirms checks just the path in use. OpenList predates the snapshot.
// Live reads have no second snapshot to compare.
func (f Feedback) Confirms(x Bead) bool {
	if f.beads == nil {
		return true
	}
	b, ok := f.beads[x.ID]
	return ok && b.Kind == x.Kind && b.ExternalRef == x.ExternalRef && f.parent[x.ID] == x.Parent &&
		(b.Status == "open" || b.Status == "in_progress") && b.Paused == Paused(x)
}

func (f Feedback) Lookup(id string) (Bead, error) {
	if f.beads == nil {
		return Show(id)
	}
	b, ok := f.beads[id]
	if !ok {
		return Bead{}, fmt.Errorf("missing feedback target %s", id)
	}
	return Bead{ID: id, Kind: b.Kind, Status: b.Status, ExternalRef: b.ExternalRef, CloseReason: b.CloseReason, Parent: f.parent[id]}, nil
}

func (f Feedback) History(ref string) ([]Bead, error) {
	if f.beads == nil {
		return HistoryByRef(ref)
	}
	var history []Bead
	for _, id := range f.refs[ref] {
		b, err := f.Lookup(id)
		if err != nil {
			return nil, err
		}
		history = append(history, b)
	}
	return history, nil
}

func (f Feedback) successors(id string) ([]string, error) {
	if f.beads != nil {
		return f.next[id], nil
	}
	next, err := depTargets(id, "up", "caused-by")
	if err != nil {
		return nil, err
	}
	replacements, err := depTargets(id, "down", "supersedes")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, b := range append(next, replacements...) {
		ids = append(ids, b.ID)
	}
	return ids, nil
}

// FeedbackHeads follows every published successor. LiveHead intentionally
// returns the first, which is insufficient for routing a decision.
func FeedbackHeads(origin Bead) ([]string, error) {
	return Feedback{}.Heads(origin)
}

func (f Feedback) Heads(origin Bead) ([]string, error) {
	var heads []string
	seen := map[string]bool{}
	var walk func(Bead) error
	walk = func(b Bead) error {
		if visiting, ok := seen[b.ID]; ok {
			if visiting {
				return fmt.Errorf("cyclic feedback lineage at %s", b.ID)
			}
			return nil
		}
		if len(seen) >= 128 {
			return fmt.Errorf("feedback lineage too deep")
		}
		seen[b.ID] = true
		defer func() { seen[b.ID] = false }()
		if b.Unclosed() {
			heads = append(heads, b.ID)
			return nil
		}
		next, err := f.successors(b.ID)
		if err != nil {
			return err
		}
		for _, id := range next {
			x, err := f.Lookup(id)
			if err != nil {
				return err
			}
			if err = walk(x); err != nil {
				return err
			}
		}
		return nil
	}
	err := walk(origin)
	return heads, err
}
