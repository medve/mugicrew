package loop

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/dispatch"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/registry"
	"jayulabs.org/mugicrew/route"
	"jayulabs.org/mugicrew/session"
)

// Authorized progression (ADR 0471): an opt-in [progression] policy that lets the
// loop launch an eligible technical HITL stage itself, as the human otherwise
// presses launch. The registry rows stay as they are (ADR 0006, ADR 0129): the loop's
// AFK path still never dispatches a Signal or Survey. This is a second, separate
// step of the tick, off unless the Workspace turns it on.

// ProgressionKinds is every kind the policy can cover. The rest of the HITL kinds
// ask a human for the decision itself (a Grilling, a Pivot, a Remnant's disposition,
// a Checkup's repair), so an unattended session would have nothing to do.
var ProgressionKinds = []contract.Kind{contract.KindSignal, contract.KindSurvey}

// ProgressionLaunchedLabel marks a bead the policy launched. It is the durable "one
// automatic launch per bead" fence: a session that ends without closing its bead
// (it escalated a decision) leaves the bead open and labelled, so the loop never
// relaunches it, and a human reads it as awaiting a decision. A human clears it with
// bd label remove, or launches the bead by hand, which ignores the label.
const ProgressionLaunchedLabel = "progression:launched"

// The defaults of an enabled policy: the conservative ones.
const (
	DefaultProgressionMaxPriority = 1 // P0 and P1
	DefaultProgressionMaxWaiting  = 3 // policy sessions idle on a human's decision at once
)

// Progression is the resolved [progression] policy and where it came from.
type Progression struct {
	Enabled     bool
	Kinds       []contract.Kind // the covered kinds, a subset of ProgressionKinds
	MaxPriority int             // launch a bead whose effective priority is at most this (P0 is 0)
	MaxWaiting  int             // policy sessions idle on a human's decision at once (they hold no pool slot)
	Initiatives []string        // when set, only beads under one of these ids (an ancestor or itself)
	Labels      []string        // when set, only beads carrying one of these labels
	Source      string          // "local" | "config.toml" | "default"
	Unusable    string          // the first layer skipped as unusable; "" if none
}

// Covers reports whether the policy covers kind.
func (p Progression) Covers(k contract.Kind) bool { return p.Enabled && slices.Contains(p.Kinds, k) }

// ProgressionSetting layers [progression] the way AutoApproveSetting layers its key:
// local, then checked-in, then off, re-read on every call. The local layer wins as a
// whole table. A malformed table, a mistyped value or an unknown kind warns
// config.unusable and reads off, so a typo never launches anything.
func ProgressionSetting(root string) Progression {
	l := resolve(root, readProgression, Progression{})
	p := l.v
	p.Source, p.Unusable = l.source, l.unusable
	return p
}

// readProgression decodes [progression] from one config file; path "" is missing.
func readProgression(path string) (Progression, cfglayer.State) {
	var cfg struct {
		Progression *struct {
			Enabled     *bool
			Kinds       *[]string
			MaxPriority *int `toml:"max_priority"`
			MaxWaiting  *int `toml:"max_waiting"`
			Initiatives []string
			Labels      []string
		}
	}
	if state := cfglayer.Decode(path, &cfg); state != cfglayer.Set {
		return Progression{}, state
	}
	c := cfg.Progression
	if c == nil {
		return Progression{}, cfglayer.Missing
	}
	p := Progression{MaxPriority: DefaultProgressionMaxPriority, MaxWaiting: DefaultProgressionMaxWaiting, Initiatives: c.Initiatives, Labels: c.Labels}
	p.Kinds = slices.Clone(ProgressionKinds)
	bad := func(what string, v any) (Progression, cfglayer.State) {
		slog.Warn("config.unusable", "path", path, "progression", what, "value", fmt.Sprint(v))
		return Progression{}, cfglayer.Unusable
	}
	if c.Enabled != nil {
		p.Enabled = *c.Enabled
	}
	if c.Kinds != nil {
		p.Kinds = nil
		for _, k := range *c.Kinds {
			if !slices.Contains(ProgressionKinds, contract.Kind(k)) {
				return bad("kinds", k)
			}
			p.Kinds = append(p.Kinds, contract.Kind(k))
		}
	}
	if c.MaxPriority != nil {
		if *c.MaxPriority < 0 || *c.MaxPriority > 4 {
			return bad("max_priority", *c.MaxPriority)
		}
		p.MaxPriority = *c.MaxPriority
	}
	if c.MaxWaiting != nil {
		if *c.MaxWaiting < 1 {
			return bad("max_waiting", *c.MaxWaiting)
		}
		p.MaxWaiting = *c.MaxWaiting
	}
	return p, cfglayer.Set
}

