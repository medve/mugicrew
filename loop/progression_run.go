package loop

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/dispatch"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
	"jayulabs.org/mugicrew/session"
)

// The policy step's tick half (ADR 0471): what it reads, the one shared ordering with the
// AFK picks, the launch, and the evidence events. The pure verdicts live in progression.go.

// Seams over the session table, the session start, the branch interlock and the locator,
// vars so the policy's tests run without tmux.
var (
	readSessions    = session.Sessions
	startSession    = session.StartPolicy
	claimPolicyBead = dispatch.ClaimWithToken
	tryCodexExit    = session.CodexAutoExit
	// sessionLocator is where a human finds a bead's session (progression.awaiting_decision, ps --stages).
	sessionLocator = session.Locator
	// stallAfter is how long a policy session may sit on an ended turn with no closing
	// line armed, or run a turn with no pane output, before the loop records progression.stalled.
	stallAfter = 10 * time.Minute
	// branchHolder is the worktree that holds b's branch checked out: ("", false) when
	// none does, when b's route has no branch, or when the read fails (the start then
	// meets the interlock itself).
	branchHolder = func(b bd.Bead) (path string, busy bool) {
		d, err := route.Route(b)
		if err != nil || d.Branch == "" {
			return "", false
		}
		h, ok, err := contexts.WorktreeOn(contexts.Owner(b, d.Container), d.Branch)
		if err != nil || !ok {
			return "", false
		}
		return h.Path, true
	}
	// errandRootHolder is the repo root when another policy-launched Errand's session is live:
	// an Errand works at the root checkout with no worktree of its own, so the policy gives a
	// root one at a time (ADR 0471 item 21). ("", false) when none is. A session table or a
	// bead that cannot be read holds the Errand, as an unreadable ancestor does: a launch
	// never runs on a guess.
	errandRootHolder = func(b bd.Bead) (root string, busy bool) {
		root, err := git.RepoRoot()
		if err != nil {
			root = "."
		}
		sessions, err := readSessions()
		if err != nil {
			return root, true
		}
		for id, s := range sessions {
			if id == b.ID || s.State != session.Alive {
				continue
			}
			x, err := bd.Show(id)
			if err != nil {
				return root, true
			}
			if x.Kind == contract.KindErrand { // any live Errand session: limited (label given back) or a human's too
				return root, true
			}
		}
		return "", false
	}
)

// errNotLaunchable is a launch that stopped before it started anything for a reason
// that is the bead's current state, not a failure: it counts toward no pause.
var errNotLaunchable = errors.New("not launchable")

// launched is the loop's memory of one policy launch, only to tell its evidence
// stages apart in events: dispatch accepted, work started, ended. A restart forgets
// it; the report re-derives every state from the graph.
type launched struct {
	bead    bd.Bead
	at      time.Time
	started bool
	exited  bool
}

// policyPlan is the policy half of a tick up to the launch: the env, and the eligible
// ready beads in launch order. It also records the evidence events (started, ended,
// awaiting a decision, limited, stalled). on is false when the policy is off or the
// session table is unreadable (capacity unknown): nothing is launched, and the AFK path
// is untouched.
func (l *Loop) policyPlan(ready, open []bd.Bead, busy int) (env ProgressionEnv, eligible []bd.Bead, on bool) {
	pol := ProgressionSetting(".")
	if !pol.Enabled {
		return ProgressionEnv{}, nil, false
	}
	sessions, err := readSessions()
	if err != nil {
		slog.Warn("progression.sessions_unreadable", "err", err.Error())
		return ProgressionEnv{}, nil, false
	}
	env = newProgressionEnv(pol, open, sessions, false, busy)
	l.reviewLaunched(env)
	if delay := AutoExitSetting(".").D; delay > 0 && !l.leaving() {
		l.autoExitCodex(env, delay)
	}
	l.noticeTurns(env)
	l.watch(env)
	env.Limited = l.limitHeld() // after the turns: a session that ended on the limit holds it
	seen := map[string]bool{}
	for _, b := range ready {
		if b.Event || b.Status != "open" || !pol.Covers(b.Kind) {
			continue
		}
		// Ready supplies membership and can omit dependency edges.
		if b.Kind == contract.KindGrilling || b.Kind == contract.KindPrototype {
			full, found := env.Open[b.ID]
			if !found || full.Kind != b.Kind || full.Status != "open" {
				continue
			}
			b = full
		}
		seen[b.ID] = true
		st, ok := env.HITLStage(b)
		l.noteWait(b, st, ok)
		if ok {
			eligible = append(eligible, b)
		}
	}
	l.pruneWaits(seen)
	eligible = env.order(eligible)
	l.sprint.reorder(eligible, env.priorityOf)
	return env, eligible, true
}

