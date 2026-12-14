package dispatch

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
)

// Admission and the reconcile child must select the same profile. The bead
// remains a Critique throughout, including its handler, permissions and logs.
func resolveEffortProfile(p Profiled, b bd.Bead) (contract.Ctx, string, error) {
	if r, ok := p.(interface {
		ForCritique(bd.Bead) (contract.Ctx, string, error)
	}); ok && b.Kind == contract.KindCritique && b.HasLabel("finding:blocking") {
		return r.ForCritique(b)
	}
	return p.ForKind(b.Kind)
}