// StageStatus is the closed vocabulary a stage's state is reported in. One word per
// state, so "queued" is never read as "running" and a wait names who it waits on.
type StageStatus string

const (
	StatusReadyNotDispatched    StageStatus = "ready-not-dispatched"
	StatusRunning               StageStatus = "running"
	StatusAwaitingHumanDecision StageStatus = "awaiting-human-decision"
	StatusAwaitingExternalOwner StageStatus = "awaiting-external-owner"
	StatusAwaitingPrerequisite  StageStatus = "awaiting-prerequisite"
	StatusResourceWait          StageStatus = "provider-or-resource-wait"
	StatusManualHold            StageStatus = "manual-hold"
	StatusOperationalFailure    StageStatus = "operational-failure"
	// StatusVerificationIncomplete is reserved: the verification-completion repair
	// (a worker's clean exit that left a required check unrun) owns producing it.
	StatusVerificationIncomplete StageStatus = "verification-incomplete"
)

// Stage is one stage's status and the one cause that puts it there. Cause is a
// short stable word (the events and the report carry it); Holders are the beads
// that hold it, when a bead does.
type Stage struct {
	Status  StageStatus `json:"status"`
	Cause   string      `json:"cause"`
	Holders []string    `json:"holders,omitempty"`
	// Locator is where a human finds the session that waits on them (an awaiting-human-decision stage with a live session).
	Locator string `json:"locator,omitempty"`
}

// ProgressionEnv is what one tick (or one report) read: the live graph, the session
// table, and the capacity and provider facts the verdict needs.
type ProgressionEnv struct {
	Policy     Progression
	Open       map[string]bd.Bead      // every open, in_progress and Draft bead by id
	Sessions   map[string]session.Info // the detached-session table
	Limited    bool                    // a Plan usage limit holds claude dispatch (limitHeld)
	AutoExitOn bool                    // auto_exit is above zero: a closing line ends the session
	Free       int                     // free slots: pool minus AFK efforts, working policy sessions and a human's live sessions
	Working    int                     // alive policy sessions that are working: each holds a pool slot
	Waiting    int                     // alive policy sessions idle on a human's decision: they hold no slot, and are capped by MaxWaiting
}

// idleWaiting is whether a live session sits on the human: a prompt is up, or its turn
// ended with no closing line armed. It does no work until the human answers, so it holds
// no pool slot. A turn that armed Auto-exit is about to exit and still counts as working.
func idleWaiting(s session.Info) bool {
	return s.State == session.Alive && (s.Waiting == session.WaitAsk || (s.Waiting == session.WaitTurn && !s.Armed()))
}

// policySplit is the alive policy sessions of a session table, working and idle-waiting,
// and the alive sessions that are not the policy's (a human's), by the label on their bead.
func policySplit(open map[string]bd.Bead, sessions map[string]session.Info) (working, waiting, other int) {
	for id, s := range sessions {
		switch {
		case s.State != session.Alive:
		case !open[id].HasLabel(ProgressionLaunchedLabel):
			other++
		case idleWaiting(s):
			waiting++
		default:
			working++
		}
	}
	return working, waiting, other
}

// lookup is the open set as a bd lookup: an id outside it (closed, or unread) is a
// zero bead, so a walk ends there.
func (e ProgressionEnv) lookup(id string) (bd.Bead, error) { return e.Open[id], nil }

// priorityOf is b's effective priority (ADR 0410): a Survey under a P0 Chart is P0.
func (e ProgressionEnv) priorityOf(b bd.Bead) int {
	p, _ := bd.EffectivePriority(b, func(id string) (bd.Bead, bool) { x, ok := e.Open[id]; return x, ok })
	return p
}