func (l *Loop) autoExitCodex(env ProgressionEnv, delay time.Duration) {
	quietSince := now().Add(-delay)
	for id, s := range env.Sessions {
		b, open := env.Open[id]
		// Codex chooses its own thread id, so new sessions have no MugiCrew
		// session id. The actual policy launch is also verified on the pane.
		// Errands can close their own bead before printing the final banner.
		// The pane marker and fresh bead read are still required in that case.
		if (open && (!b.HasLabel(ProgressionLaunchedLabel) || bd.Paused(b))) || s.State != session.Alive || s.Session != "" ||
			s.Resumed || s.Closing || s.Waiting != session.NotWaiting || s.Armed() || s.Activity.IsZero() || s.Activity.After(quietSince) {
			continue
		}
		if tryCodexExit(id, s.Activity, func() bool {
			if l.leaving() {
				return false
			}
			current, err := bd.Show(id)
			if err != nil || bd.Paused(current) || !current.HasLabel(ProgressionLaunchedLabel) {
				return false
			}
			b = current
			holder, err := bd.PausedAncestor(current, bd.Show)
			return err == nil && holder == ""
		}) {
			slog.Info("progression.codex_auto_exit", eventlog.BeadAttrs(b)...)
		}
	}
}

// progress is the policy step on its own: it launches the ready eligible Signals and
// Surveys in order while capacity lasts. busy is the AFK efforts holding slots. The tick
// itself runs dispatchShared, which orders these with the AFK picks.
func (l *Loop) progress(ready, open []bd.Bead, busy int) {
	env, eligible, on := l.policyPlan(ready, open, busy)
	if !on {
		return
	}
	for _, b := range eligible {
		if l.leaving() || env.Free <= 0 {
			break
		}
		if err := l.launchProgression(b); err != nil {
			if errors.Is(err, session.ErrNoTmux) {
				break // no tmux: every launch this tick fails the same way
			}
			continue // the next eligible bead is independent
		}
		env.Free-- // a new session is working: it holds a slot until its turn ends
		env.Working++
	}
}

// shareSlot is one candidate for the shared pool: an AFK pick or a policy launch.
type shareSlot struct {
	b      bd.Bead
	policy bool
}

// mergeByUrgency interleaves the AFK picks and the policy's eligible beads into one
// order by effective priority, then age (oldest first), so a P0 Signal is not starved
// by a P2 build for the one slot. Each list keeps its own order; on a full tie the AFK
// pick goes first, as before the policy existed. Pure.
func (s *sprintPoll) mergeByUrgency(afk, pol []bd.Bead, eff func(bd.Bead) int) []shareSlot {
	out := make([]shareSlot, 0, len(afk)+len(pol))
	i, j := 0, 0
	for i < len(afk) || j < len(pol) {
		takePolicy := i == len(afk) || (j < len(pol) && cmp.Or(s.compare(pol[j], afk[i], eff), pol[j].Created.Compare(afk[i].Created)) < 0)
		if takePolicy {
			out = append(out, shareSlot{b: pol[j], policy: true})
			j++
			continue
		}
		out = append(out, shareSlot{b: afk[i]})
		i++
	}
	return out
}

