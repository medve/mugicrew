package franky

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"slices"
)

// A parallel sibling can finish first. Only a hard ordered successor can
// inherit local coverage. Review checks the combined tree even if it disappears.
func downstream(b bd.Bead, kids []bd.Bead) string {
	if b.Kind != contract.KindBuild {
		return ""
	}
	for _, k := range kids {
		if k.Parent == b.Parent && k.ID != b.ID && k.Kind == contract.KindBuild && k.Status == "open" && !bd.Paused(k) && slices.Contains(k.BlockedBy, b.ID) && !slices.Contains(k.CondBlockedBy, b.ID) {
			return k.ID
		}
	}
	return ""
}
func coverageOwner(b bd.Bead, spec string) string {
	if b.Kind != contract.KindBuild || spec == "" {
		return ""
	}
	ids, err := bd.SpecAcceptance(spec)
	if err != nil || len(ids) == 0 {
		return ""
	}
	kids, err := bd.ListChildren(b.Parent)
	if err != nil {
		return ""
	}
	return downstream(b, kids)
}
