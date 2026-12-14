package loop

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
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

func (l *Loop) pollTests(open []bd.Bead, retired map[string]bool) (map[string]testqueue.Status, error) {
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
	checked, admissionErr := checkQueuedCritiques(q, open, lookup, retired)
	pollErr := q.PollWithAdmission(testLimits("."), func(e testqueue.Entry) (int, bool) {
		if retired[e.Owner] {
			return 0, false
		}
		b, ok := lookup(e.Owner)
		if !ok || !canStartQueuedTest(b, lookup) {
			return 0, false
		}
		if queuedCritique(b) && !checked[e.ID] {
			return 0, false
		}
		p, _ := bd.EffectivePriority(b, lookup)
		return p, true
	}, executable, func(e testqueue.Entry) testqueue.Rejection {
		if e.Class != testqueue.Heavy {
			return testqueue.Rejection{}
		}
		return staleTestCheckout(e, byID[e.Owner])
	})
	pending, err := pendingTests(q)
	return pending, errors.Join(pollErr, admissionErr, err)
}

func staleTestCheckout(e testqueue.Entry, b bd.Bead) testqueue.Rejection {
	repo := git.Repo(e.Dir)
	if head, err := repo.Head("HEAD"); err == nil && head != e.Head {
		return testqueue.Rejection{Cause: "stale_head", Message: fmt.Sprintf("The retained checkout moved from %s to %s. Verify and submit its current committed revision.", e.Head, head)}
	}
	// Build and Critique use the Checkpoint as their verification base. A
	// Conflict can verify a rewrite it has already published there.
	if b.Kind != contract.KindBuild && b.Kind != contract.KindCritique {
		return testqueue.Rejection{}
	}
	d, err := route.Route(b)
	if err != nil {
		return testqueue.Rejection{}
	}
	tip, err := repo.Head("refs/heads/" + d.Container)
	if err != nil || tip == e.Head {
		return testqueue.Rejection{}
	}
	if d.Mode == route.Replace {
		if d.Tip != "" && d.Tip != tip {
			return testqueue.Rejection{Cause: "stale_base", Message: fmt.Sprintf("%s moved off the pinned tip %s to %s. Check the current Critique target and submit the updated revision.", d.Container, d.Tip, tip)}
		}
		return testqueue.Rejection{}
	}
	if onTip, err := repo.Contains(e.Head, tip); err != nil || onTip {
		return testqueue.Rejection{}
	}
	// Integration can still accept an already published or no-change tree.
	headTree, headErr := repo.Head(e.Head + "^{tree}")
	tipTree, tipErr := repo.Head(tip + "^{tree}")
	if headErr != nil || tipErr != nil || headTree == tipTree {
		return testqueue.Rejection{}
	}
	return testqueue.Rejection{Cause: "stale_base", Message: fmt.Sprintf("%s is now at %s, outside the queued revision %s. Update the retained effort onto the current Checkpoint and submit verification for the updated revision.", d.Container, tip, e.Head)}
}

func canStartQueuedTest(b bd.Bead, lookup func(string) (bd.Bead, bool)) bool {
	if b.Status != "open" || bd.Paused(b) {
		return false
	}
	for parent, seen := b.Parent, map[string]bool{b.ID: true}; parent != "" && !seen[parent]; {
		seen[parent] = true
		p, ok := lookup(parent)
		if !ok || bd.Paused(p) {
			return false
		}
		parent = p.Parent
	}
	return true
}

func queuedCritique(b bd.Bead) bool {
	return b.Kind == contract.KindCritique && b.Status == "open" && b.Parent != "" && !bd.Paused(b)
}

// Check only queued requests, with no graph or Git reads under the queue lock.
// A Critique request submitted after this snapshot waits until the next poll.
func checkQueuedCritiques(q testqueue.Queue, open []bd.Bead, lookup func(string) (bd.Bead, bool), retired map[string]bool) (map[string]bool, error) {
	if len(retired) == 0 && !slices.ContainsFunc(open, queuedCritique) {
		return nil, nil
	}
	entries, err := q.Entries()
	if err != nil {
		return nil, err
	}
	view := newLiveView(nil, open)
	checked := map[string]bool{}
	var admissionErr error
	for _, e := range entries {
		if e.Status != testqueue.Queued {
			continue
		}
		if !retired[e.Owner] {
			b, ok := lookup(e.Owner)
			if !ok || !queuedCritique(b) || !canStartQueuedTest(b, lookup) {
				continue
			}
			kids, err := view.Children(b.Parent)
			if err != nil {
				admissionErr = errors.Join(admissionErr, err)
				continue
			}
			cp, err := landedCritiqueCheckpoint(b, kids, view)
			if err != nil {
				admissionErr = errors.Join(admissionErr, err)
				continue
			}
			if cp.ID == "" {
				checked[e.ID] = true
				continue
			}
		}
		// Keep a negative receipt and the checkout path for the carry. Withdraw
		// rechecks status under the queue lock so a concurrent start wins.
		if err := q.Withdraw(e.Owner, e.ID); err != nil {
			admissionErr = errors.Join(admissionErr, err)
			continue
		}
		slog.Info("test_queue.checkout_retained", "bead", e.Owner, "request", e.ID, "head", e.Head, "checkout", e.Root)
	}
	return checked, admissionErr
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
