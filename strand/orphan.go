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

// remnantHolds is the members an open Remnant of the Checkpoint is blocked on: the
// gitlab land's paused or running children it keeps and adopts (File, Running). They
// are the Remnant's to carry, so the loop leaves them.
func remnantHolds(cp string) (map[string]bool, error) {
	rem, have, err := bd.RemnantOf(cp)
	if err != nil || !have || !rem.Open() {
		return nil, err
	}
	blockers, err := bd.OpenBlockers(rem.ID)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, b := range blockers {
		held[b.ID] = true
	}
	return held, nil
}

// CarryOrphans carries each member of the landed Checkpoint cp that CarriesOrphan to one
// offshoot Signal under cp's Initiative and closes it
// "superseded: landed before this member; carried to <signal>", so no later dispatch
// meets "Build Checkpoint is no longer active". The Signal takes the member's title and
// description and names its effort branch and that branch's head (head reads a ref in the
// repo that owns the member). It is born open, never a Draft, so it is published at once.
// A member an open Remnant of cp is blocked on is left to the Remnant. A member is
// re-read before the Signal and again just before the close, and skipped when claimed.
// Idempotent: a member already closed is not listed again, and a Signal made before a
// crash is found by its title on the member's own discovered-from edges and reused. It
// returns the ids it closed; the first failure stops the carry and the next tick retries.
func CarryOrphans(cp bd.Bead, members []bd.Bead, head func(ref string) (string, error)) ([]string, error) {
	var carried []string
	held, err := remnantHolds(cp.ID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if !CarriesOrphan(m) || held[m.ID] {
			continue
		}
		if cur, err := bd.Show(m.ID); err != nil || !CarriesOrphan(cur) || cur.Assignee != "" {
			if err != nil {
				return carried, err
			}
			continue // claimed or closed since the caller listed it
		}
		branch := git.EffortBranch(m.ID)
		tip, err := head("refs/heads/" + branch)
		switch {
		case git.MissingRef(err):
			tip = "none (the branch was never cut or is gone)"
		case err != nil:
			return carried, err
		}
		title := carryTitle(m.Title, ": carried after "+cp.ID+" landed")
		body := strings.TrimSpace(m.Description) + fmt.Sprintf(
			"\n\n%s (%s) was still open when %s landed (%s), so it can no longer integrate onto it. Carried by the loop.\nBranch: %s\nHead: %s\nFix: land what this %s describes as new work; its commits, if any, are on the branch above.",
			m.ID, m.Title, cp.ID, cp.CloseReason, branch, tip, m.Kind)
		signal, err := carrySignal(m.ID, title, body)
		if err != nil {
			return carried, err
		}
		// Re-read just before the close: a run-now may have claimed the member since.
		if cur, err := bd.Show(m.ID); err != nil {
			return carried, err
		} else if !CarriesOrphan(cur) || cur.Assignee != "" {
			continue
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

// carryTitle is the member's title cut to leave room for suffix inside bd's 500-rune limit.
func carryTitle(title, suffix string) string {
	if r := []rune(title); len(r) > 400 {
		title = string(r[:400])
	}
	return title + suffix
}

// carrySignal files the member's carry Signal, or finds the one a crash left (by title on
// the member's discovered-from edges). A same-titled Signal that is already closed is a
// human's earlier verdict, not this carry: the member then gets a fresh one under a
// distinct title, found the same way on a re-run.
func carrySignal(member, title, body string) (string, error) {
	signal, _, err := bd.SpawnOffshootSignalTitledUnder(member, title, body, nil)
	if err != nil {
		return "", err
	}
	if cur, err := bd.Show(signal); err != nil || cur.Open() {
		return signal, err
	}
	signal, _, err = bd.SpawnOffshootSignalTitledUnder(member, title+" (carried again)", body, nil)
	return signal, err
}
