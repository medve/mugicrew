package loop

import (
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/forge"
	"jayulabs.org/mugicrew/git"
)

// Only the warning is projected away. Never close a Watch or touch a Pivot.
func covered(oldIDs, newIDs []string, oldChecks, newChecks []bd.PlannedCheck) bool {
	if len(oldIDs) == 0 || len(oldChecks) == 0 {
		return false
	}
	for _, id := range oldIDs {
		if !slices.Contains(newIDs, id) {
			return false
		}
	}
	for _, check := range oldChecks {
		if !slices.Contains(newChecks, check) {
			return false
		}
	}
	return true
}
func replacementPair(old, next *forge.MR, target, sha string) bool {
	return old != nil && next != nil && old.IID > 0 && next.IID > 0 && old.IID != next.IID && old.State == "closed" && next.State == "merged" && target != "" && old.TargetBranch == target && next.TargetBranch == target && sha != "" && (next.MergeCommitSHA == sha || next.SquashCommitSHA == sha || next.MergeCommitSHA == "" && next.SquashCommitSHA == "" && next.SHA == sha)
}
func unchanged(repo git.Repo, sha, head string) bool {
	if head == "" || !repo.IsAncestor(sha, head) {
		return false
	}
	files, err := repo.PathsBetween(sha+"^1", sha)
	if err != nil || len(files) == 0 {
		return false
	}
	changes, err := repo.PathsBetween(sha, head)
	if err != nil {
		return false
	}
	for _, path := range files {
		if slices.Contains(changes, path) {
			return false
		}
	}
	return true
}
func watchIndependent(w bd.Bead, open map[string]bd.Bead) bool {
	if w.Kind != contract.KindMRWatch || !w.Unclosed() || bd.Paused(w) || w.Parent == "" {
		return false
	}
	for _, x := range open {
		if x.ID != w.ID && (x.Parent == w.Parent || slices.Contains(x.BlockedBy, w.ID) || slices.Contains(x.BlockedBy, w.Parent) || x.ID == w.Parent) {
			return false
		}
	}
	return true
}
func replacedWatch(w bd.Bead) bool {
	old, err := bd.Show(w.Parent)
	if err != nil || old.Kind != contract.KindCheckpoint || old.Status != "closed" || bd.Paused(old) {
		return false
	}
	id, err := bd.SupersededBy(old.ID)
	if err != nil || id == "" {
		return false
	}
	cp, err := bd.Show(id)
	if err != nil || cp.Kind != contract.KindCheckpoint || cp.Status != "closed" || bd.Paused(cp) {
		return false
	}
	repo := contexts.RepoOf(old)
	if repo != contexts.RepoOf(cp) || bd.ContextOf(cp) != bd.ContextOf(old) {
		return false
	}
	plan := func(x bd.Bead) ([]string, []bd.PlannedCheck) {
		s, ok, e := bd.SpecOf(x.ID)
		if !ok || e != nil {
			return nil, nil
		}
		scope, e := bd.AcceptanceFor(x, s)
		if e != nil {
			return nil, nil
		}
		return scope.IDs, scope.Checks
	}
	ids, checks := plan(old)
	next, all := plan(cp)
	if !covered(ids, next, checks, all) || !verifiedImpact(cp, ids, time.Time{}, "") {
		return false
	}
	watches, err := bd.ChildrenOfKind(cp.ID, contract.KindMRWatch)
	if err != nil || len(watches) != 1 || watches[0].Status != "closed" {
		return false
	}
	path, a := git.RecordedMRPath(w.Description)
	p, b := git.RecordedMRPath(watches[0].Description)
	if path != p || a <= 0 || b <= 0 || a == b {
		return false
	}
	project, err := repo.ForgeProject()
	if err != nil || path != "" && path != project.Path() || path == "" && repo != "" {
		return false
	}
	sha := strings.TrimPrefix(cp.CloseReason, bd.LandedReason+" ")
	first, err := forge.GetMR(project, a)
	if err != nil || first.IID != a {
		return false
	}
	second, err := forge.GetMR(project, b)
	if err != nil || second.IID != b || !replacementPair(first, second, repo.Mainline(), sha) {
		return false
	}
	head, err := forge.BranchTip(project, repo.Mainline())
	return err == nil && unchanged(repo, sha, head)
}

// Run Forge reads in the existing background sprint poll. Evidence expires
// every poll. Loss of any read restores the technical alert.
func (b *SprintBoard) replacements(prev SprintBoard, open []bd.Bead) {
	if b.Error != "" || b.MRError || prev.GraphError {
		return
	}
	byID := map[string]bd.Bead{}
	for _, x := range open {
		byID[x.ID] = x
	}
	for id, at := range prev.Watches {
		if b.At.Sub(at) < 15*time.Minute || !watchIndependent(byID[id], byID) {
			continue
		}
		if replacedWatch(byID[id]) {
			b.replaced = append(b.replaced, byID[id])
		}
	}
}