// holdersOf is the open blockers over a blocks edge of b and of the Chart or
// Checkpoint above it (a Chart's open blocker freezes its Survey), conditional-blocks
// left out as the eligibility verdict leaves them.
func (e ProgressionEnv) holdersOf(b bd.Bead) []bd.Bead {
	var out []bd.Bead
	add := func(x bd.Bead) {
		for _, id := range x.BlockedBy {
			if slices.Contains(x.CondBlockedBy, id) {
				continue
			}
			if h, ok := e.Open[id]; ok && h.Open() {
				out = append(out, h)
			}
		}
	}
	add(b)
	seen := map[string]bool{b.ID: true}
	for id := b.Parent; id != "" && !seen[id]; {
		seen[id] = true
		anc, ok := e.Open[id]
		if !ok {
			break
		}
		if anc.Kind == contract.KindChart || anc.Kind == contract.KindCheckpoint {
			add(anc)
		}
		id = anc.Parent
	}
	return out
}

// waitOf is the stage a bead waiting on holders has: a Latch, MR Watch or Errand is
// an outside owner, a HITL stage a human, anything else a prerequisite; a human
// outranks an outside owner, which outranks a prerequisite.
func waitOf(holders []bd.Bead) Stage {
	st := Stage{Status: StatusAwaitingPrerequisite}
	rank := map[StageStatus]int{StatusAwaitingPrerequisite: 0, StatusAwaitingExternalOwner: 1, StatusAwaitingHumanDecision: 2}
	for _, h := range holders {
		st.Holders = append(st.Holders, h.ID)
		var s StageStatus
		switch {
		case h.Kind == contract.KindLatch || h.Kind == contract.KindMRWatch || h.Kind == contract.KindErrand:
			s = StatusAwaitingExternalOwner
		case registry.IsMode(h.Kind, h.Labels, registry.HITL):
			s = StatusAwaitingHumanDecision
		default:
			s = StatusAwaitingPrerequisite
		}
		if rank[s] > rank[st.Status] {
			st.Status = s
		}
	}
	st.Cause = "blocked-by-" + strings.TrimPrefix(string(st.Status), "awaiting-")
	return st
}

// HITLStage is the verdict for an open HITL stage b: not eligible, with the one stage
// and cause that hold it, or eligible (Status ready-not-dispatched, Cause "eligible").
// The legs run in order, the first failing one naming the cause: a live session, a
// hold, a wait on someone, an earlier launch, the policy's scope, the provider,
// capacity.
func (e ProgressionEnv) HITLStage(b bd.Bead) (st Stage, eligible bool) {
	if s := e.Sessions[b.ID]; s.State == session.Alive {
		return Stage{Status: StatusRunning, Cause: "live-session"}, false
	}
	if st, held := e.holdStage(b); held {
		return st, false
	}
	if b.HasLabel(ProgressionLaunchedLabel) {
		return Stage{Status: StatusAwaitingHumanDecision, Cause: "autolaunched-session-ended-open"}, false
	}
	if !e.Policy.Covers(b.Kind) {
		cause := "human-launch-only:policy-off"
		if e.Policy.Enabled {
			cause = "human-launch-only:kind-not-covered"
		}
		return Stage{Status: StatusReadyNotDispatched, Cause: cause}, false
	}
	if p := e.priorityOf(b); p > e.Policy.MaxPriority {
		return Stage{Status: StatusReadyNotDispatched, Cause: fmt.Sprintf("human-launch-only:priority-P%d-over-P%d", p, e.Policy.MaxPriority)}, false
	}
	if !e.inScope(b) {
		return Stage{Status: StatusReadyNotDispatched, Cause: "human-launch-only:outside-scope"}, false
	}
	if e.Limited {
		return Stage{Status: StatusResourceWait, Cause: "provider-limit"}, false
	}
	if !e.AutoExitOn {
		return Stage{Status: StatusReadyNotDispatched, Cause: "auto-exit-off"}, false
	}
	if e.Waiting >= e.Policy.MaxWaiting {
		return Stage{Status: StatusResourceWait, Cause: "waiting-sessions-full"}, false
	}
	if e.Free <= 0 {
		return Stage{Status: StatusResourceWait, Cause: "capacity-full"}, false
	}
	return Stage{Status: StatusReadyNotDispatched, Cause: "eligible"}, true
}

