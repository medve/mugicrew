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
	if handled, canFile, err := chartRebaseRequests(cp.ID, base, tip, key, origin); err != nil || !canFile {
		return handled, err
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
		alreadyHandled, canFile, err := chartRebaseRequests(cp.ID, base, tip, key, origin)
		if err != nil || !canFile {
			handled = alreadyHandled
			return err
		}
		// A human or another worker may have changed the graph or policy
		// during the remote read. Recheck the grant before filing anything.
		freshLanding, err := bd.Show(l.ID)
		if err != nil || !freshLanding.Open() || bd.Paused(freshLanding) {
			return err
		}
		chart, err := bd.Show(cp.ID)
		if err != nil {
			return err
		}
		if allowed, err := loop.ProgressionSetting(".").AllowsChartRebase(chart); err != nil || !allowed {
			return err
		}
		if blocked, err := bd.OpenBlockers(chart.ID); err != nil || len(blocked) > 0 {
			return err
		}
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

// An existing request can handle the failure. Only an unused MR with no open
// Chart-conflict can file a new automatic request.
func chartRebaseRequests(chart, base, tip, key, origin string) (handled, canFile bool, err error) {
	kids, err := bd.ChildrenOfKind(chart, contract.KindChartConflict)
	if err != nil {
		return false, false, err
	}
	for _, k := range kids {
		if strings.Contains(k.Description, origin) || matchesChartRequest(k, base, tip) {
			return true, false, nil
		}
	}
	return false, !slices.ContainsFunc(kids, func(k bd.Bead) bool {
		return k.Open() || strings.Contains(k.Description, key)
	}), nil
}

func matchesChartRequest(k bd.Bead, base, tip string) bool {
	b, _ := git.ParseBase(k.Description)
	t, _ := git.ParseTip(k.Description)
	return k.Open() && nami.BodyVariant(k.Description) == nami.ConflictRequested && b == base && t == tip
}
