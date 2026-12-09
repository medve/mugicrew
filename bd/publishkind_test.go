package bd_test

import (
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
)

// PublishKind opens only the creator's Drafts of that kind and leaves the creator's other
// Drafts, and another creator's Drafts of the same kind, deferred; DeleteDraftsKeeping then
// deletes the rest but not the kept kind.
func TestPublishKindOpensOnlyTheKindOfTheCreator(t *testing.T) {
	f := bdtest.New(t,
		bdtest.Draft("c1", bd.Bead{ID: "s1", Kind: contract.KindSignal, Title: "mine"}),
		bdtest.Draft("c1", bd.Bead{ID: "e1", Kind: contract.KindErrand, Title: "other kind"}),
		bdtest.Draft("c2", bd.Bead{ID: "s2", Kind: contract.KindSignal, Title: "not mine"}))
	ids, err := bd.PublishKind("c1", contract.KindSignal)
	if err != nil || len(ids) != 1 || ids[0] != "s1" {
		t.Fatalf("PublishKind = %v, %v; want [s1]", ids, err)
	}
	for id, want := range map[string]string{"s1": "open", "e1": "deferred", "s2": "deferred"} {
		if got := f.Bead(id).Status; got != want {
			t.Errorf("%s = %s, want %s", id, got, want)
		}
	}
	if ids, err := bd.PublishKind("c1", contract.KindSignal); err != nil || ids != nil {
		t.Errorf("second PublishKind = %v, %v; want a no-op", ids, err)
	}

	f2 := bdtest.New(t, bdtest.Claimed(bd.Bead{ID: "c1", Kind: contract.KindBuild}),
		bdtest.Draft("c1", bd.Bead{ID: "s1", Kind: contract.KindSignal, Title: "keep"}),
		bdtest.Draft("c1", bd.Bead{ID: "e1", Kind: contract.KindErrand, Title: "drop"}))
	ids, _, err = bd.DeleteDraftsKeeping("c1", contract.KindSignal, bd.UnderClaim("c1"))
	if err != nil || len(ids) != 1 || ids[0] != "e1" {
		t.Fatalf("DeleteDraftsKeeping = %v, %v; want [e1]", ids, err)
	}
	if got := f2.Bead("s1").Status; got != "deferred" {
		t.Errorf("kept Signal Draft = %s, want deferred", got)
	}
}
