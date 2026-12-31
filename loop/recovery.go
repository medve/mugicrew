package loop

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/jira"
	"jayulabs.org/mugicrew/session"
)

// Recovery lives in the board. A change of Jira revision or stage invalidates
// both observations. An outage breaks continuity but does not buy another try.
type Recovery struct {
	Episode, Result, Tip, Build string
	Confirmed                   bool
	LastCheck                   time.Time
	Attempts                    int
}

type recoveryResult struct{ key, episode, decision string }

func (b SprintBoard) healthy() bool { return b.Fresh() && !b.MRError && !b.GraphError }

func episode(t jira.SprintTicket, byID map[string]bd.Bead) string {
	var ids []string
	for _, x := range byID {
		if TicketOf(x, byID) == t.Key && !x.Event {
			ids = append(ids, fmt.Sprintf("%s/%s/%s/%v", x.ID, x.Status, x.Assignee, bd.PausedCauses(x)))
		}
	}
	slices.Sort(ids)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(t.Updated, t.Idle, t.MRs, ids))))
}

// Observe the input to each stopped consumer even while siblings make progress.
// One delivery check runs per poll. Unselected repairs stay pending on the board.
func (b *SprintBoard) observeRecovery(old SprintBoard, byID map[string]bd.Bead) {
	b.Recovery = map[string]Recovery{}
	view := newLiveView(tickEfforts)
	open := slices.Collect(maps.Values(byID))
	var candidates []string
	for id, o := range b.Stages {
		if prev := old.Stages[id]; prev.Cause == o.Cause && prev.Ticket == o.Ticket {
			o.Tip = prev.Tip
			b.Stages[id] = o
		}
		if retryableBuild(byID[id]) {
			candidates = append(candidates, id)
		}
	}
	slices.Sort(candidates)
	for _, t := range b.Tickets {
		r := old.Recovery[t.Key]
		if !b.healthy() {
			r.Confirmed = false
			b.Recovery[t.Key] = r
			continue
		}
		if !recoveryCandidate(t) {
			continue
		}
		var build, tip, missing string
		for _, id := range candidates {
			o, x := b.Stages[id], byID[id]
			if o.Ticket != t.Key {
				continue
			}
			prev := old.Stages[id]
			current, _ := view.CheckpointTip(x.Parent)
			if o.Tip == "" {
				o.Tip = current
			}
			b.Stages[id] = o
			if current == "" || prev.Tip == "" || prev.Cause != o.Cause || len(t.MRs) > 0 {
				continue
			}
			if current == o.Tip && !bd.PausedBy(x, bd.PausedNotBuilt) {
				continue
			}
			// Prefer a runnable consumer to a rebase. Within each group
			// the first eligible ID wins across consecutive observations.
			if build != "" && missing == "" {
				continue
			}
			if sha, hold := retryInput(x, current, open, view); hold == "" && (build == "" || sha == "") {
				build, tip, missing = id, current, sha
			}
		}
		if build == "" && t.Idle == "" {
			continue
		}
		id := episode(t, byID)
		if build != "" {
			id = retryEpisode(byID[build], tip, t.Updated, missing)
		}
		if r.Episode != id {
			r = Recovery{Episode: id, Build: build, Tip: tip}
		}
		r.Confirmed = old.healthy() && old.At.Before(b.At) && old.Recovery[t.Key].Episode == id
		b.Recovery[t.Key] = r
	}
}

func recoveryCandidate(t jira.SprintTicket) bool {
	return t.Idle != "check-owner" && t.Owner == "" && t.Updated != "" && t.Status == "In Progress" && !t.MRWait && len(t.BlocksOn) == 0
}

func retryEpisode(x bd.Bead, tip, revision, missing string) string {
	id := fmt.Sprint(x.ID, "/", tip, "/", revision, "/", x.Updated.UnixNano())
	if missing != "" {
		id += "/" + missing
	}
	return id
}

func retryableBuild(x bd.Bead) bool {
	if !session.BuildKind(x.Kind) || x.Status != "open" || x.Assignee != "" || x.HasLabel("sprint:retried") || len(bd.PausedCauses(x)) != 1 {
		return false
	}
	if bd.PausedBy(x, bd.PausedFailing) {
		return !x.HasLabel(bd.VerificationRetryUsedLabel)
	}
	h := session.HoldOf(x)
	return bd.PausedBy(x, bd.PausedNotBuilt) && h.Reason == "technical-repair" && h.Repair != ""
}