// dispatchShared is the tick's dispatch over the one shared pool: the AFK picks and the
// policy's eligible beads, merged by urgency, each taking a slot while the pool lasts
// (ADR 0471). With the policy off it is the AFK dispatch alone. inflight is the AFK
// efforts holding slots.
func (l *Loop) dispatchShared(ready, open, picked []bd.Bead, inflight int) map[string]bool {
	sent := map[string]bool{}
	var env ProgressionEnv
	var eligible []bd.Bead
	on := false
	if !l.leaving() {
		env, eligible, on = l.policyPlan(ready, open, inflight)
	}
	if !on {
		for _, b := range picked {
			if l.leaving() { // a stop (or a restart) mid-tick claims nothing more
				break
			}
			sent[b.ID] = true
			l.dispatch(b)
		}
		return sent
	}
	shared := Pool(".") - inflight - env.Working // the slots the AFK dispatch sees free
	noTmux := false
	for _, s := range l.sprint.mergeByUrgency(picked, eligible, env.priorityOf) {
		if l.leaving() {
			break
		}
		if shared <= 0 {
			break // the pool is spent: the rest wait for the next tick, in the same order
		}
		if !s.policy {
			sent[s.b.ID] = true
			l.dispatch(s.b)
			shared--
			env.Free--
			continue
		}
		if noTmux || env.Free <= 0 {
			continue
		}
		if err := l.launchProgression(s.b); err != nil {
			noTmux = errors.Is(err, session.ErrNoTmux)
			continue
		}
		shared--
		env.Free--
		env.Working++
	}
	return sent
}

// policyWorking is PolicyWorking over the session table the loop reads: the slots the
// working policy sessions hold, which the AFK dispatch counts with its efforts. It reads
// the table only when an open bead carries the policy's label, so a Workspace that never
// turned the policy on pays nothing, and an unreadable table counts none: it never stops
// the AFK dispatch.
func (l *Loop) policyWorking(open []bd.Bead) int {
	if !slicesAnyLabelled(open) {
		return 0
	}
	sessions, err := readSessions()
	if err != nil {
		return 0
	}
	return PolicyWorking(".", open, sessions)
}

func slicesAnyLabelled(open []bd.Bead) bool {
	for _, b := range open {
		if b.HasLabel(ProgressionLaunchedLabel) {
			return true
		}
	}
	return false
}

// newProgressionEnv assembles the env from a tick's reads. afkBusy is the AFK efforts
// holding slots. Free subtracts those and all working sessions, whoever started them.
func newProgressionEnv(pol Progression, open []bd.Bead, sessions map[string]session.Info, limited bool, afkBusy int) ProgressionEnv {
	env := ProgressionEnv{Policy: pol, Open: map[string]bd.Bead{}, Sessions: sessions, Limited: limited,
		AutoExitOn: AutoExitSetting(".").D > 0, closed: map[string]bd.Bead{}}
	for _, b := range open {
		env.Open[b.ID] = b
	}
	working, waiting, other := policySplit(env.Open, sessions, backgroundLimit(pol.MaxTurnMin))
	env.Working, env.Waiting = working, waiting
	env.Free = Pool(".") - afkBusy - working - other
	return env
}

