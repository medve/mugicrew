package loop

import (
	"errors"
	"log/slog"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/selfexe"
	"jayulabs.org/mugicrew/testqueue"
)

func testLimits(root string) testqueue.Limits {
	return testqueue.Limits{
		Heavy: resolve(root, readTestLimit(true), 1).v,
		Light: resolve(root, readTestLimit(false), 2).v,
	}
}

func readTestLimit(heavy bool) func(string) (int, cfglayer.State) {
	return func(path string) (int, cfglayer.State) {
		var cfg struct {
			TestQueue struct{ Heavy, Light *int } `toml:"test_queue"`
		}
		if state := cfglayer.Decode(path, &cfg); state != cfglayer.Set {
			return 0, state
		}
		n := cfg.TestQueue.Light
		if heavy {
			n = cfg.TestQueue.Heavy
		}
		switch {
		case n == nil:
			return 0, cfglayer.Missing
		case *n < 0:
			slog.Warn("config.unusable", "path", path, "test_queue", *n)
			return 0, cfglayer.Unusable
		default:
			return *n, cfglayer.Set
		}
	}
}

func (l *Loop) pollTests(open []bd.Bead) (map[string]testqueue.Status, error) {
	if l.CommonDir == "" {
		return nil, nil
	}
	executable, err := selfexe.Path()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]bd.Bead, len(open))
	for _, b := range open {
		byID[b.ID] = b
	}
	lookup := func(id string) (bd.Bead, bool) { b, ok := byID[id]; return b, ok }
	q := testqueue.AtCommon(l.CommonDir)
	pollErr := q.Poll(testLimits("."), func(e testqueue.Entry) (int, bool) {
		b, ok := lookup(e.Owner)
		if !ok || b.Status != "open" || bd.Paused(b) {
			return 0, false
		}
		for parent, seen := b.Parent, map[string]bool{b.ID: true}; parent != "" && !seen[parent]; {
			seen[parent] = true
			p, ok := lookup(parent)
			if !ok || bd.Paused(p) {
				return 0, false
			}
			parent = p.Parent
		}
		p, _ := bd.EffectivePriority(b, lookup)
		return p, true
	}, executable)
	pending, err := pendingTests(q)
	return pending, errors.Join(pollErr, err)
}

func pendingTests(q testqueue.Queue) (map[string]testqueue.Status, error) {
	entries, err := q.Entries()
	if err != nil {
		return nil, err
	}
	pending := make(map[string]testqueue.Status)
	for _, e := range entries {
		if e.Status != testqueue.Done {
			pending[e.Owner] = e.Status
		}
	}
	return pending, nil
}