// A missing, ambiguous or unfinished handoff cannot prove delivery.
func closedSuccessor(id string, view View) bd.Bead {
	next, err := bd.SuccessorsOf(id)
	if err != nil || len(next) != 1 {
		return bd.Bead{}
	}
	b, err := view.Bead(next[0].ID)
	if err != nil || b.Status != "closed" {
		return bd.Bead{}
	}
	return b
}

// A closed Signal only hands work on. Return the proven same-repo repair
// and whether this tip contains it. An unknown ancestry proves neither.
func repairAt(x bd.Bead, tip string, view View) (string, bool) {
	repair, err := view.Bead(session.HoldOf(x).Repair)
	if err != nil || repair.Status != "closed" {
		return "", false
	}
	if repair.Kind == contract.KindSignal {
		repair = closedSuccessor(repair.ID, view)
		if repair.Kind == contract.KindChart { // Fast-lane Signals go directly to Spec.
			repair = closedSuccessor(repair.ID, view)
		}
		if repair.Kind != contract.KindSpec {
			return "", false
		}
		repair = closedSuccessor(repair.ID, view)
	}
	if repair.Kind != contract.KindCheckpoint || !strings.HasPrefix(repair.CloseReason, bd.LandedReason+" ") {
		return "", false
	}
	landed, err := view.Landed(repair)
	if err != nil || !landed.Landed || landed.Sha == "" || repair.CloseReason != bd.LandedReason+" "+landed.Sha {
		return "", false
	}
	cp, err := view.Bead(x.Parent)
	if err != nil || cp.Kind != contract.KindCheckpoint || !cp.Open() || !view.SameRepo(cp, repair) {
		return "", false
	}
	ok, err := view.Contains(cp, tip, landed.Sha)
	if err != nil {
		return "", false
	}
	return landed.Sha, ok
}

// Re-read the carriers, including hidden or deferred work. No title matching.
// A closed initiative still owns its Jira ref. Never replace it with a new one.
func recoveryOwner(t jira.SprintTicket, byID map[string]bd.Bead) (string, bool) {
	owner := ""
	for _, x := range byID {
		if TicketOf(x, byID) != t.Key {
			continue
		}
		if x.Draft() || bd.PausedBy(x, bd.PausedManual) {
			return "", false
		}
		if x.Kind == contract.KindInitiative {
			if owner != "" || x.Status != "open" || bd.Paused(x) {
				return "", false
			}
			owner = x.ID
		} else if t.Idle == "no-stage" && !x.Event {
			return "", false
		}
	}
	if owner != "" {
		x := byID[owner]
		if held, err := bd.PausedAncestor(x, bd.Show); err != nil || held != "" {
			return "", false
		}
		if deps, err := bd.OpenBlockers(owner); err != nil || len(deps) > 0 {
			return "", false
		}
	}
	return owner, true
}

func idleMap(open []bd.Bead) map[string]bd.Bead {
	m := map[string]bd.Bead{}
	for _, x := range open {
		m[x.ID] = x
	}
	return m
}

func (l *Loop) startRecovery(open []bd.Bead) bool {
	s := &l.sprint
	if !s.board.healthy() {
		return false
	}
	byID := idleMap(open)
	tickets := slices.Clone(s.board.Tickets)
	slices.SortStableFunc(tickets, func(a, b jira.SprintTicket) int {
		return s.board.Recovery[a.Key].LastCheck.Compare(s.board.Recovery[b.Key].LastCheck)
	})
	for _, t := range tickets {
		r := s.board.Recovery[t.Key]
		if !r.Confirmed || r.Attempts >= 2 || (t.Idle == "" && r.Build == "") {
			continue
		}
		if r.Result != "" && r.Result != "source-unavailable" {
			continue
		}
		if r.Build == "" && r.Episode != episode(t, byID) {
			continue
		}
		owner, ok := recoveryOwner(t, byID)
		if !ok {
			continue
		}
		mode := "ordinary"
		if r.Build != "" || owner != "" || t.Idle != "no-stage" || len(t.MRs) > 0 {
			mode = "native"
		}
		r.LastCheck = time.Now()
		s.board.Recovery[t.Key] = r
		if s.board.save(l.CommonDir) != nil {
			return false
		}
		args := append(slices.Clone(s.command[1:]), t.Key, t.Updated, mode)
		s.checking = make(chan recoveryResult, 1)
		l.running.Add(1)
		go func(ch chan recoveryResult) {
			defer l.sprintTaskDone()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			out, err := exec.CommandContext(ctx, s.command[0], args...).Output()
			decision := strings.TrimSpace(string(out))
			if err != nil || decision == "" || len(decision) > 60 || strings.Trim(decision, "abcdefghijklmnopqrstuvwxyz_") != "" {
				decision = "source-unavailable"
			}
			ch <- recoveryResult{t.Key, r.Episode, decision}
		}(s.checking)
		return true
	}
	return false
}

