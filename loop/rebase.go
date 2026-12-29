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

// A delivery check authorizes one attempt on this tick and this tip only.
type repairRebase struct {
	build    bd.Bead
	tip, sha string
	ticket   string
}

// Computed waits come from Judge. Reported waits can be missing from bd ready.
func (l *Loop) rebaseBehind(behind, known, runnable []bd.Bead, view View, repair *repairRebase) {
	for _, b := range known {
		if b.Status == "open" && bd.PausedBy(b, bd.PausedBehindMainline) {
			behind = append(behind, b)
		}
	}
	if repair != nil {
		// Only this candidate would otherwise need a new delivery check.
		behind = slices.Insert(behind, 0, repair.build)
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
		// Recovery already paces its own delivery checks. A sibling may
		// have tried an unrelated rebase in the meantime.
		fromRecovery := repair != nil && b.ID == repair.build.ID
		if !fromRecovery && l.recentlyChecked(key, max(l.LandingPoll, time.Minute)) {
			continue
		}
		if slices.ContainsFunc(runnable, func(x bd.Bead) bool { return x.ID == b.Parent || x.Parent == b.Parent }) {
			continue
		}
		var tip string
		var required []string
		if fromRecovery {
			// retryInput checked this target after the delivery check.
			// Automatic checks the live tip and mainline just before filing.
			tip, required = repair.tip, []string{repair.sha}
		} else {
			tip, required = rebaseTarget(b, env, view, "")
		}
		if tip == "" {
			continue
		}
		if previous, ok := l.rebaseCurrent[b.Parent]; ok && !fromRecovery {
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
		if fromRecovery && (err != nil || out.Result == rebase.Refused || out.Result == rebase.AlreadyOnMain) {
			r := l.sprint.board.Recovery[repair.ticket]
			r.Result = "check-checkpoint"
			if err != nil {
				r.Attempts++
				r.Result = "source-unavailable"
			}
			l.recordRecovery(repair.ticket, r)
		}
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

func rebaseTarget(b bd.Bead, e ProgressionEnv, v View, repair string) (string, []string) {
	cp, ok := e.Open[b.Parent]
	if !ok || cp.Kind != contract.KindCheckpoint || cp.Status != "open" || bd.Paused(cp) ||
		b.Status != "open" || (b.Kind != contract.KindBuild && b.Kind != contract.KindCritique) ||
		!e.inScope(b) || e.priorityOf(b) > e.Policy.MaxPriority {
		return "", nil
	}
	if repair != "" {
		if !retryableBuild(b) || !bd.PausedBy(b, bd.PausedNotBuilt) {
			return "", nil
		}
	} else if causes := bd.PausedCauses(b); len(causes) > 0 && !slices.Equal(causes, []string{bd.PausedBehindMainline}) {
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
	if err != nil || repair == "" && len(behind) == 0 && !bd.PausedBy(b, bd.PausedBehindMainline) {
		return "", nil
	}
	for _, h := range behind {
		owner, ok, err := BlockerContainer(h.Bead, v.Bead)
		if err != nil || !ok {
			return "", nil
		}
		t, err := v.Landed(owner)
		if err != nil || !t.Landed || t.Sha == "" || repair != "" && t.Sha != repair {
			return "", nil
		}
		required = append(required, t.Sha)
	}
	if repair != "" {
		return tip, []string{repair}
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