// launchProgression launches b as its owner's HITL session, the TUI's launch with the
// policy brief. Order: refusals first (no owner, an unrunnable profile, a branch another
// worktree holds), then the one claim, then a re-read of the bead under the claim, then
// the durable label, then the session; a failure after the claim releases it. Three
// consecutive failed launches pause the bead paused:failing, as a failing effort does
// (ADR 0078); a launch that stopped because the bead changed under it, or a failure
// every bead shares (no tmux), counts toward none.
func (l *Loop) launchProgression(b bd.Bead) error {
	crew, ok := l.Crew[ownerOf(b)]
	if !ok {
		slog.Warn("loop.no_owner", eventlog.BeadAttrs(b)...)
		return fmt.Errorf("no crewmate owns %s", b.Kind)
	}
	refused, err := dispatch.Admit(l.Ctx, b, bd.Pause)
	if err != nil {
		slog.Warn("progression.admit_failed", append(eventlog.BeadAttrs(b), "mode", "hitl", "err", err.Error())...)
		return err
	}
	if refused != nil { // paused:profile, written by Admit: the bead is not launched
		return refused
	}
	if l.branchBusy(b) { // before any write: a held branch costs nothing but a read
		return fmt.Errorf("%w: branch held by another worktree", errNotLaunchable)
	}
	ctx, profile := l.Ctx, ""
	if p, ok := l.Ctx.(dispatch.Profiled); ok {
		if ctx, profile, err = p.ForKind(b.Kind); err != nil {
			return l.launchFailed(b, "profile", err)
		}
	}
	lc, err := crew.Launch(contract.WithProgressionBrief(contract.WithClosingLine(ctx), b.Kind, ProgressionSetting(".").Routine), contract.Bead{ID: b.ID, Kind: b.Kind})
	if err != nil {
		return l.launchFailed(b, "launch-command", err)
	}
	ac, ok := lc.(contract.AgentCommand)
	if !ok || len(ac.Argv) == 0 {
		return l.launchFailed(b, "launch-command", fmt.Errorf("launch returned %T", lc))
	}
	ac.Profile = profile
	hold, token, err := claimPolicyBead(b)
	if err != nil { // another launch has the bead: not a failure, nothing started
		slog.Info("progression.claim_refused", append(eventlog.BeadAttrs(b), "err", err.Error())...)
		return err
	}
	defer hold.Release()
	// The tick's read is old by now: a pause, a close or a held ancestor may have landed
	// between it and the claim. Under the claim the bead is read again; any of them rolls
	// the claim back and starts nothing.
	if why := stillLaunchable(b, token); why != "" {
		rollbackProgression(b.ID, token, false)
		slog.Warn("progression.rolled_back", append(eventlog.BeadAttrs(b), "reason", why)...)
		return fmt.Errorf("%w: %s", errNotLaunchable, why)
	}
	if err := bd.AddLabel(b.ID, ProgressionLaunchedLabel); err != nil {
		if !rollbackProgression(b.ID, token, false) {
			return fmt.Errorf("%w: claim changed while labelling: %v", errNotLaunchable, err)
		}
		return l.launchFailed(b, "label", err)
	}
	if err := startSession(b, ac, token); err != nil {
		if !rollbackProgression(b.ID, token, true) {
			return fmt.Errorf("%w: claim changed while starting: %v", errNotLaunchable, err)
		}
		if errors.Is(err, contract.ErrHeld) {
			return fmt.Errorf("%w: %v", errNotLaunchable, err)
		}
		// No tmux fails every bead the same way: not this bead's failure, so no pause.
		if errors.Is(err, session.ErrNoTmux) {
			slog.Warn("progression.launch_failed", append(eventlog.BeadAttrs(b), "stage", "start", "global", true, "err", err.Error())...)
			return err
		}
		// A branch another worktree holds (a live AFK effort, a human's session) is a wait,
		// as the TUI reads it, not a failed launch: it counts toward no pause.
		if d, rerr := route.Route(b); rerr == nil {
			if holder, busy := contexts.Busy(contexts.Owner(b, d.Container), err, d.Branch); busy {
				slog.Info("progression.busy", append(eventlog.BeadAttrs(b), "branch", d.Branch, "holder", holder.Path)...)
				return err
			}
		}
		return l.launchFailed(b, "start", err)
	}
	l.resetCount(&l.failing, b.ID)
	l.mu.Lock()
	if l.launches == nil {
		l.launches = map[string]*launched{}
	}
	l.launches[b.ID] = &launched{bead: b, at: now()}
	l.mu.Unlock()
	// Dispatch accepted: the session exists. Work started is a later event.
	slog.Info("progression.launched", append(eventlog.BeadAttrs(b), "session", ac.SessionID, "profile", profile)...)
	return nil
}