func (l *Loop) recordRecovery(key string, r Recovery) bool {
	b := &l.sprint.board
	b.Recovery[key] = r
	if err := b.save(l.CommonDir); err != nil {
		slog.Warn("sprint.save_failed")
		return false
	}
	slog.Info("sprint.recovery", "bead", key, "status", r.Result)
	return true
}

func (l *Loop) finishRecovery(res recoveryResult, open []bd.Bead) (repair *repairRebase) {
	s := &l.sprint
	r := s.board.Recovery[res.key]
	if l.leaving() || !s.board.healthy() || !r.Confirmed || r.Episode != res.episode {
		return
	}
	n := slices.IndexFunc(s.board.Tickets, func(t jira.SprintTicket) bool { return t.Key == res.key })
	if n < 0 {
		return
	}
	t := s.board.Tickets[n]
	if !recoveryCandidate(t) {
		return
	}
	byID := idleMap(open)
	if r.Build == "" && episode(t, byID) != r.Episode {
		return
	}
	if res.decision != "unenrolled" {
		r.Result = res.decision
		if strings.Contains(res.decision, "unavailable") || strings.Contains(res.decision, "unconfirmed") {
			r.Result = "source-unavailable"
		}
		r.Attempts++
		l.recordRecovery(t.Key, r)
		return
	}
	if l.limitHeld() {
		return
	}
	owner, ok := recoveryOwner(t, byID)
	if !ok {
		return
	}
	policy := ProgressionSetting(".")
	r.Result = "check-owner"
	if r.Build != "" && len(t.MRs) == 0 {
		r.Result, repair = resumeChangedBuild(t, r, open)
		if repair != nil {
			// A busy checkpoint must pass delivery checks again on a later poll.
			return repair
		}
	} else if t.Idle == "no-stage" && len(t.MRs) == 0 && policy.Routine && policy.Covers(contract.KindSignal) && len(policy.Labels) == 0 && len(policy.Initiatives) == 0 {
		r.Result = fileRecovery(t, r.Episode, owner)
	}
	l.recordRecovery(t.Key, r)
	return nil
}

// A missing repair is eligible only to request a rebase, never for retry.
func retryInput(build bd.Bead, tip string, open []bd.Bead, view View) (missing, hold string) {
	if bd.PausedBy(build, bd.PausedNotBuilt) {
		sha, delivered := repairAt(build, tip, view)
		if !delivered {
			if sha == "" {
				return "", "check-checkpoint"
			}
			p := ProgressionSetting(".")
			if !p.Enabled || !p.AutoRebase {
				return "", "check-eligibility"
			}
			env := ProgressionEnv{Policy: p, Open: idleMap(open)}
			if target, _ := rebaseTarget(build, env, view, sha); target != tip {
				return "", "check-eligibility"
			}
			missing = sha
		}
	}
	if !stillIdle(build) {
		return "", "check-eligibility"
	}
	ready, err := bd.Ready()
	if err != nil {
		return "", "check-eligibility"
	}
	v, err := Judge(build, ModeRunNow, Readmit(ready, open), Inputs{}, view)
	if err == nil && (v.Runnable && v.Action == ActionRetry || missing != "" && v.Cause == CauseBehindMainline) {
		return missing, ""
	}
	return "", "check-eligibility"
}

func resumeChangedBuild(t jira.SprintTicket, r Recovery, open []bd.Bead) (string, *repairRebase) {
	byID := idleMap(open)
	build := byID[r.Build]
	if TicketOf(build, byID) != t.Key || !retryableBuild(build) {
		return "check-owner", nil
	}
	view := newLiveView(tickEfforts, open)
	tip, err := view.CheckpointTip(build.Parent)
	if err != nil || tip == "" || tip != r.Tip {
		return "check-checkpoint", nil
	}
	missing, hold := retryInput(build, tip, open, view)
	if hold != "" {
		return hold, nil
	}
	if r.Episode != retryEpisode(build, tip, t.Updated, missing) {
		return "check-checkpoint", nil
	}
	fresh, err := bd.Show(build.ID)
	if err != nil || !fresh.Updated.Equal(build.Updated) || !retryableBuild(fresh) || !stillIdle(fresh) {
		return "check-owner", nil
	}
	if missing != "" {
		return "", &repairRebase{build, tip, missing, t.Key}
	}
	if bd.AddLabel(build.ID, "sprint:retried") != nil || bd.Unpause(build.ID, bd.PausedCauses(build)[0]) != nil {
		return "check-retry", nil
	}
	slog.Info("effort.resumed", "bead", build.ID, "cause", "verified-input")
	return "resumed " + build.ID, nil
}

