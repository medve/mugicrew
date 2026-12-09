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

// A Build or Critique that ends on a verified hold (paused:not-built) publishes the
// offshoot Signals it filed, deletes its other Drafts and records one draft.discarded
// for each; an unheld failure still deletes everything (ADR 0473 §3).
func TestHeldBuildPublishesItsSignalDrafts(t *testing.T) {
	for _, c := range []struct {
		name        string
		kind        contract.Kind
		held        bool
		wantOpen    bool
		wantDiscard []string
	}{
		{"held build", contract.KindBuild, true, true, []string{"t1"}},
		{"held critique", contract.KindCritique, true, true, []string{"t1"}},
		{"unheld build", contract.KindBuild, false, false, []string{"s1", "t1"}},
		{"held non-build", contract.KindChart, true, false, []string{"s1", "t1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			evs := eventlogtest.Capture(t)
			b := bd.Bead{ID: "b1", Kind: c.kind, Parent: "cp1"}
			if c.held {
				b.Labels = []string{"paused:" + bd.PausedNotBuilt}
			}
			f := bdtest.New(t, bdtest.Claimed(b),
				bdtest.Draft("b1", bd.Bead{ID: "s1", Kind: contract.KindSignal, Title: "offshoot"}),
				bdtest.Draft("b1", bd.Bead{ID: "t1", Kind: contract.KindErrand, Title: "task"}))
			hold(t, "b1")
			e := newEffort(b, "e1")
			if err := e.fail(bdtest.Claimed(b), errors.New("held")); err == nil {
				t.Fatal("fail must return the effort's error")
			}
			if c.wantOpen {
				if got := f.Bead("s1"); got.Status != "open" {
					t.Errorf("signal draft = %s, want published open", got.Status)
				}
			}
			var discarded []string
			for _, ev := range *evs {
				if ev.Name == "draft.discarded" {
					discarded = append(discarded, fmt.Sprint(ev.Attrs["draft"]))
				}
			}
			slices.Sort(discarded)
			if !slices.Equal(discarded, c.wantDiscard) {
				t.Errorf("draft.discarded ids = %v, want %v (events %v)", discarded, c.wantDiscard, eventlogtest.Names(*evs))
			}
			if c.wantOpen && !slices.Contains(eventlogtest.Names(*evs), "draft.published") {
				t.Errorf("events = %v, want draft.published", eventlogtest.Names(*evs))
			}
		})
	}
}
