package zoro

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
)

const (
	adoptionOnlyMarker        = "Slice outcome: adopted errands only"
	adoptedErrandsClosePrefix = bd.NothingToLandReason + " Adopted Errand-only Spec "
)

var adoptedErrandEntry = regexp.MustCompile(`^###[ \t]+\S[^\n]*\n+errand:[ \t]+([a-zA-Z0-9][a-zA-Z0-9_.-]*)\n+after:[ \t]+land(?:\n|$)`)

func adoptedErrandsCloseReason(spec bd.Bead) string {
	return fmt.Sprintf("%s%s (%x)", adoptedErrandsClosePrefix, spec.ID, sha256.Sum256([]byte(spec.Description)))
}

// adoptedErrandsComplete verifies the narrow adoption form with a direct
// after: land edge for every entry. The fork still judges whether the Spec
// requires Builds; this check just verifies that every listed Errand exists
// and is already ordered behind this Spec's Checkpoint.
func adoptedErrandsComplete(spec, cp bd.Bead) (bool, error) {
	if cp.Kind != contract.KindCheckpoint ||
		bd.PausedBy(cp, bd.PausedManual) || bd.PausedBy(spec, bd.PausedManual) {
		return false, nil
	}
	body := "\n" + strings.ReplaceAll(spec.Description, "\r\n", "\n") + "\n"
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "## Tasks" || strings.HasPrefix(line, "task:") {
			return false, nil
		}
	}
	const heading = "\n## Errands\n"
	_, section, found := strings.Cut(body, heading)
	if !found {
		return false, nil
	}
	ids := make(map[string]bool)
	for section = strings.Trim(section, "\n"); section != ""; section = strings.Trim(section, "\n") {
		entry := adoptedErrandEntry.FindStringSubmatch(section)
		if entry == nil || ids[entry[1]] {
			return false, nil
		}
		ids[entry[1]] = true
		section = section[len(entry[0]):]
	}
	if len(ids) == 0 {
		return false, nil
	}
	owned, err := bd.HasEdge(cp.ID, spec.ID, "caused-by")
	if err != nil || !owned {
		return false, err
	}
	waiting, err := bd.Blocking(cp.ID)
	if err != nil {
		return false, err
	}
	// After the Checkpoint closes it releases the Errands. A human may finish
	// one before the Spec's publish retries.
	recorded := !cp.Unclosed() && cp.CloseReason == adoptedErrandsCloseReason(spec)
	for id := range ids {
		if !slices.ContainsFunc(waiting, func(b bd.Bead) bool {
			return b.ID == id && b.Kind == contract.KindErrand && !b.Draft() &&
				(b.Open() || recorded && !b.Unclosed())
		}) {
			return false, nil
		}
	}
	return true, nil
}
