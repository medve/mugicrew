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
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/registry"
	"jayulabs.org/mugicrew/session"
)

// Authorized progression (ADR 0471): an opt-in [progression] policy that lets the
// loop launch an eligible technical HITL stage itself, as the human otherwise
// presses launch. The registry rows stay as they are (ADR 0006, ADR 0129): the loop's
// AFK path still never dispatches a Signal or Survey. This is a second, separate
// step of the tick, off unless the Workspace turns it on.

// ProgressionKinds are the configurable entry points. Routine Chart review
// follows Survey scope. Errand eligibility also requires HumanGate.
var ProgressionKinds = []contract.Kind{contract.KindSignal, contract.KindSurvey, contract.KindErrand}

// DefaultProgressionKinds is what an enabled policy covers with no kinds key: the
// narrower pair. An Errand is a further opt-in.
var DefaultProgressionKinds = []contract.Kind{contract.KindSignal, contract.KindSurvey}

// A launch is consumed even after a crash. A pending decision survives a
// quota reset independently of that launch.
const ProgressionLaunchedLabel = "progression:launched"
const DecisionLabel = registry.DecisionLabel

// The defaults of an enabled policy: the conservative ones.
const (
	DefaultProgressionMaxPriority = 1  // P0 and P1
	DefaultProgressionMaxWaiting  = 3  // policy sessions idle on a human's decision at once
	DefaultProgressionMaxTurnMin  = 90 // minutes a working turn may run with no pane output before progression.stalled
)

// Progression is the resolved [progression] policy and where it came from.
type Progression struct {
	Enabled     bool
	AutoRebase  bool
	Routine     bool            // Route settled work through its existing owner and review, including Chart defog work.
	Kinds       []contract.Kind // the covered kinds, a subset of ProgressionKinds
	MaxPriority int             // launch a bead whose effective priority is at most this (P0 is 0)
	MaxWaiting  int             // policy sessions idle on a human's decision at once (they hold no pool slot)
	MaxTurnMin  int             // minutes a working turn may run with no pane output before progression.stalled
	Initiatives []string        // when set, only beads under one of these ids (an ancestor or itself)
	Labels      []string        // when set, only beads carrying one of these labels (the bead or an ancestor)
	Source      string          // "local" | "config.toml" | "default"
	Unusable    string          // the first layer skipped as unusable; "" if none
}

// Covers reports whether the policy covers kind.
func (p Progression) Covers(k contract.Kind) bool {
	if k == contract.KindGrilling || k == contract.KindPrototype {
		return p.Routine && p.Covers(contract.KindSurvey)
	}
	return p.Enabled && slices.Contains(p.Kinds, k)
}

func (e ProgressionEnv) openChart(id string) bool {
	chart, ok := e.Open[id]
	return id != "" && ok && chart.Kind == contract.KindChart && chart.Status == "open"
}

// A Source line alone could be quoted text. Require its actual review on this
// Chart. An explicit hand-back lets Nami check a recorded answer once.
func (e ProgressionEnv) routineGrilling(b bd.Bead) bool {
	if !e.Policy.Covers(b.Kind) || b.Kind != contract.KindGrilling {
		return false
	}
	if !e.openChart(b.Parent) {
		return false
	}
	for _, x := range e.Open {
		if x.Kind == contract.KindChartConflict && slices.Contains(x.BlockedBy, b.ID) {
			return false
		}
	}
	if b.HasLabel(ProgressionAutoLabel) {
		return strings.TrimSpace(b.Notes) != ""
	}
	if len(contract.SourcesOf(b.Description)) == 0 || len(b.DiscoveredFrom) != 1 {
		return false
	}
	review, err := e.lookup(b.DiscoveredFrom[0])
	return err == nil && review.Kind == contract.KindForgeReview && review.Parent == b.Parent && review.Status == "closed"
}

// ProgressionSetting reads [progression] from the local layer, then the checked-in one,
// then off, re-read on every call. The local layer wins as a whole table. This table is
// an authority grant, so an unusable layer never falls through to a weaker one: a
// malformed table, a mistyped or unknown key, an empty initiatives or labels list or an
// unknown kind warns config.unusable and reads OFF. An unusable local layer reads off even
// when the checked-in table enables the policy, so an operator's off switch with a typo in
// it still stops the launches.
func ProgressionSetting(root string) Progression {
	l := resolve(root, readProgression, Progression{})
	if l.unusable == "local" {
		return Progression{Source: "local", Unusable: "local"}
	}
	p := l.v
	p.Source, p.Unusable = l.source, l.unusable
	return p
}

