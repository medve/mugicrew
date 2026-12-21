package loop

import (
	"log/slog"
	"slices"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/nami"
	"jayulabs.org/mugicrew/rebase"
)

// Computed waits come from Judge. Reported waits can be missing from bd ready.
func (l *Loop) rebaseBehind(behind, known, runnable []bd.Bead, view View) {
	for _, b := range known {
		if b.Status == "open" && bd.PausedBy(b, bd.PausedBehindMainline) {
			behind = append(behind, b)
		}
	}
	if len(behind) == 0 {
		return
	}
	policy := ProgressionSetting(".")
	if !policy.Enabled || !policy.AutoRebase {
		return
	}
	env := ProgressionEnv{Policy: policy, Open: idleMap(known)}
	for _, b := range behind {
		key := "rebase:" + b.Parent
		if l.recentlyChecked(key, max(l.LandingPoll, time.Minute)) {
			continue
		}
		if slices.ContainsFunc(runnable, func(x bd.Bead) bool { return x.ID == b.Parent || x.Parent == b.Parent }) {
			continue
		}
		tip, required := rebaseTarget(b, env, view)
		if tip == "" {
			continue
		}
		if previous, ok := l.rebaseCurrent[b.Parent]; ok {
			repo, _ := rebase.Real.Repo(env.Open[b.Parent])
			base, err := rebase.Real.Base(repo)
			if err != nil || previous == tip+":"+base {
				continue
			}
			delete(l.rebaseCurrent, b.Parent)
		}
		l.markChecked(key)
		seams := rebase.Real
		seams.Fetch = git.Repo.FetchForAutoRebase
		out, err := rebase.Automatic(seams, b.Parent, tip, required)
		if err == nil && out.Result == rebase.AlreadyOnMain {
			if l.rebaseCurrent == nil {
				l.rebaseCurrent = map[string]string{}
			}
			l.rebaseCurrent[b.Parent] = tip + ":" + out.Base
		}
		if err != nil {
			slog.Warn("loop.auto_rebase_failed", "bead", b.ID, "checkpoint", b.Parent, "err", err)
		} else {
			slog.Info("loop.auto_rebase", "bead", b.ID, "checkpoint", b.Parent, "conflict", out.ID, "base", out.Base, "result", out.Result, "reason", out.Reason)
		}
		return // at most one remote request per tick
	}
}

func rebaseTarget(b bd.Bead, e ProgressionEnv, v View) (string, []string) {
	cp, ok := e.Open[b.Parent]
	if !ok || cp.Kind != contract.KindCheckpoint || cp.Status != "open" || bd.Paused(cp) ||
		b.Status != "open" || (b.Kind != contract.KindBuild && b.Kind != contract.KindCritique) ||
		!e.inScope(b) || e.priorityOf(b) > e.Policy.MaxPriority {
		return "", nil
	}
	if causes := bd.PausedCauses(b); len(causes) > 0 && !slices.Equal(causes, []string{bd.PausedBehindMainline}) {
		return "", nil
	}
	if id, err := bd.PausedAncestor(b, v.Bead); err != nil || id != "" {
		return "", nil
	}
	if blockers, err := blockedBy(b, v); err != nil || len(blockers) > 0 {
		return "", nil
	}
	tip, err := v.CheckpointTip(cp.ID)
	if err != nil || tip == "" {
		return "", nil
	}
	kids, err := v.Children(cp.ID)
	if err != nil {
		return "", nil
	}
	for _, k := range kids {
		if k.Open() && (k.Status == "in_progress" || k.Kind == contract.KindConflict || k.Kind == contract.KindLanding || k.Kind == contract.KindMRWatch) {
			return "", nil
		}
		if k.Kind == contract.KindConflict && nami.BodyVariant(k.Description) == nami.ConflictRequested {
			if prev, ok := git.ParseTip(k.Description); ok && prev == tip {
				return "", nil
			}
		}
	}
	var required []string
	behind, err := behindMainlineBy(b, v)
	if err != nil || len(behind) == 0 && !bd.PausedBy(b, bd.PausedBehindMainline) {
		return "", nil
	}
	for _, h := range behind {
		owner, ok, err := BlockerContainer(h.Bead, v.Bead)
		if err != nil || !ok {
			return "", nil
		}
		t, err := v.Landed(owner)
		if err != nil || !t.Landed || t.Sha == "" {
			return "", nil
		}
		required = append(required, t.Sha)
	}
	return tip, required
}

// AllowsChartRebase applies the Survey policy to a Chart already at Landing.
func (p Progression) AllowsChartRebase(chart bd.Bead) (bool, error) {
	if !p.AutoRebase || !p.Routine || !p.Covers(contract.KindSurvey) || p.Unusable != "" {
		return false, nil
	}
	env := ProgressionEnv{Policy: p, Open: map[string]bd.Bead{}}
	for b := chart; ; {
		if !b.Open() || b.Draft() || bd.Paused(b) || b.HasLabel(DecisionLabel) || env.Open[b.ID].ID != "" {
			return false, nil
		}
		env.Open[b.ID] = b
		if b.Parent == "" {
			break
		}
		parent, err := bd.Show(b.Parent)
		if err != nil {
			return false, err
		}
		b = parent
	}
	return env.inScope(chart) && env.priorityOf(chart) <= p.MaxPriority, nil
}
