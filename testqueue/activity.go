package testqueue

// Activity describes a pending request using only safe diagnostic fields.
type Activity struct {
	Status  Status   `json:"-"`
	Class   Class    `json:"class"`
	Command string   `json:"command"`
	Wait    string   `json:"wait,omitempty"`
	Holders []string `json:"-"`
}

// Activities reports the resource constraints visible in a single queue snapshot.
func (q Queue) Activities(limits Limits) (map[string]Activity, error) {
	entries, err := q.Entries()
	if err != nil {
		return nil, err
	}
	return activities(entries, limits), nil
}

func activities(entries []Entry, limits Limits) map[string]Activity {
	capacity := map[Class]int{Heavy: limits.Heavy, Light: limits.Light}
	counts := make(map[Class]int)
	var running []Entry
	for _, entry := range entries {
		if entry.Status == Running {
			counts[entry.Class]++
			running = append(running, entry)
		}
	}

	pending := make(map[string]Activity)
	for _, entry := range entries {
		if entry.Status == Done {
			continue
		}
		a := Activity{Status: entry.Status, Class: entry.Class, Command: commandSignature(entry.Argv)}
		if entry.Status == Queued {
			switch {
			case capacity[entry.Class] == 0:
				a.Wait = "class-disabled"
			case counts[entry.Class] >= capacity[entry.Class]:
				a.Wait = "class-capacity"
				for _, other := range running {
					if other.Class == entry.Class {
						a.Holders = append(a.Holders, other.Owner)
					}
				}
			default:
				a.Wait = "awaiting-admission"
				entry.fixture = fixtureClaim(entry)
				if entry.waitingForCorpus() {
					a.Wait = "corpus-local-slot"
				}
				for _, other := range running {
					if entry.conflicts(other) {
						a.Wait = "fixture-conflict"
						a.Holders = append(a.Holders, other.Owner)
					}
				}
			}
		}
		pending[entry.Owner] = a
	}
	return pending
}