// readProgression decodes [progression] from one config file; path "" is missing.
func readProgression(path string) (Progression, cfglayer.State) {
	var cfg struct {
		Progression *struct {
			Enabled     *bool
			AutoRebase  bool `toml:"auto_rebase"`
			Routine     bool
			Kinds       *[]string
			MaxPriority *int `toml:"max_priority"`
			MaxWaiting  *int `toml:"max_waiting"`
			MaxTurnMin  *int `toml:"max_turn_minutes"`
			Initiatives *[]string
			Labels      *[]string
		}
	}
	md, state := cfglayer.DecodeMeta(path, &cfg)
	if state != cfglayer.Set {
		return Progression{}, state
	}
	c := cfg.Progression
	if c == nil {
		return Progression{}, cfglayer.Missing
	}
	p := Progression{AutoRebase: c.AutoRebase, Routine: c.Routine, MaxPriority: DefaultProgressionMaxPriority, MaxWaiting: DefaultProgressionMaxWaiting, MaxTurnMin: DefaultProgressionMaxTurnMin}
	p.Kinds = slices.Clone(DefaultProgressionKinds)
	bad := func(what string, v any) (Progression, cfglayer.State) {
		slog.Warn("config.unusable", "path", path, "progression", what, "value", fmt.Sprint(v))
		return Progression{}, cfglayer.Unusable
	}
	// A key the table does not know is a typo in a key that narrows (initiative for
	// initiatives) or limits the grant, and would read as the wider default.
	for _, k := range md.Undecoded() {
		if len(k) > 0 && k[0] == "progression" {
			return bad("unknown key", k.String())
		}
	}
	// An empty list is not "no scope" and not "nothing": it is a mistake, so it is unusable.
	for name, list := range map[string]*[]string{"initiatives": c.Initiatives, "labels": c.Labels} {
		if list == nil {
			continue
		}
		if len(*list) == 0 || slices.Contains(*list, "") {
			return bad(name, fmt.Sprintf("%q", *list))
		}
	}
	if c.Initiatives != nil {
		p.Initiatives = *c.Initiatives
	}
	if c.Labels != nil {
		p.Labels = *c.Labels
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
	if c.MaxTurnMin != nil {
		if *c.MaxTurnMin < 1 {
			return bad("max_turn_minutes", *c.MaxTurnMin)
		}
		p.MaxTurnMin = *c.MaxTurnMin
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
	Free       int                     // free slots: pool minus AFK efforts and all working sessions
	Working    int                     // alive policy sessions that are working: each holds a pool slot
	Waiting    int                     // alive policy sessions idle on a human's decision: they hold no slot, and are capped by MaxWaiting
	closed     map[string]bd.Bead      // beads read through bd because they are not open (closed ancestors), once each
}

// idleWaiting is whether a live session sits on the human: a prompt is up, or its turn
// ended with no closing line armed. It does no work until the human answers, so it holds
// no pool slot. A turn that armed Auto-exit is about to exit and still counts as working,
// and so does a lapsed wait on background work (backgroundWait).
func idleWaiting(s session.Info, b bd.Bead, limit time.Duration) bool {
	return s.State == session.Alive && !s.Closing && !backgroundWait(s, b, limit) && (s.Waiting == session.WaitAsk || (s.Waiting == session.WaitTurn && !s.Armed()))
}

// rawBackground is whether s's turn bit carries the @bgwork mark of a lapsed background_grace
// (ADR 0447, 0478): its last Stop left work pending and nobody has answered since. A question the
// agent raised (the decision label) keeps a session a human wait, a prompt up (ask) is no turn bit,
// and an armed Auto-exit or a close is read as before.
func rawBackground(s session.Info, b bd.Bead) bool {
	return s.Waiting == session.WaitTurn && s.Background && !s.Armed() && !s.Closing && !b.HasLabel(DecisionLabel)
}

// backgroundSince is the clock of a background wait: the turn's end (@turnat), else the lapse the
// mark itself carries. Zero when neither is known (a mark of an older shape).
func backgroundSince(s session.Info) time.Time {
	if !s.TurnAt.IsZero() {
		return s.TurnAt
	}
	return s.BackgroundAt
}

// backgroundLimit is how long a background wait lasts: max_turn_minutes, the default when it is
// below 1, so the state always ends.
func backgroundLimit(maxTurnMin int) time.Duration {
	if maxTurnMin < 1 {
		maxTurnMin = DefaultProgressionMaxTurnMin
	}
	return time.Duration(maxTurnMin) * time.Minute
}

// backgroundWait is whether s is working on its background command, not idle on a human: the
// mark is set and the turn ended less than limit ago. Its command uses the machine, so it holds a
// pool slot. Past the limit, or with no clock, a dead command or a forgotten dev server must not
// hold a slot forever: the session falls back to the human wait it would be without the mark.
func backgroundWait(s session.Info, b bd.Bead, limit time.Duration) bool {
	since := backgroundSince(s)
	return rawBackground(s, b) && !since.IsZero() && now().Sub(since) < limit
}

// policySplit is the alive policy sessions of a session table, working and idle-waiting,
// and the working sessions launched by a human. Only policy waits count toward max_waiting.
func policySplit(open map[string]bd.Bead, sessions map[string]session.Info, limit time.Duration) (working, waiting, other int) {
	for id, s := range sessions {
		switch {
		case s.State != session.Alive:
		case idleWaiting(s, open[id], limit):
			if open[id].HasLabel(ProgressionLaunchedLabel) {
				waiting++
			}
		case !open[id].HasLabel(ProgressionLaunchedLabel):
			other++
		default:
			working++
		}
	}
	return working, waiting, other
}

// lookup resolves id to its bead: the open set first, then bd for one outside it (a
// closed ancestor still carries its pause and its scope, as the AFK path's walk reads
// it, loop/verdict.go inheritedPauseOf), each read once per env. An unreadable id is
// an error, which every caller treats as a hold or an exclusion, never as "no ancestor".
func (e ProgressionEnv) lookup(id string) (bd.Bead, error) {
	if b, ok := e.Open[id]; ok {
		return b, nil
	}
	if b, ok := e.closed[id]; ok {
		return b, nil
	}
	b, err := bd.Show(id)
	if err != nil {
		return bd.Bead{}, err
	}
	if e.closed != nil {
		e.closed[id] = b
	}
	return b, nil
}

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
	if st.Status == StatusAwaitingHumanDecision {
		st.Status = StatusAwaitingPrerequisite
	} // Only the holder needs a decision.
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
	_, recorded := git.ParseLine(b.Notes, bd.ApprovalDecisionKey)
	if b.HasLabel(DecisionLabel) || bd.AwaitingUndraft(b) || b.Kind == contract.KindApproval && recorded {
		return Stage{Status: StatusAwaitingHumanDecision, Cause: "decision-record-open"}, false
	}
	// The HITL fallback permits recovery. A failed packet alone asks no question.
	if b.Kind == contract.KindApproval && b.HasLabel(registry.AutoApproveFailedLabel) {
		return Stage{Status: StatusOperationalFailure, Cause: registry.AutoApproveFailedLabel}, false
	}
	if b.HasLabel(ProgressionLaunchedLabel) {
		return Stage{Status: e.unfinishedTurn(b), Cause: "autolaunched-session-ended-open"}, false
	}
	// A ready Grilling or Pivot is the question itself, native and open: the human's to answer.
	if b.Kind == contract.KindGrilling && !e.routineGrilling(b) || b.Kind == contract.KindPivot || b.Kind == contract.KindApproval {
		return Stage{Status: StatusAwaitingHumanDecision, Cause: "decision-record-open"}, false
	}
	// An Errand with a step only a human may take is never launched by the policy, covered or not.
	if why := HumanGate(b); why != "" {
		return Stage{Status: StatusAwaitingHumanDecision, Cause: "human-gate:" + why}, false
	}
	if !e.Policy.Covers(b.Kind) {
		cause := "human-launch-only:policy-off"
		if e.Policy.Enabled {
			cause = "human-launch-only:kind-not-covered"
		}
		return Stage{Status: StatusReadyNotDispatched, Cause: cause}, false
	}
	if b.Kind == contract.KindPrototype {
		if !e.openChart(b.Parent) {
			return Stage{Status: StatusReadyNotDispatched, Cause: "human-launch-only:no-open-chart"}, false
		}
		for _, x := range e.Open {
			if x.Kind == contract.KindChartConflict && x.Unclosed() && slices.Contains(x.BlockedBy, b.ID) {
				return Stage{Status: StatusAwaitingPrerequisite, Cause: "chart-conflict", Holders: []string{x.ID}}, false
			}
		}
	}
	if p := e.priorityOf(b); p > e.Policy.MaxPriority {
		return Stage{Status: StatusReadyNotDispatched, Cause: fmt.Sprintf("human-launch-only:priority-P%d-over-P%d", p, e.Policy.MaxPriority)}, false
	}
	if !e.inScope(b) {
		return Stage{Status: StatusReadyNotDispatched, Cause: "human-launch-only:outside-scope"}, false
	}
	if b.Kind == contract.KindErrand {
		// no Check: line: nothing to verify, so a session could report every Check passed of any
		// work; no opt-in label: nobody marked this Errand safe to run alone.
		if !HasCheckLine(b) {
			return Stage{Status: StatusAwaitingHumanDecision, Cause: "human-gate:no-check-line"}, false
		}
		if !b.HasLabel(ProgressionAutoLabel) {
			return Stage{Status: StatusReadyNotDispatched, Cause: "human-launch-only:no-progression-auto-label"}, false
		}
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
	if id := e.errandSessionLive(b); id != "" { // one live policy Errand session per repo root
		return Stage{Status: StatusResourceWait, Cause: "errand-root-busy", Holders: []string{id}}, false
	}
	return Stage{Status: StatusReadyNotDispatched, Cause: "eligible"}, true
}

// errandSessionLive is the id of another Errand whose session is live (an
// Errand works at the repo root, with no worktree of its own, so two would share one
// checkout), "" when there is none or b is not an Errand.
func (e ProgressionEnv) errandSessionLive(b bd.Bead) string {
	if b.Kind != contract.KindErrand {
		return ""
	}
	ids := make([]string, 0, 1)
	for id, s := range e.Sessions {
		if id == b.ID || s.State != session.Alive {
			continue
		}
		// Any live session of an Errand bead counts, however it started and whatever its
		// label: a limited policy session has its launch label back, and a human's has none.
		// A bead that cannot be read holds, as the launch's own read does.
		x, err := e.lookup(id)
		if err != nil || x.Kind == contract.KindErrand {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// holdStage is the legs every open stage shares, AFK or HITL: a pause (the human's, or
// a failure's), a pause inherited from a container, a wait on open blockers.
func (e ProgressionEnv) holdStage(b bd.Bead) (Stage, bool) {
	if causes := bd.PausedCauses(b); len(causes) > 0 {
		if causes[0] == bd.PausedManual {
			return Stage{Status: StatusManualHold, Cause: "paused:manual"}, true
		}
		if len(causes) == 1 && b.Kind == contract.KindSpec && causes[0] == bd.PausedFailing && b.HasLabel(DecisionLabel) {
			return Stage{Status: StatusAwaitingHumanDecision, Cause: "decision-required"}, true
		}
		if len(causes) == 1 && causes[0] == bd.PausedNotBuilt && session.HoldOf(b).Reason == "needs-human" {
			return Stage{Status: StatusAwaitingHumanDecision, Cause: "decision-required"}, true
		}
		return Stage{Status: StatusOperationalFailure, Cause: "paused:" + causes[0]}, true
	}
	id, err := bd.PausedAncestor(b, e.lookup)
	if err != nil { // an ancestor that cannot be read may be paused: hold, never launch on a guess
		return Stage{Status: StatusOperationalFailure, Cause: "ancestor-unreadable"}, true
	}
	if id != "" {
		return Stage{Status: StatusManualHold, Cause: "inherited-pause", Holders: []string{id}}, true
	}
	if h := e.holdersOf(b); len(h) > 0 {
		return waitOf(h), true
	}
	return Stage{}, false
}

// inScope is the policy's optional narrowing: b or an ancestor carries one of Labels, and b or an
// ancestor is one of Initiatives, each only when set.
func (e ProgressionEnv) inScope(b bd.Bead) bool {
	if len(e.Policy.Labels) > 0 && !e.inChain(b, func(x bd.Bead) bool { return slices.ContainsFunc(e.Policy.Labels, x.HasLabel) }) {
		return false
	}
	if len(e.Policy.Initiatives) == 0 {
		return true
	}
	return e.inChain(b, func(x bd.Bead) bool { return slices.Contains(e.Policy.Initiatives, x.ID) })
}

// inChain is whether b or any ancestor of it (closed ones included) satisfies pred. An
// ancestor that cannot be read ends the walk with false: a scope never widens on an error.
func (e ProgressionEnv) inChain(b bd.Bead, pred func(bd.Bead) bool) bool {
	seen := map[string]bool{}
	for x := b; !seen[x.ID]; {
		seen[x.ID] = true
		if pred(x) {
			return true
		}
		if x.Parent == "" {
			return false
		}
		anc, err := e.lookup(x.Parent)
		if err != nil {
			return false
		}
		x = anc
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

// PolicyWorking is the alive policy sessions of a session table that are working: each
// holds a slot of the shared pool next to the AFK efforts (ADR 0471). beads are the
// open beads, read for the launch label; a session idle on a human's decision, an
// exited pane and a human's own session are not counted. The loop's AFK dispatch, the
// policy's capacity, the TUI's run-now gate and its in-flight gauge all read this one count.
func PolicyWorking(root string, beads []bd.Bead, sessions map[string]session.Info) int {
	byID := map[string]bd.Bead{}
	for _, b := range beads {
		if b.HasLabel(ProgressionLaunchedLabel) {
			byID[b.ID] = b
		}
	}
	if len(byID) == 0 {
		return 0
	}
	var limit time.Duration
	for _, s := range sessions {
		if s.Background {
			limit = backgroundLimit(ProgressionSetting(root).MaxTurnMin)
			break
		}
	}
	working, _, _ := policySplit(byID, sessions, limit)
	return working
}