// stillLaunchable re-reads the expected bead and names why it must not start
// a session: "" when it still may. The claim moved it to in_progress, so anything else
// is a change under it; a pause label, or a manual or context pause on an ancestor
// (closed ones included, as the AFK path reads them), holds it. An unreadable bead or
// ancestor holds it too: a launch never runs on a guess.
func stillLaunchable(expected bd.Bead, token string) string {
	id := expected.ID
	defog := expected.Kind == contract.KindGrilling || expected.Kind == contract.KindPrototype
	var cur bd.Bead
	var err error
	env := ProgressionEnv{}
	lookup := bd.Show
	if defog {
		var chain []bd.Bead
		chain, err = bd.ListWithAncestors(id)
		env = ProgressionEnv{Policy: ProgressionSetting("."), Open: idleMap(chain)}
		cur = env.Open[id]
		lookup = env.lookup
	} else {
		cur, err = bd.Show(id)
	}
	if err != nil || cur.ID == "" {
		return "unreadable"
	}
	if causes := bd.PausedCauses(cur); len(causes) > 0 {
		return "paused:" + causes[0]
	}
	if why := errandLaunchGate(cur); why != "" { // an Errand's body or labels may have changed since the tick read it
		return why
	}
	if cur.HasLabel(DecisionLabel) || cur.HasLabel(ProgressionLaunchedLabel) {
		return "already-launched-or-waiting"
	}
	if cur.Status != "in_progress" {
		return "status:" + cur.Status
	}
	if !ownsProgressionClaim(cur, token) {
		return "claim-changed"
	}
	if cur.Kind != expected.Kind || cur.Parent != expected.Parent {
		return "kind-or-parent-changed"
	}
	if defog {
		if !env.Policy.Covers(cur.Kind) || !env.openChart(cur.Parent) || !env.inScope(cur) || env.priorityOf(cur) > env.Policy.MaxPriority ||
			cur.Kind == contract.KindGrilling && !env.routineGrilling(cur) || cur.Kind == contract.KindPrototype && AutoExitSetting(".").D <= 0 {
			return string(cur.Kind) + "-no-longer-eligible"
		}
		if _, conflict, err := bd.OpenChartConflict(id); err != nil || conflict {
			return "chart-conflict"
		}
		if deps, err := bd.OpenBlockers(id); err != nil || len(deps) > 0 {
			return "blocked"
		}
		if cur.Kind == contract.KindPrototype && env.prototypeAncestorBlocked(cur) {
			return "blocked"
		}
	}
	anc, err := bd.PausedAncestor(cur, lookup)
	if err != nil {
		return "ancestor-unreadable"
	}
	if anc != "" {
		return "held-ancestor:" + anc
	}
	if defog {
		// Edge reads may have taken time. Confirm the same claim still owns the
		// label write, including when the same actor has taken a replacement.
		fresh, err := bd.Show(id)
		if err != nil || !ownsProgressionClaim(fresh, token) {
			return "claim-changed"
		}
		if fresh.Kind != cur.Kind || fresh.Parent != cur.Parent || bd.Paused(fresh) || fresh.HasLabel(DecisionLabel) || fresh.HasLabel(ProgressionLaunchedLabel) {
			return "bead-changed"
		}
	}
	return ""
}

func ownsProgressionClaim(b bd.Bead, token string) bool {
	return token != "" && b.Status == "in_progress" && b.Assignee != "" &&
		!bd.ClaimedElsewhere(b.Assignee) && bd.ClaimTokenOf(b) == token
}

// Re-read before each rollback write, under the launch's existing per-bead hold.
// The assignee alone cannot distinguish two launches by the same actor.
func rollbackProgression(id, token string, labelled bool) bool {
	if labelled {
		if cur, err := bd.Show(id); err != nil || !ownsProgressionClaim(cur, token) {
			return false
		}
		_ = bd.RemoveLabel(id, ProgressionLaunchedLabel)
	}
	if cur, err := bd.Show(id); err != nil || !ownsProgressionClaim(cur, token) {
		return false
	}
	_ = bd.Unclaim(id)
	return true
}

// A fresh edge read includes blockers which a Ready or Show row may omit.
func (e ProgressionEnv) prototypeAncestorBlocked(cur bd.Bead) bool {
	seen := map[string]bool{cur.ID: true}
	for b := e.Open[cur.Parent]; b.ID != "" && !seen[b.ID]; b = e.Open[b.Parent] {
		seen[b.ID] = true
		if b.Kind == contract.KindChart || b.Kind == contract.KindCheckpoint {
			if blockers, err := bd.OpenBlockers(b.ID); err != nil || len(blockers) > 0 {
				return true
			}
		}
	}
	return false
}