// holdStage is the legs every open stage shares, AFK or HITL: a pause (the human's, or
// a failure's), a pause inherited from a container, a wait on open blockers.
func (e ProgressionEnv) holdStage(b bd.Bead) (Stage, bool) {
	if causes := bd.PausedCauses(b); len(causes) > 0 {
		if causes[0] == bd.PausedManual {
			return Stage{Status: StatusManualHold, Cause: "paused:manual"}, true
		}
		return Stage{Status: StatusOperationalFailure, Cause: "paused:" + causes[0]}, true
	}
	if id, _ := bd.PausedAncestor(b, e.lookup); id != "" {
		return Stage{Status: StatusManualHold, Cause: "inherited-pause", Holders: []string{id}}, true
	}
	if h := e.holdersOf(b); len(h) > 0 {
		return waitOf(h), true
	}
	return Stage{}, false
}

// inScope is the policy's optional narrowing: b carries one of Labels, and b or an
// ancestor is one of Initiatives, each only when set.
func (e ProgressionEnv) inScope(b bd.Bead) bool {
	if len(e.Policy.Labels) > 0 && !slices.ContainsFunc(e.Policy.Labels, b.HasLabel) {
		return false
	}
	if len(e.Policy.Initiatives) == 0 {
		return true
	}
	return slices.Contains(e.Policy.Initiatives, b.ID) || e.ancestorIn(b.Parent)
}

// ancestorIn is whether id or an open ancestor of it is one of the policy's Initiatives.
func (e ProgressionEnv) ancestorIn(id string) bool {
	seen := map[string]bool{}
	for ; id != "" && !seen[id]; id = e.Open[id].Parent {
		seen[id] = true
		if slices.Contains(e.Policy.Initiatives, id) {
			return true
		}
	}
	return false
}

// order is the eligible beads in launch order: effective priority, then own
// priority, then oldest first (ADR 0410 §5's order, age as the last key). Pure.
func (e ProgressionEnv) order(bs []bd.Bead) []bd.Bead {
	return slices.SortedStableFunc(slices.Values(bs), func(a, b bd.Bead) int {
		return cmp.Or(cmp.Compare(e.priorityOf(a), e.priorityOf(b)), cmp.Compare(a.Priority, b.Priority), a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID))
	})
}

// claimForProgression is the policy launch's one claim: the same dispatch.Claim the
// loop takes for an AFK bead (the per-bead hold, then the status CAS), through the
// same seam. A bead another launch (the TUI, a reconcile, the AFK path) holds or has
// claimed refuses here, so one bead never gets two sessions. The caller releases the
// hold once the session exists: from then on the detached-session table is the
// liveness source of a HITL bead (ADR 0036).
func claimForProgression(b bd.Bead) (release func(), err error) {
	hold, err := claimBead(b)
	if err != nil {
		return nil, err
	}
	return hold.Release, nil
}

// Seams over the session table and the session start, vars so the policy's tests
// run without tmux.
var (
	readSessions = session.Sessions
	startSession = session.Start
	// sessionLocator is where a human finds a bead's session (progression.awaiting_decision, ps --stages).
	sessionLocator = session.Locator
	// stallAfter is how long a policy session may sit on an ended turn, with no
	// closing line armed, before the loop records progression.stalled.
	stallAfter = 10 * time.Minute
)

// launched is the loop's memory of one policy launch, only to tell its evidence
// stages apart in events: dispatch accepted, work started, ended. A restart forgets
// it; the report re-derives every state from the graph.
type launched struct {
	bead      bd.Bead
	at        time.Time
	started   bool
	turnSince time.Time // zero unless the session sits on an ended turn
	stalled   bool
}

