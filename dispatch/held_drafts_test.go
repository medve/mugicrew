package dispatch

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
)

var errHeld = &contract.HeldError{Err: errors.New("held")}

// failWith runs effort.fail over a bead with an offshoot Signal Draft s1 and an Errand Draft
// t1, returning the fake, the ids recorded draft.discarded and the event names.
func failWith(t *testing.T, b bd.Bead, e *effort, runErr error, setup func(*bdtest.Fake)) (*bdtest.Fake, []string, []string) {
	t.Helper()
	evs := eventlogtest.Capture(t)
	f := bdtest.New(t, bdtest.Claimed(b),
		bdtest.Draft("b1", bd.Bead{ID: "s1", Kind: contract.KindSignal, Title: "offshoot"}),
		bdtest.Draft("b1", bd.Bead{ID: "t1", Kind: contract.KindErrand, Title: "task"}))
	if setup != nil {
		setup(f)
	}
	hold(t, "b1")
	if e == nil {
		e = newEffort(b, "e1")
	}
	_ = e.fail(bdtest.Claimed(b), runErr)
	var discarded []string
	for _, ev := range *evs {
		if ev.Name == "draft.discarded" {
			discarded = append(discarded, fmt.Sprint(ev.Attrs["draft"]))
		}
	}
	slices.Sort(discarded)
	return f, discarded, eventlogtest.Names(*evs)
}

// A Build, Critique or Conflict effort that ends on a verified hold (a typed hold error, or
// the Held flag its child handed over) publishes the offshoot Signals it filed, deletes its
// other Drafts and records one draft.discarded for each. Any other failure deletes every
// Draft, whatever label the bead carries (ADR 0473 §3).
func TestHeldEffortPublishesItsSignalDrafts(t *testing.T) {
	staleHold := []string{"paused:" + bd.PausedNotBuilt}
	for _, c := range []struct {
		name        string
		kind        contract.Kind
		labels      []string
		err         error
		childHeld   bool
		wantOpen    bool
		wantDiscard []string
	}{
		{"held build", contract.KindBuild, nil, errHeld, false, true, []string{"t1"}},
		{"held critique", contract.KindCritique, nil, errHeld, false, true, []string{"t1"}},
		{"held conflict", contract.KindConflict, nil, errHeld, false, true, []string{"t1"}},
		{"held build wrapped", contract.KindBuild, nil, fmt.Errorf("run: %w", errors.Join(errors.New("x"), errHeld)), false, true, []string{"t1"}},
		{"child handed the hold over", contract.KindBuild, nil, errors.New("exit status 1"), true, true, []string{"t1"}},
		{"unheld build", contract.KindBuild, nil, errors.New("boom"), false, false, []string{"s1", "t1"}},
		{"stale hold label, unrelated failure", contract.KindBuild, staleHold, errors.New("claude exited 137"), false, false, []string{"s1", "t1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bd.Bead{ID: "b1", Kind: c.kind, Parent: "cp1", Labels: c.labels}
			e := newEffort(b, "e1")
			e.intent.Held = c.childHeld
			f, discarded, names := failWith(t, b, e, c.err, nil)
			if c.wantOpen {
				if got := f.Bead("s1"); got.Status != "open" {
					t.Errorf("signal draft = %s, want published open", got.Status)
				}
				if !slices.Contains(names, "draft.published") {
					t.Errorf("events = %v, want draft.published", names)
				}
			}
			if !slices.Equal(discarded, c.wantDiscard) {
				t.Errorf("draft.discarded ids = %v, want %v (events %v)", discarded, c.wantDiscard, names)
			}
		})
	}
}

// A failed publish keeps the Signal Drafts, deletes only the rest, and records draft.failed.
func TestHeldEffortKeepsSignalDraftsWhenPublishFails(t *testing.T) {
	b := bd.Bead{ID: "b1", Kind: contract.KindBuild, Parent: "cp1"}
	f, discarded, names := failWith(t, b, nil, errHeld, func(f *bdtest.Fake) {
		f.FailOn("Batch", "s1", errors.New("dolt: serialization failure"))
	})
	if got := f.Bead("s1"); got.Status != "deferred" {
		t.Errorf("signal draft = %s, want kept deferred after a failed publish", got.Status)
	}
	if !slices.Equal(discarded, []string{"t1"}) || !slices.Contains(names, "draft.failed") {
		t.Errorf("discarded %v, events %v; want only t1 discarded and draft.failed recorded", discarded, names)
	}
}

// The child's side: Reconcile hands a hold to its parent as the intent's Held flag.
func TestReconcileHandsAHoldOver(t *testing.T) {
	b := bd.Bead{ID: "b1", Kind: contract.KindBuild, Parent: "cp1"}
	bdtest.New(t, bdtest.Claimed(b))
	path := t.TempDir() + "/intent.json"
	crew := handCrew{err: errHeld}
	if err := Reconcile(nil, crew, b, path); !errors.Is(err, contract.ErrHeld) {
		t.Fatalf("Reconcile err = %v, want the hold", err)
	}
	var in intent
	if err := readIntent(path, &in); err != nil || !in.Held {
		t.Fatalf("intent = %+v, %v; want Held", in, err)
	}
}