// branchBusy is whether another worktree holds b's branch or, for an Errand (it has no
// branch), the repo root already has a live policy Errand session. It records one
// progression.waiting (resource wait, cause branch-busy or errand-root-busy, the holder's
// path) when the holder first appears or changes, and nothing while it stays the same, so
// the bead is read, never written, until it is free or its holder changes.
func (l *Loop) branchBusy(b bd.Bead) bool {
	path, busy := branchHolder(b)
	cause := "branch-busy"
	if !busy && b.Kind == contract.KindErrand { // an Errand has no branch: its holder is the repo root
		path, busy = errandRootHolder(b)
		cause = "errand-root-busy"
	}
	l.mu.Lock()
	if l.busy == nil {
		l.busy = map[string]string{}
	}
	prev, had := l.busy[b.ID]
	if busy {
		l.busy[b.ID] = path
		if cause == "errand-root-busy" { // the status report says the same: noteWait must not tell it twice
			if l.waits == nil {
				l.waits = map[string]string{}
			}
			l.waits[b.ID] = string(StatusResourceWait) + "/" + cause
		}
	} else {
		delete(l.busy, b.ID)
	}
	l.mu.Unlock()
	if busy && (!had || prev != path) {
		slog.Info("progression.waiting", append(eventlog.BeadAttrs(b), "status", string(StatusResourceWait), "cause", cause, "holders", path)...)
	}
	return busy
}

// launchFailed records a failed policy launch (nothing started) and counts it toward
// the failing pause. It returns err for the caller.
func (l *Loop) launchFailed(b bd.Bead, stage string, err error) error {
	slog.Warn("progression.launch_failed", append(eventlog.BeadAttrs(b), "stage", stage, "err", err.Error())...)
	l.tally(&l.failing, b, bd.PausedFailing, bd.Pause, "failures", "stage", stage, "error", err.Error())
	return err
}

// noteWait logs why a ready covered bead was not launched, once per change of cause,
// so a quiet queue stays quiet and a stuck one says exactly what holds it.
func (l *Loop) noteWait(b bd.Bead, st Stage, eligible bool) {
	if eligible {
		st = Stage{Status: StatusReadyNotDispatched, Cause: "eligible"}
	}
	key := string(st.Status) + "/" + st.Cause
	l.mu.Lock()
	if l.waits == nil {
		l.waits = map[string]string{}
	}
	prev := l.waits[b.ID]
	l.waits[b.ID] = key
	l.mu.Unlock()
	if prev == key || eligible {
		return
	}
	slog.Info("progression.waiting", append(eventlog.BeadAttrs(b), "status", string(st.Status), "cause", st.Cause, "holders", strings.Join(st.Holders, ","))...)
}

// pruneWaits forgets the last wait of every bead no longer a ready covered bead.
func (l *Loop) pruneWaits(keep map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id := range l.waits {
		if !keep[id] {
			delete(l.waits, id)
		}
	}
	for id := range l.busy {
		if !keep[id] {
			delete(l.busy, id)
		}
	}
}

// askName is what the prompt up in s is called in its event: "permission" for a tool
// permission, "elicitation" for an MCP server's question, which is not a permission prompt.
func askName(s session.Info) string {
	if s.AskKind == "elicitation" {
		return "elicitation"
	}
	return "permission"
}