// noticeTurns is the awaiting-decision step: every policy session whose turn ended with no
// closing line armed is a decision waiting on the human, recorded as exactly one
// progression.awaiting_decision per (bead, session, turn), the turn being the session's
// @turnat stamp, so a later tick on the same turn is quiet and a new turn ending is a new
// event. The evidence is the session table and the bead's label, so a loop restart loses
// only the dedupe memory: it re-announces each turn still waiting, once.
func (l *Loop) noticeTurns(env ProgressionEnv) {
	l.mu.Lock()
	var events []func()
	for id, s := range env.Sessions {
		b, ok := env.Open[id]
		if !ok || !b.HasLabel(ProgressionLaunchedLabel) {
			delete(l.noticed, id)
			continue
		}
		if s.State != session.Alive || s.Waiting != session.WaitTurn || s.Armed() {
			delete(l.noticed, id) // not on an ended turn: the next end is a new turn
			continue
		}
		key := fmt.Sprintf("%s@%d", s.Session, s.TurnAt.UnixNano())
		if l.noticed[id] == key {
			continue
		}
		if l.noticed == nil {
			l.noticed = map[string]string{}
		}
		l.noticed[id] = key
		turn := ""
		if !s.TurnAt.IsZero() {
			turn = s.TurnAt.UTC().Format(time.RFC3339Nano)
		}
		attrs := append(eventlog.BeadAttrs(b), "session", s.Session, "turn", turn, "locator", sessionLocator(id), "message", s.TurnMsg)
		events = append(events, func() { slog.Warn("progression.awaiting_decision", attrs...) })
	}
	for id := range l.noticed {
		if _, ok := env.Sessions[id]; !ok { // the session is gone: forget its turn
			delete(l.noticed, id)
		}
	}
	l.mu.Unlock()
	for _, f := range events {
		f()
	}
}

// progress is the policy step of a tick, after the AFK dispatch: it launches the
// ready eligible Signals and Surveys in order while capacity lasts. busy is the AFK
// efforts holding slots, this tick's picks included. Every failure leaves the bead
// for the human's launch; a bead that cannot launch never blocks another.
func (l *Loop) progress(ready, open []bd.Bead, busy int) {
	pol := ProgressionSetting(".")
	if !pol.Enabled {
		return
	}
	sessions, err := readSessions()
	if err != nil { // capacity is unknown: launch nothing
		slog.Warn("progression.sessions_unreadable", "err", err.Error())
		return
	}
	env := newProgressionEnv(pol, open, sessions, l.limitHeld(), busy)
	l.reviewLaunched(env)
	l.noticeTurns(env)
	var eligible []bd.Bead
	seen := map[string]bool{}
	for _, b := range ready {
		if b.Status != "open" || !pol.Covers(b.Kind) {
			continue
		}
		seen[b.ID] = true
		st, ok := env.HITLStage(b)
		l.noteWait(b, st, ok)
		if ok {
			eligible = append(eligible, b)
		}
	}
	l.pruneWaits(seen)
	for _, b := range env.order(eligible) {
		if l.leaving() || env.Free <= 0 {
			break
		}
		if err := l.launchProgression(b); err != nil {
			continue // the next eligible bead is independent
		}
		env.Free-- // a new session is working: it holds a slot until its turn ends
		env.Working++
	}
}

// policyWorking is the alive policy sessions that are working, the slots they hold in
// the shared pool: the AFK dispatch counts them with its efforts. It reads the session
// table only when an open bead carries the policy's label, so a Workspace that never
// turned the policy on pays nothing. An unreadable table counts none: it never stops
// the AFK dispatch.
func (l *Loop) policyWorking(open []bd.Bead) int {
	byID := map[string]bd.Bead{}
	for _, b := range open {
		if b.HasLabel(ProgressionLaunchedLabel) {
			byID[b.ID] = b
		}
	}
	if len(byID) == 0 {
		return 0
	}
	sessions, err := readSessions()
	if err != nil {
		return 0
	}
	working, _, _ := policySplit(byID, sessions)
	return working
}

