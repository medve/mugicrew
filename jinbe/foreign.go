package jinbe

import (
	"errors"
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
)

// foreignLine is the key of a foreign-commits hold: one per (container, Forge tip).
func foreignLine(tip string) string { return bd.ForeignTipPrefix + tip }

// foreignHandled is the MRPresentation.Handled of a container: a closed Critique (Checkpoint)
// or closed hold Errand (Chart) keyed on the foreign tip says its commits were brought in or
// judged moot, so the push may overwrite that tip. This ends the loop when the crew's version
// of a colleague's change differs textually from theirs.
func foreignHandled(cp bd.Bead) func(tip string) (bool, error) {
	return func(tip string) (bool, error) {
		line := foreignLine(tip)
		if cp.Kind == contract.KindChart {
			return bd.ClosedErrandWithKey(cp.ID, line+"\n")
		}
		kids, err := bd.ChildrenOfKind(cp.ID, contract.KindCritique)
		if err != nil {
			return false, err
		}
		for _, k := range kids {
			if !k.Open() && hasBodyLine(k.Description, line) {
				return true, nil
			}
		}
		return false, nil
	}
}

// holdForeign files the one hold for a refused push (*git.ForeignCommits), idempotent on the
// foreign tip: a Critique blocking a Checkpoint (as fileCritique does for a failed pipeline), a
// hold Errand for a Chart (as its failed pipeline does). raiser is the bead whose land refused,
// pin the tip it tried to push and ref names the MR, or the branch before it has one. The tip
// moves when the Critique is fixed, and a fresh Review, Approval and Landing follow.
func holdForeign(raiser string, ser bd.Serializer, cp bd.Bead, pin, ref string, fc *git.ForeignCommits) error {
	title := "bring commits pushed to " + ref + " into the branch"
	var commits strings.Builder
	for _, c := range fc.Commits {
		fmt.Fprintf(&commits, "- %s %s: %s\n", c.Sha, c.Author, c.Subject)
	}
	do := fmt.Sprintf("fetch %s and bring the change of each commit above into the container's branch (cherry-pick it, or apply it by hand), naming the colleague in the commit message with a Co-authored-by line; integration squashes under our identity, so their authorship does not survive. "+
		"When a commit's purpose is already met by our branch, prefer the colleague's version; if nothing is left to pick, say so in the close reason. "+
		"Never drop a colleague's change silently.", fc.Branch)
	facts := []string{"Branch: " + fc.Branch, foreignLine(fc.Tip)}
	if cp.Kind == contract.KindChart {
		body := bd.ErrandBody("Someone pushed commits to the Chart's branch on the Forge that the Chart lacks; pushing over them would erase them, so nothing was pushed.",
			append(facts, "Commits:\n"+strings.TrimRight(commits.String(), "\n")),
			[]bd.ErrandStep{{Title: "Bring the colleague's commits into the branch.", Do: do, Ask: "is every colleague's change on the branch, or the close reason says why none is left?"}}, "")
		_, _, err := holdErrand(cp, ser, foreignLine(fc.Tip)+"\n", title, body, raiser)
		return err
	}
	open, err := bd.OpenChildrenOfKindBeads(cp.ID, contract.KindCritique)
	if err != nil {
		return err
	}
	for _, c := range open {
		if hasBodyLine(c.Description, foreignLine(fc.Tip)) {
			return nil
		}
	}
	_, err = bd.SpawnChild(cp.ID, bd.Successor{
		Kind:  contract.KindCritique,
		Title: cp.Title + ": " + title,
		Description: "Someone pushed commits to the branch on the Forge that our branch lacks; pushing over them would erase them, so nothing was pushed. Franky should " + do + " The tip then moves and a fresh Review, Approval and Landing follow.\n" +
			git.TipPin(pin) + "\n" + strings.Join(facts, "\n") + "\nCommits:\n" + commits.String(),
		DiscoveredFrom: raiser,
		Serializer:     ser,
	})
	return err
}

// foreignHeld is landed's arm for a refused push: file the hold and close the Landing
// obsolete, the MR left alone (the pipeline-failed shape). It is false when err is not one.
func foreignHeld(l, cp bd.Bead, pin string, err error, lg legs) (bool, error) {
	var fc *git.ForeignCommits
	if !errors.As(err, &fc) {
		return false, nil
	}
	iid := git.RecordedMR(l.Description)
	ref := fc.Branch
	if iid != 0 {
		ref = git.MRRef(lg.mrPath, iid)
	}
	if err := holdForeign(l.ID, bd.UnderClaim(l.ID), cp, pin, ref, fc); err != nil {
		return true, err
	}
	landOutcome(lg, l, eventlog.LandForeignCommits, iid, "branch", fc.Branch, "tip", fc.Tip, "commits", len(fc.Commits))
	return true, closeIfOpen(l, "obsolete: commits pushed to the branch")
}

// foreignHeldApproval files the hold when an Approval's MR open was refused; the error still
// returns, so the Approval does not publish without its MR. While the hold is open the loop's
// verdict (loop.leafArm) keeps the Approval from running again.
func foreignHeldApproval(container, approval bd.Bead, pin string, err error, lg legs) error {
	var fc *git.ForeignCommits
	if !errors.As(err, &fc) {
		return err
	}
	herr := bd.WithLandLock(func(land bd.Serializer) error {
		return holdForeign(approval.ID, land, container, pin, fc.Branch, fc)
	})
	if herr != nil {
		return errors.Join(err, herr)
	}
	eventlog.RecordLandOutcome(approval, eventlog.LandForeignCommits, 0, append([]any{"branch", fc.Branch, "tip", fc.Tip, "commits", len(fc.Commits)}, lg.attrs...)...)
	return err
}

// ApprovalBranchHead is container's branch head, for luffy to retire an Approval whose pin the
// branch has moved past. A branch it cannot read is "" and an error: nothing is retired then.
func ApprovalBranchHead(container bd.Bead) (string, error) {
	lg, ok, err := legsFor(container, false)
	if err != nil || !ok {
		return "", err
	}
	return lg.head("refs/heads/" + git.BranchName(string(container.Kind), container.ID))
}