// noticeTurns is the awaiting-decision step. A policy session at a permission prompt is
// one progression.awaiting_permission while the prompt stays up. A decision waiting
// on the human at the end of a turn is recorded as exactly one
// progression.awaiting_decision per (bead, session, turn), the turn being the session's
// @turnat stamp, so a later tick on the same turn is quiet and a new turn ending is a new
// event. A turn that ended on a Plan usage limit is no decision: it is a provider wait
// (progression.limited), which holds the dispatch until the reset and gives the bead's
// launch label back. The evidence is the session table and the bead's label, so a loop
// restart loses only the dedupe memory: it re-announces each turn still waiting, once.
func (l *Loop) noticeTurns(env ProgressionEnv) {
	type endedTurn struct {
		b   bd.Bead
		s   session.Info
		ask bool // a permission prompt is up, not an ended turn
	}
	var fresh []endedTurn
	l.mu.Lock()
	for id, s := range env.Sessions {
		b, ok := env.Open[id]
		armed := s.Waiting == session.WaitTurn && s.Armed() && !s.Closing
		if !ok || !b.HasLabel(ProgressionLaunchedLabel) || (!idleWaiting(s, b, backgroundLimit(env.Policy.MaxTurnMin)) && !armed) {
			delete(l.noticed, id)
			continue
		}
		ask := s.Waiting == session.WaitAsk
		// A prompt has no stamp of its own: it is told once while it stays up, and again
		// when the session has left it and a prompt comes up anew.
		// The decision label may arrive one tick after the end of the turn.
		key := fmt.Sprintf("%s@%d/%s", s.Session, s.TurnAt.UnixNano(), env.unfinishedTurn(b))
		if ask {
			key = s.Session + "|" + askName(s)
		}
		if l.noticed == nil {
			l.noticed = map[string]string{}
		}
		if armed {
			l.noticed[id] = key + "/armed"
			continue
		}
		// Auto-exit disarms just before exit. Give that same turn one
		// poll to disappear. Prompts and explicit decisions never wait.
		if !ask && !b.HasLabel(DecisionLabel) && l.noticed[id] == key+"/armed" {
			delete(l.noticed, id)
			continue
		}
		if l.noticed[id] == key {
			continue
		}
		l.noticed[id] = key
		fresh = append(fresh, endedTurn{b, s, ask})
	}
	for id := range l.noticed {
		if _, ok := env.Sessions[id]; !ok { // the session is gone: forget its turn
			delete(l.noticed, id)
		}
	}
	l.mu.Unlock()
	for _, t := range fresh {
		attrs := append(eventlog.BeadAttrs(t.b), "session", t.s.Session, "locator", sessionLocator(t.b.ID))
		if t.ask { // nobody is attached to answer it: the session sits until a human attaches
			slog.Warn("progression.awaiting_"+askName(t.s), attrs...)
			continue
		}
		if lim, ok := l.sessionLimited(t.s); ok {
			l.limited(t.b, lim, attrs)
			continue
		}
		// The watchdog reports persistent unmarked routine stops.
		if env.unfinishedTurn(t.b) != StatusAwaitingHumanDecision {
			continue
		}
		turn := ""
		if !t.s.TurnAt.IsZero() {
			turn = t.s.TurnAt.UTC().Format(time.RFC3339Nano)
		}
		slog.Warn("progression.awaiting_decision", append(attrs, "turn", turn, "message", t.s.TurnMsg)...)
	}
}

// sessionLimited asks the harness whether s's record ends on a Plan usage limit hit.
// A harness without the capability, or a session it cannot read, is not limited.
func (l *Loop) sessionLimited(s session.Info) (contract.Limit, bool) {
	if l.Ctx == nil || s.Session == "" {
		return contract.Limit{}, false
	}
	sl, ok := l.Ctx.Harness().(contract.SessionLimiter)
	if !ok {
		return contract.Limit{}, false
	}
	return sl.SessionLimit(s.Session)
}

// limited records a policy session that ended its turn on the Plan usage limit: the
// loop holds claude dispatch until the reset, as for a limited effort (memory only: a
// loop restart forgets the hold, and the next limited effort or session sets it again),
// and the bead gets its launch label back, so a limit never spends the one automatic
// launch. The session itself is left alone: its human may resume it after the reset.
func (l *Loop) limited(b bd.Bead, lim contract.Limit, attrs []any) {
	l.mu.Lock()
	l.holdLocked(lim)
	l.tellLocked(l.snapshotLocked())
	l.mu.Unlock()
	if err := bd.RemoveLabel(b.ID, ProgressionLaunchedLabel); err != nil {
		slog.Warn("progression.label_restore_failed", append(attrs, "err", err.Error())...)
	}
	slog.Warn("progression.limited", append(attrs, "resets_at", lim.ResetsAt.UTC().Format(time.RFC3339), "source", lim.Source)...)
}

type firstWait struct {
	session, cause string
	at             time.Time
}

