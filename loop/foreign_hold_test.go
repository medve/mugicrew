package loop

import (
	"slices"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/registry"
)

// An auto-approved Approval beside an open hold on a colleague's pushed commits (a Critique
// or hold Errand carrying a Foreign tip: line) is defect-open, so it burns no session a tick;
// any other Critique, or a closed hold, leaves it runnable as before.
func TestApprovalBesideAForeignTipHoldIsDefectOpen(t *testing.T) {
	registry.SetAutoApprove(true)
	t.Cleanup(func() { registry.SetAutoApprove(false) })
	cp := mk("cp", contract.KindCheckpoint, "open")
	approval := child(cp, "ap", contract.KindApproval, "open")
	hold := func(kind contract.Kind, status, body string) bd.Bead {
		b := child(cp, "h", kind, status)
		b.Description = body
		return b
	}
	for _, tc := range []struct {
		name string
		kid  bd.Bead
		want bool // held
	}{
		{"open foreign critique", hold(contract.KindCritique, "open", "x\nForeign tip: abc\ny\n"), true},
		{"open foreign errand", hold(contract.KindErrand, "open", "Foreign tip: abc\n"), true},
		{"closed foreign critique", hold(contract.KindCritique, "closed", "Foreign tip: abc\n"), false},
		{"open plain critique", hold(contract.KindCritique, "open", "a review finding\n"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := fakeView{kids: map[string][]bd.Bead{"cp": {approval, tc.kid}}, beads: map[string]bd.Bead{"cp": cp}}
			got, err := Judge(approval, ModeLoop, []bd.Bead{approval}, Inputs{}, view)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want && (got.Runnable || got.Cause != CauseDefectOpen || !slices.Equal(ids(got.Holders), []string{"h"})) {
				t.Errorf("got %+v holders %v, want defect-open held by h", got, ids(got.Holders))
			}
			if !tc.want && (!got.Runnable || got.Action != ActionRun) {
				t.Errorf("got %+v, want runnable", got)
			}
		})
	}
}
