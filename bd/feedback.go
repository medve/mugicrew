package bd

import "fmt"

// FeedbackHeads follows every published successor. LiveHead intentionally
// returns the first, which is insufficient for routing a decision.
func FeedbackHeads(origin Bead) ([]string, error) {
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
		next, err := depTargets(b.ID, "up", "caused-by")
		if err != nil {
			return err
		}
		replacements, err := depTargets(b.ID, "down", "supersedes")
		if err != nil {
			return err
		}
		for _, n := range append(next, replacements...) {
			x, err := Show(n.ID)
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
