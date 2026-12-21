package jinbe

import (
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/forge"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/loop"
	"jayulabs.org/mugicrew/nami"
)

var (
	chartMainPipeline = forge.MainPipeline
	chartMergeBase    = git.Repo.MergeBase
)

// Try one ordinary Nami rebase per MR. Merged-results jobs can inspect the
// whole range from an old diff base, even when their tree already includes main.
func rebaseFailedChart(l, cp bd.Bead, lg legs, base string, mr *forge.MR, facts []string) (bool, error) {
	tip, ok := git.ParseCommit(l.Description)
	if !ok || base == "" || mr.IID <= 0 || mr.SHA != tip || mr.TargetBranch == "" || bd.Paused(l) {
		return false, nil
	}
	if mr.AutoMerge || mr.Draft || strings.HasSuffix(mr.HeadPipeline.Ref, "/train") {
		return false, nil
	}
	if allowed, err := loop.ProgressionSetting(".").AllowsChartRebase(cp); err != nil || !allowed {
		return false, err
	}
	key := "Automatic CI rebase: " + git.MRRef(lg.mrPath, mr.IID) + "\n"
	origin := key + "Landing: " + l.ID + "\n"
	kids, err := bd.ChildrenOfKind(cp.ID, contract.KindChartConflict)
	if err != nil {
		return false, err
	}
	for _, k := range kids {
		if strings.Contains(k.Description, origin) { // resume after filing
			return true, nil
		}
		if k.Open() {
			return matchesChartRequest(k, base, tip), nil
		}
		if strings.Contains(k.Description, key) {
			return false, nil
		}
	}
	fork, err := chartMergeBase(lg.repo, base, tip)
	if err != nil {
		return false, err
	}
	if fork == base || fork == tip || fork == "" {
		return false, nil
	}
	main, err := chartMainPipeline(lg.proj)
	if err != nil {
		return false, err
	}
	if main == nil || main.Status != pipelineSuccess || main.SHA != base || main.Ref != mr.TargetBranch {
		return false, nil
	}
	// Serialize with TUI requests and Forge Review creation (ADR 0429).
	var handled bool
	err = bd.WithLandLock(func(land bd.Serializer) error {
		reviews, err := bd.ChildrenOfKind(cp.ID, contract.KindForgeReview)
		if err != nil || slices.ContainsFunc(reviews, bd.Bead.Unclosed) {
			return err
		}
		var id string
		id, handled, err = bd.SpawnChildIfAbsent(cp.ID, bd.Successor{
			Kind:           contract.KindChartConflict,
			Title:          nami.RequestedChartTitle(cp.Title),
			Description:    nami.ChartConflictBody(cp.ID, base, tip, nami.ConflictRequested, nil) + "\n" + origin + strings.Join(facts, "\n"),
			DiscoveredFrom: l.ID,
			Serializer:     land,
		})
		if err == nil && !handled {
			existing, e := bd.Show(id)
			if e != nil {
				return e
			}
			handled = matchesChartRequest(existing, base, tip)
		}
		return err
	})
	return handled, err
}

func matchesChartRequest(k bd.Bead, base, tip string) bool {
	b, _ := git.ParseBase(k.Description)
	t, _ := git.ParseTip(k.Description)
	return k.Open() && nami.BodyVariant(k.Description) == nami.ConflictRequested && b == base && t == tip
}