// newProgressionEnv assembles the env from a tick's reads. afkBusy is the AFK efforts
// holding slots (without the policy's own sessions). Free is the shared pool minus
// those, minus the policy sessions that are working, minus a human's live sessions;
// a policy session idle on a decision holds no slot. A Pool of 0 (the machine-local
// cap) therefore holds the policy too.
func newProgressionEnv(pol Progression, open []bd.Bead, sessions map[string]session.Info, limited bool, afkBusy int) ProgressionEnv {
	env := ProgressionEnv{Policy: pol, Open: map[string]bd.Bead{}, Sessions: sessions, Limited: limited,
		AutoExitOn: AutoExitSetting(".").D > 0}
	for _, b := range open {
		env.Open[b.ID] = b
	}
	working, waiting, other := policySplit(env.Open, sessions)
	env.Working, env.Waiting = working, waiting
	env.Free = Pool(".") - afkBusy - working - other
	return env
}

// launchProgression launches b as its owner's HITL session, the TUI's launch with
// the policy brief. Order, as the TUI's: refusals first (no owner, an unrunnable
// profile), then the one claim, then the durable label, then the session; a failure
// after the claim releases it. Three consecutive failed launches pause the bead
// paused:failing, as a failing effort does (ADR 0078).
func (l *Loop) launchProgression(b bd.Bead) error {
	crew, ok := l.Crew[ownerOf(b)]
	if !ok {
		slog.Warn("loop.no_owner", eventlog.BeadAttrs(b)...)
		return fmt.Errorf("no crewmate owns %s", b.Kind)
	}
	refused, err := dispatch.Admit(l.Ctx, b, bd.Pause)
	if err != nil {
		return err
	}
	if refused != nil { // paused:profile, written by Admit: the bead is not launched
		return refused
	}
	ctx, profile := l.Ctx, ""
	if p, ok := l.Ctx.(dispatch.Profiled); ok {
		if ctx, profile, err = p.ForKind(b.Kind); err != nil {
			return l.launchFailed(b, "profile", err)
		}
	}
	lc, err := crew.Launch(contract.WithProgressionBrief(contract.WithClosingLine(ctx), b.Kind), contract.Bead{ID: b.ID, Kind: b.Kind})
	if err != nil {
		return l.launchFailed(b, "launch-command", err)
	}
	ac, ok := lc.(contract.AgentCommand)
	if !ok || len(ac.Argv) == 0 {
		return l.launchFailed(b, "launch-command", fmt.Errorf("launch returned %T", lc))
	}
	ac.Profile = profile
	release, err := claimForProgression(b)
	if err != nil { // another launch has the bead: not a failure, nothing started
		slog.Info("progression.claim_refused", append(eventlog.BeadAttrs(b), "err", err.Error())...)
		return err
	}
	defer release()
	if err := bd.AddLabel(b.ID, ProgressionLaunchedLabel); err != nil {
		_ = bd.Unclaim(b.ID)
		return l.launchFailed(b, "label", err)
	}
	if err := startSession(b, ac); err != nil {
		_ = bd.RemoveLabel(b.ID, ProgressionLaunchedLabel)
		_ = bd.Unclaim(b.ID)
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
}

// reviewLaunched is the evidence step: for each remembered launch it records the
// stage the session has reached, each once. A live session seen on a later tick is
// work started (progression.started); a session that sits on an ended turn with no
// closing line armed for stallAfter is progression.stalled, the exact blocker of a
// turn that finished without publishing (its Drafts publish only at a clean exit);
// a session gone is progression.ended, its bead closed or left open (a decision
// raised).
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
			if s.Waiting == session.WaitTurn && !s.Armed() {
				if ln.turnSince.IsZero() {
					ln.turnSince = now()
				}
				if waited := now().Sub(ln.turnSince); !ln.stalled && waited >= stallAfter {
					ln.stalled = true
					events = append(events, func() {
						slog.Warn("progression.stalled", append(attrs, "cause", "turn-ended-without-closing-line", "waited", waited.Round(time.Second).String())...)
					})
				}
			} else {
				ln.turnSince, ln.stalled = time.Time{}, false
			}
		case session.Exited:
			// the pane is kept for a resume: the human's call, and a failure to report once
			if !ln.stalled {
				ln.stalled = true
				events = append(events, func() { slog.Warn("progression.stalled", append(attrs, "cause", "session-exited", "rc", s.RC)...) })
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