// watch reports a stuck turn or close once per session and clock start.
// Prefer tmux timestamps. For unstamped stops and closes the first observed
// wait starts the clock. Never force an exit: it could publish incomplete Drafts.
func (l *Loop) watch(env ProgressionEnv) {
	type stall struct {
		b     bd.Bead
		s     session.Info
		cause string
		since time.Time
		extra []any
	}
	var out []stall
	l.mu.Lock()
	for id, s := range env.Sessions {
		b, ok := env.Open[id]
		if !ok || !b.HasLabel(ProgressionLaunchedLabel) || s.State != session.Alive {
			delete(l.stalledAt, id)
			delete(l.turnFirst, id)
			continue
		}
		var cause string
		var since time.Time
		var extra []any
		limit := stallAfter
		switch {
		case s.Closing || s.Waiting == session.WaitTurn && !s.Armed() && !b.HasLabel(DecisionLabel):
			cause, since = "turn-ended-without-closing-line", s.TurnAt
			if s.Closing { // A decision may have waited hours before the human closed it.
				cause, since = "session-closing", time.Time{}
			}
			if rawBackground(s, b) {
				// ADR 0478: keyed on the raw mark, so the one report survives the fall back to a human wait at the
				// same limit and the lapse never also reads as turn-ended-without-closing-line.
				cause, since, limit = "background-work-too-long", backgroundSince(s), backgroundLimit(env.Policy.MaxTurnMin)
			}
			if since.IsZero() {
				if l.turnFirst == nil {
					l.turnFirst = map[string]firstWait{}
				}
				first := l.turnFirst[id]
				if first.session != s.Session || first.cause != cause {
					first = firstWait{s.Session, cause, now()}
					l.turnFirst[id] = first
				}
				since = first.at
			} else {
				delete(l.turnFirst, id)
			}
			if now().Sub(since) < limit {
				continue
			}
		case s.Waiting == session.NotWaiting && !s.Armed():
			delete(l.turnFirst, id)
			// The turn began when its prompt was submitted (@turnstart, the hook), or when its
			// last turn ended if that is later (a Stop with background work pending). With neither
			// stamp, a pane a human resumed is waiting for them to type: no turn is running, so
			// nothing is reported however long it sits. Any other pane is measured from the
			// session's creation.
			since = s.TurnStart
			if s.TurnAt.After(since) {
				since = s.TurnAt
			}
			if since.IsZero() {
				if s.Resumed {
					continue
				}
				since = s.Created
			}
			quiet := now().Sub(s.Activity)
			if since.IsZero() || s.Activity.IsZero() || env.Policy.MaxTurnMin < 1 ||
				now().Sub(since) < time.Duration(env.Policy.MaxTurnMin)*time.Minute || quiet < stallAfter {
				continue
			}
			cause = "turn-not-ended"
			extra = []any{"quiet", quiet.Round(time.Second).String()}
		default:
			delete(l.turnFirst, id)
			continue
		}
		key := fmt.Sprintf("%s|%s@%d", cause, s.Session, since.UnixNano())
		if l.stalledAt[id] == key {
			continue
		}
		if l.stalledAt == nil {
			l.stalledAt = map[string]string{}
		}
		l.stalledAt[id] = key
		out = append(out, stall{b, s, cause, since, extra})
	}
	l.mu.Unlock()
	for _, st := range out {
		attrs := append(eventlog.BeadAttrs(st.b), "session", st.s.Session, "cause", st.cause,
			"locator", sessionLocator(st.b.ID), "since", st.since.UTC().Format(time.RFC3339),
			"waited", now().Sub(st.since).Round(time.Second).String())
		slog.Warn("progression.stalled", append(attrs, st.extra...)...)
	}
}

// reviewLaunched is the evidence step for each remembered launch, each event once: a
// live session seen on a later tick is work started (progression.started); a pane that
// exited is progression.stalled (the pane is kept for a resume, the human's call); a
// session gone is progression.ended, its bead closed or left open (a decision raised).
// The stall of a live session is watch's.
func (l *Loop) reviewLaunched(env ProgressionEnv) {
	l.mu.Lock()
	var events []func()
	for id, ln := range l.launches {
		cur, inOpen := env.Open[id]
		s := env.Sessions[id]
		attrs := eventlog.BeadAttrs(ln.bead)
		switch s.State {
		case session.Alive:
			if !ln.started && now().After(ln.at) {
				ln.started = true
				events = append(events, func() { slog.Info("progression.started", attrs...) })
			}
		case session.Exited:
			if !ln.exited {
				ln.exited = true
				events = append(events, func() {
					slog.Warn("progression.stalled", append(attrs, "cause", "session-exited", "rc", s.RC, "locator", sessionLocator(id))...)
				})
			}
		default:
			outcome := "closed"
			if inOpen {
				outcome = cur.Status // open: a decision was raised; in_progress: a claim with no session
			}
			events = append(events, func() { slog.Info("progression.ended", append(attrs, "outcome", outcome)...) })
			delete(l.launches, id)
		}
	}
	l.mu.Unlock()
	for _, f := range events {
		f()
	}
}
