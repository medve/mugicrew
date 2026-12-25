package bd

import "jayulabs.org/mugicrew/contract"

const (
	// EvidenceOnlyLine is the body line by which an approved slice (a Build, or an unpinned
	// Critique) says its whole deliverable is evidence, with no repository change (ADR 0475).
	EvidenceOnlyLine = "Deliverable: evidence only"
	// EvidenceOnlyKey is the metadata key Franky writes when it accepts such a slice: the
	// unchanged Checkpoint tip the evidence was verified on.
	EvidenceOnlyKey = "evidence_only"
	// EvidenceOnlyReason starts the close reason of an approved evidence-only Checkpoint; the
	// reviewed pin follows. It carries NothingToLandReason.
	EvidenceOnlyReason = "nothing to land: evidence only at"
)

// DeclaresEvidenceOnly is whether b's body carries EvidenceOnlyLine as a whole line.
func DeclaresEvidenceOnly(b Bead) bool { return HasBodyLine(b.Description, EvidenceOnlyLine) }

// EvidenceOnlyMembers reads a Checkpoint's children: accepted is whether a closed Build or
// Critique was accepted as evidence-only, delivered whether one other than self closed
// built without that acceptance, so it claims code.
func EvidenceOnlyMembers(kids []Bead, self string) (accepted, delivered bool) {
	for _, k := range kids {
		if k.Status != "closed" || k.ID == self || (k.Kind != contract.KindBuild && k.Kind != contract.KindCritique) {
			continue
		}
		if k.Metadata[EvidenceOnlyKey] != nil {
			accepted = true
		} else if k.CloseReason == BuiltReason {
			delivered = true
		}
	}
	return accepted, delivered
}
