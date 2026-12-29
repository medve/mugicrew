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

type chartRebaseOutcome uint8

const (
	chartRebaseDeclined chartRebaseOutcome = iota
	chartRebaseHandled
	chartRebaseInactiveLanding
)

// Try one ordinary Nami rebase per MR. Merged-results jobs can inspect the
// whole range from an old diff base, even when their tree already includes main.
func rebaseFailedChart(l, cp bd.Bead, lg legs, base string, mr *forge.MR, facts []string) (chartRebaseOutcome, error) {
	if !l.Open() || bd.Paused(l) {
		return chartRebaseInactiveLanding, nil
	}
	tip, ok := git.ParseCommit(l.Description)
	if !ok || base == "" || mr.IID <= 0 || mr.SHA != tip || mr.TargetBranch == "" {
		return chartRebaseDeclined, nil
	}
	if mr.AutoMerge || mr.Draft || strings.HasSuffix(mr.HeadPipeline.Ref, "/train") {
		return chartRebaseDeclined, nil
	}
	// The Landing may run in a detached Chart tree with an older shared config.
	root, err := git.RepoRoot()
	if err != nil {
		return chartRebaseDeclined, err
	}
	if allowed, err := loop.ProgressionSetting(root).AllowsChartRebase(cp); err != nil || !allowed {
		return chartRebaseDeclined, err
	}
	key := "Automatic CI rebase: " + git.MRRef(lg.mrPath, mr.IID) + "\n"
	origin := key + "Landing: " + l.ID + "\n"
	if outcome, canFile, err := chartRebaseRequests(cp.ID, base, tip, key, origin); err != nil || !canFile {
		return outcome, err
	}
	fork, err := chartMergeBase(lg.repo, base, tip)
	if err != nil {
		return chartRebaseDeclined, err
	}
	if fork == base || fork == tip || fork == "" {
		return chartRebaseDeclined, nil
	}
	main, mainErr := chartMainPipeline(lg.proj)
	// Serialize with TUI requests and Forge Review creation (ADR 0429).
	outcome := chartRebaseDeclined
	err = bd.WithLandLock(func(land bd.Serializer) error {
		// Usopp can close a Landing before closing its Forge Review.
		// Read the Landing after the reviews so a completed review cannot hide that close.
		reviews, reviewErr := bd.ChildrenOfKind(cp.ID, contract.KindForgeReview)
		freshLanding, err := bd.Show(l.ID)
		if err != nil {
			return err
		}
		if !freshLanding.Open() || bd.Paused(freshLanding) {
			outcome = chartRebaseInactiveLanding
			return nil
		}
		if mainErr != nil {
			return mainErr
		}
		if main == nil || main.Status != pipelineSuccess || main.SHA != base || main.Ref != mr.TargetBranch {
			return nil
		}
		var canFile bool
		outcome, canFile, err = chartRebaseRequests(cp.ID, base, tip, key, origin)
		if err != nil || !canFile {
			return err
		}
		// A human or another worker may have changed the graph or policy
		// during the remote read. Recheck the grant before filing anything.
		chart, err := bd.Show(cp.ID)
		if err != nil {
			return err
		}
		if allowed, err := loop.ProgressionSetting(root).AllowsChartRebase(chart); err != nil || !allowed {
			return err
		}
		if blocked, err := bd.OpenBlockers(chart.ID); err != nil || len(blocked) > 0 {
			return err
		}
		if reviewErr != nil || slices.ContainsFunc(reviews, bd.Bead.Unclosed) {
			return reviewErr
		}
		id, created, err := bd.SpawnChildIfAbsent(cp.ID, bd.Successor{
			Kind:           contract.KindChartConflict,
			Title:          nami.RequestedChartTitle(cp.Title),
			Description:    nami.ChartConflictBody(cp.ID, base, tip, nami.ConflictRequested, nil) + "\n" + origin + strings.Join(facts, "\n"),
			DiscoveredFrom: l.ID,
			Serializer:     land,
		})
		if err != nil {
			return err
		}
		if created {
			outcome = chartRebaseHandled
			return nil
		}
		existing, err := bd.Show(id)
		if err == nil && matchesChartRequest(existing, base, tip) {
			outcome = chartRebaseHandled
		}
		return err
	})
	return outcome, err
}

// An existing request can handle the failure. Only an unused MR with no open
// Chart-conflict can file a new automatic request.
func chartRebaseRequests(chart, base, tip, key, origin string) (outcome chartRebaseOutcome, canFile bool, err error) {
	kids, err := bd.ChildrenOfKind(chart, contract.KindChartConflict)
	if err != nil {
		return chartRebaseDeclined, false, err
	}
	for _, k := range kids {
		if strings.Contains(k.Description, origin) || matchesChartRequest(k, base, tip) {
			return chartRebaseHandled, false, nil
		}
	}
	return chartRebaseDeclined, !slices.ContainsFunc(kids, func(k bd.Bead) bool {
		return k.Open() || strings.Contains(k.Description, key)
	}), nil
}

func matchesChartRequest(k bd.Bead, base, tip string) bool {
	b, _ := git.ParseBase(k.Description)
	t, _ := git.ParseTip(k.Description)
	return k.Open() && nami.BodyVariant(k.Description) == nami.ConflictRequested && b == base && t == tip
}
