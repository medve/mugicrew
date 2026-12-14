package zoro

import (
	"slices"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
)

const adoptedOnlySpec = "## Build-sliceable Implementation Decisions\n\nThis is a research handoff.\n\n" +
	"## Errands\n\n### Prove the allowance on dev\n\nerrand: ws-owner.4\nafter: land\n"

func TestAdoptedErrandsCompleteReadsCheckpointOwnerFromGraph(t *testing.T) {
	spec := openSpec()
	spec.Description = adoptedOnlySpec
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open"}
	errand := bd.Bead{ID: "ws-owner.4", Kind: contract.KindErrand, Status: "open", BlockedBy: []string{cp.ID}}
	f := bdtest.New(t, spec, cp, errand)
	if complete, err := adoptedErrandsComplete(spec, cp); err != nil || complete {
		t.Fatalf("unowned Checkpoint verified: %v, %v", complete, err)
	}
	if err := f.AddEdge(cp.ID, spec.ID, "caused-by"); err != nil {
		t.Fatal(err)
	}
	if complete, err := adoptedErrandsComplete(spec, cp); err != nil || !complete {
		t.Fatalf("owned Checkpoint without hydrated CausedBy not verified: %v, %v", complete, err)
	}
}

func TestReconcileSpecAdoptedErrandsOnly(t *testing.T) {
	for _, tc := range []struct {
		name        string
		description string
		marker      string
		edge        string
		kind        contract.Kind
		status      string
		reentry     bool
		hold        bool
		change      func(*bd.Bead)
		wantClose   bool
	}{
		{name: "existing adoption", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks", wantClose: true},
		{name: "reentry", description: adoptedOnlySpec, edge: "blocks", reentry: true, wantClose: true},
		{name: "Spec edited before reentry", description: "New Build requirement.\n\n" + adoptedOnlySpec, edge: "blocks", reentry: true},
		{name: "errand finished before reentry", description: adoptedOnlySpec, edge: "blocks", status: "closed", reentry: true, wantClose: true},
		{name: "reentry missing edge", description: adoptedOnlySpec, reentry: true},
		{name: "checkpoint held", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks", hold: true},
		{name: "Spec edited during slicing", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks", change: func(b *bd.Bead) {
			b.Description = "Additional Build required.\n\n" + b.Description
		}},
		{name: "Spec held during slicing", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks", change: func(b *bd.Bead) {
			b.Labels = append(b.Labels, "paused:manual")
		}},
		{name: "no marker", description: adoptedOnlySpec, edge: "blocks"},
		{name: "marker in prose", description: adoptedOnlySpec, marker: adoptionOnlyMarker + "\nNot complete", edge: "blocks"},
		{name: "missing order", description: adoptedOnlySpec, marker: adoptionOnlyMarker},
		{name: "wrong edge type", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "related"},
		{name: "wrong kind", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks", kind: contract.KindSignal},
		{name: "closed errand", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks", status: "closed"},
		{name: "draft errand", description: adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks", status: "deferred"},
		{name: "mixed entries", description: adoptedOnlySpec + "\n### File another Errand\n\nafter: land\n", marker: adoptionOnlyMarker, edge: "blocks"},
		{name: "empty section", description: "## Errands\n", marker: adoptionOnlyMarker, edge: "blocks"},
		{name: "retired form", description: "## Tasks\n\n" + adoptedOnlySpec, marker: adoptionOnlyMarker, edge: "blocks"},
		{name: "duplicate entry", description: adoptedOnlySpec + "\n### Duplicate\nerrand: ws-owner.4\nafter: land\n", marker: adoptionOnlyMarker, edge: "blocks"},
		{name: "second adoption missing", description: adoptedOnlySpec + "\n### Another Errand\nerrand: ws-owner.5\nafter: land\n", marker: adoptionOnlyMarker, edge: "blocks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := stubSpecSeams(t, &specSeamRec{}, "ws-chart", true, nil)
			cp := seedCheckpoint(f)
			if tc.hold {
				f.Mutate(cp, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
			}
			spec := openSpec()
			spec.Description = tc.description
			f.Mutate(spec.ID, func(b *bd.Bead) { b.Description = spec.Description })
			if tc.reentry {
				prior := spec
				prior.Description = adoptedOnlySpec
				f.Mutate(cp, func(b *bd.Bead) {
					b.Status, b.CloseReason = "closed", adoptedErrandsCloseReason(prior)
				})
			}

			errand := bd.Bead{ID: "ws-owner.4", Kind: tc.kind, Status: tc.status, Parent: "ws-owner",
				DiscoveredFrom: []string{"ws-other-spec"}, Labels: []string{"paused:manual"}}
			if errand.Kind == "" {
				errand.Kind = contract.KindErrand
			}
			if errand.Status == "" {
				errand.Status = "open"
			}
			f.Seed(bd.Bead{ID: "ws-owner", Kind: contract.KindInitiative, Status: "open"})
			f.Seed(errand)
			if tc.edge != "" {
				if err := f.AddEdge(errand.ID, cp, tc.edge); err != nil {
					t.Fatal(err)
				}
			}

			h := &recordingHarness{out: tc.marker}
			if tc.change != nil {
				h.lay = func() { f.Mutate(spec.ID, tc.change) }
			}
			err := reconcileSpec(stubCtx{h}, spec)
			if tc.wantClose {
				if err != nil {
					t.Fatal(err)
				}
				if b := f.Bead(cp); b.Open() || b.CloseReason != adoptedErrandsCloseReason(spec) {
					t.Fatalf("checkpoint = %+v", b)
				}
			} else if err == nil {
				t.Fatal("unverified adoption slice returned success")
			}
			if got := f.Bead(spec.ID).Open(); got == tc.wantClose {
				t.Fatalf("Spec open = %v", got)
			}
			if tc.reentry && len(h.invs) != 0 {
				t.Fatal("adoption-only re-entry ran a second slicing session")
			}
			if !tc.reentry && !tc.wantClose && !f.Bead(cp).Open() {
				t.Fatal("unverified adoption closed its Checkpoint")
			}
			if b := f.Bead(errand.ID); b.Status != errand.Status || b.Parent != errand.Parent ||
				!slices.Equal(b.DiscoveredFrom, errand.DiscoveredFrom) || !bd.PausedBy(b, bd.PausedManual) {
				t.Fatalf("adopted Errand changed status, ownership, provenance or hold: %+v", b)
			}
		})
	}
}
