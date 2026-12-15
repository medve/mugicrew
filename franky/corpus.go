package franky

import (
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

// A previous full gate is permission to postpone SQL, never proof for a
// different tree. Recheck the cut and siblings at submission and integration.
func corpusRepair(b bd.Bead, head string) string {
	if b.Kind != contract.KindCritique || bd.CombinedOwner(b) {
		return ""
	}
	if _, ok := git.ParseBase(b.Description); ok {
		return ""
	}
	if _, ok := git.ParseTip(b.Description); ok {
		return ""
	}
	repo, err := effortRepo(b.ID)
	if err != nil {
		return ""
	}
	project, err := repo.ForgeProject()
	if err != nil || project.Host != "gitlab.com" || project.Path() != corpusRepo {
		return ""
	}
	kids, err := bd.ListChildren(b.Parent)
	if err != nil {
		return ""
	}
	return repairCut(repo, b, kids, head)
}

func repairCut(repo git.Repo, b bd.Bead, kids []bd.Bead, head string) string {
	cut, err := repo.Head(git.CutRef(b.ID))
	if err != nil || !repo.IsAncestor(cut, git.BranchName("checkpoint", b.Parent)) {
		return ""
	}
	current, err := repo.Head("HEAD")
	if err != nil || (head != "" && (head != current || head == cut)) || !repo.IsAncestor(cut, current) {
		return ""
	}
	if current != cut {
		paths, live, err := plannedPaths(repo, cut, current)
		if err != nil || len(paths) != len(live) || !onlyConnect(paths) {
			return ""
		}
	}
	sibling, covered := false, false
	for _, k := range kids {
		if k.Parent != b.Parent || k.ID == b.ID {
			continue
		}
		if k.Kind == contract.KindCritique && (k.Status == "open" || k.Status == "in_progress") && !bd.Paused(k) && !bd.CombinedOwner(k) {
			sibling = true
		}
		if covered || k.Status != "closed" || (k.Kind != contract.KindBuild && k.Kind != contract.KindCritique) {
			continue
		}
		for _, label := range k.Labels {
			tree, ok := strings.CutPrefix(label, bd.CorpusTree)
			if !ok || !verifiedCommit.MatchString(tree) {
				continue
			}
			paths, err := repo.PathsBetween(tree, cut)
			if err == nil && onlyConnect(paths) {
				covered = true
				break
			}
		}
	}
	if sibling && covered {
		return cut
	}
	return ""
}

func focusedPassed(report buildResult, receipt *contract.LocalTestReceipt) bool {
	if receipt == nil || receipt.Exit != 0 || receipt.Error != "" || receipt.Head != report.Head {
		return false
	}
	var unit, service bool
	for _, c := range report.Checks {
		if c.Status == "passed" {
			unit = unit || c.Name == "connect"
			service = service || c.Name == "integration"
		}
	}
	return unit && service
}

func onlyConnect(paths []string) bool {
	for _, p := range paths {
		if !corpusConnectPath(p) {
			return false
		}
	}
	return true
}
