package strand

import (
	"fmt"
	"log/slog"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
)

// CarriesOrphan is whether m is an open Build or Critique the loop carries out from
// under a landed Checkpoint (ADR 0473 §2): not claimed (a running effort ends through its
// own integrate refusal), and not a Draft.
func CarriesOrphan(m bd.Bead) bool {
	return (m.Kind == contract.KindBuild || m.Kind == contract.KindCritique) &&
		m.Status != "in_progress" && m.Status != "deferred" && m.Status != "closed"
}

// CarryOrphans carries each member of the landed Checkpoint cp that CarriesOrphan to one
// offshoot Signal under cp's Initiative and closes it
// "superseded: landed before this member; carried to <signal>", so no later dispatch
// meets "Build Checkpoint is no longer active". The Signal takes the member's title and
// description and names its effort branch and that branch's head (head reads a ref in the
// repo that owns the member). It is born open, never a Draft, so it is published at once.
// Idempotent: a member already closed is not listed again, and a Signal made before a
// crash is found by its title on the member's own discovered-from edges and reused. It
// returns the ids it closed; the first failure stops the carry and the next tick retries.
func CarryOrphans(cp bd.Bead, members []bd.Bead, head func(ref string) (string, error)) ([]string, error) {
	var carried []string
	for _, m := range members {
		if !CarriesOrphan(m) {
			continue
		}
		branch := git.EffortBranch(m.ID)
		tip, err := head("refs/heads/" + branch)
		switch {
		case git.MissingRef(err):
			tip = "none (the branch was never cut or is gone)"
		case err != nil:
			return carried, err
		}
		title := m.Title + ": carried after " + cp.ID + " landed"
		body := strings.TrimSpace(m.Description) + fmt.Sprintf(
			"\n\n%s (%s) was still open when %s landed (%s), so it can no longer integrate onto it. Carried by the loop.\nBranch: %s\nHead: %s\nFix: land what this %s describes as new work; its commits, if any, are on the branch above.",
			m.ID, m.Title, cp.ID, cp.CloseReason, branch, tip, m.Kind)
		signal, _, err := bd.SpawnOffshootSignalTitledUnder(m.ID, title, body, nil)
		if err != nil {
			return carried, err
		}
		reason := bd.SupersededReason + " landed before this member; carried to " + signal
		if err := bd.ForceClose(m.ID, reason); err != nil {
			return carried, err
		}
		slog.Warn("member.carried", append(eventlog.BeadAttrs(m), "checkpoint", cp.ID, "signal", signal, "branch", branch, "head", tip)...)
		carried = append(carried, m.ID)
	}
	return carried, nil
}