func fileRecovery(t jira.SprintTicket, id, owner string) string {
	result := "check-owner"
	err := bd.WithLandLock(func(land bd.Serializer) error {
		open, err := bd.OpenList()
		if err != nil {
			return err
		}
		byID := idleMap(open)
		current, ok := recoveryOwner(t, byID)
		resolved, resolveErr := resolveOwner(t.Key, byID, bd.Feedback{})
		if resolveErr != nil || resolved.Held || resolved.Checkpoint != "" || resolved.Initiative != owner {
			return nil
		}
		if !ok || current != owner || episode(t, byID) != id {
			return nil
		}
		ref := "jira-" + t.Key
		history, err := bd.HistoryByRef(ref)
		if err != nil {
			return err
		}
		title := t.Key + " verify idle work " + t.Updated
		for _, x := range history {
			if x.ID == owner {
				continue
			}
			if x.Unclosed() || x.Kind == contract.KindInitiative || x.Title == title || strings.HasPrefix(x.CloseReason, bd.DuplicateReason) {
				return nil
			}
		}
		body := fmt.Sprintf(`Read the current issue with acli jira workitem view %s. Confirm it is still assigned to you, in the open sprint and In Progress. Verify Jira comments, existing ownership, prior decisions, changes and delivery against each AC before accepting. Respect holds. Reuse verified work and the existing delivery owner.

If delivered work still needs a bounded read-only observation, complete it in this turn when the existing authorization, project tools and approved inputs support it. This includes a browser observation. Before routing a gap, drafting a Spec or closing an exact duplicate through the native workflow, record the criterion, environment, revision, actual result and any gap on this Signal. Do not ask a human to repeat a check you can perform. Apart from a sign-in check left to QA below, leave work open when it needs missing access, sensitive inputs, unverified delivery or a new decision. Record the evidence and exact dependency for the existing owner.

If the issue has already moved to testing or done, its hand-off owns the remaining acceptance checks: do only the review below, then close this Signal.

If delivered, finish here. Obtain the required independent post-merge review in this turn: reuse a recorded one that read the merged revision, or start one fresh reviewer subagent on the merged diff. Record its verdict and the evidence for each criterion on this Signal, and register the reviewed scope through the established delivery workflow; if that command is refused, record the refusal and the scope here. Route a defect that the review finds before you close. Run every check you can run here. A check that needs a sign-in you do not have stays recorded as unproven for QA; it is not a question for a human. File no Chart, research, Spec or merge request for a review or evidence alone. Do not start a second implementation. If product work is missing, route only that work. No new authority, access to secrets, deployed mutations, direct Jira writes, messages or approvals.`, t.Key)
		var signal string
		if owner != "" {
			children, err := bd.ListChildren(owner)
			if err != nil {
				return err
			}
			for _, c := range children {
				if c.Unclosed() && !c.Event || c.Title == title {
					return nil
				}
			}
			signal, err = bd.SpawnChild(owner, bd.Successor{Kind: contract.KindSignal, Title: title, Description: body, Serializer: land})
			if err != nil {
				return err
			}
		} else {
			signal, err = bd.NewSignalWithRef(title, body, ref, land)
			if err != nil {
				return err
			}
		}
		result = "signal " + signal
		return nil
	})
	if err != nil {
		return "check-intake"
	}
	return result
}
func stillIdle(x bd.Bead) bool {
	if x.Status != "open" || x.Assignee != "" || bd.PausedBy(x, bd.PausedManual) {
		return false
	}
	if id, err := bd.PausedAncestor(x, bd.Show); err != nil || id != "" {
		return false
	}
	sessions, err := readSessions()
	if err != nil || sessions[x.ID].State == session.Alive {
		return false
	}
	deps, err := bd.OpenBlockers(x.ID)
	return err == nil && len(deps) == 0
}
func (l *Loop) sprintTaskDone() {
	l.running.Add(-1)
	select {
	case l.notify <- struct{}{}:
	default:
	}
}
