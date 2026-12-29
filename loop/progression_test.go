package loop

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"os/exec"
	"path/filepath"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/liveness"
	"jayulabs.org/mugicrew/luffy"
	"jayulabs.org/mugicrew/nami"
	"jayulabs.org/mugicrew/registry"
	"jayulabs.org/mugicrew/session"
)

// progHarness is a disposable workspace for the policy step: a git repo whose
// .mugicrew/config.toml holds the policy, a fake graph, a scripted session table and a
// recording session start. Nothing reaches tmux, a real bd or an agent.
type progHarness struct {
	t        *testing.T
	g        *bdtest.Fake
	l        *Loop
	mu       sync.Mutex
	started  []string // bead ids session.Start ran for, in order
	prompts  map[string]string
	sessions map[string]session.Info
	startErr error
	evs      *[]eventlogtest.Event
}

// fakeHarness is the agent harness: a launch command is the prompt itself.
type fakeHarness struct{}

func (fakeHarness) Run(contract.Ctx, contract.Invocation) (contract.Result, error) {
	panic("an interactive launch never calls Run")
}
func (fakeHarness) LaunchCommand(inv contract.Invocation) (contract.LaunchCommand, error) {
	return contract.AgentCommand{Argv: []string{"agent", inv.Prompt}, SessionID: "sess-" + inv.BeadID}, nil
}
func (fakeHarness) ResumeCommand(string, bool) (contract.AgentCommand, error) {
	return contract.AgentCommand{}, errors.New("no resume")
}

type fakeCtx struct{}

func (fakeCtx) Harness() contract.Harness { return fakeHarness{} }

// fakeCrew launches a stage prompt through the ctx's harness, as a real crewmate does.
type fakeCrew struct{}

func (fakeCrew) Run(contract.Ctx, contract.Bead) error { return errors.New("no AFK run") }
func (fakeCrew) Launch(ctx contract.Ctx, b contract.Bead) (contract.LaunchCommand, error) {
	return ctx.Harness().LaunchCommand(contract.Invocation{BeadID: b.ID, Prompt: "STAGE PROMPT for " + b.ID})
}

// newProg builds the harness around config (the body of .mugicrew/config.toml) and beads.
func newProg(t *testing.T, config string, beads ...bd.Bead) *progHarness {
	t.Helper()
	root := gitRepo(t)
	writeConfig(t, root, config)
	t.Chdir(root)
	h := &progHarness{t: t, prompts: map[string]string{}, sessions: map[string]session.Info{}}
	h.g = bdtest.New(t, beads...)
	h.evs = eventlogtest.Capture(t)
	oRead, oStart, oClaim, oPolicyClaim, oLoc := readSessions, startSession, claimBead, claimPolicyBead, sessionLocator
	t.Cleanup(func() {
		readSessions, startSession, claimBead, claimPolicyBead, sessionLocator = oRead, oStart, oClaim, oPolicyClaim, oLoc
	})
	sessionLocator = func(id string) string { return "tmux:" + id }
	readSessions = func() (map[string]session.Info, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		out := map[string]session.Info{}
		for k, v := range h.sessions {
			out[k] = v
		}
		return out, nil
	}
	startSession = func(b bd.Bead, ac contract.AgentCommand, _ string) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.startErr != nil {
			return h.startErr
		}
		h.started = append(h.started, b.ID)
		h.prompts[b.ID] = ac.Argv[1]
		h.sessions[b.ID] = session.Info{State: session.Alive}
		return nil
	}
	// the loop's real claim primitive's status CAS over the fake: the same bd.Claim the TUI's launch takes
	claimBead = func(b bd.Bead) (*liveness.Hold, error) { return nil, bd.Claim(b.ID) }
	claimPolicyBead = func(b bd.Bead) (*liveness.Hold, string, error) {
		token, err := bd.ClaimWithToken(b.ID)
		return nil, token, err
	}
	h.l = &Loop{Ctx: fakeCtx{}, Crew: map[string]contract.Crewmate{"luffy": fakeCrew{}, "nami": fakeCrew{}, "brook": fakeCrew{}}}
	return h
}

// progress runs one policy step over the fake graph's current frontier.
func (h *progHarness) progress() {
	h.t.Helper()
	ready, err := bd.Ready()
	if err != nil {
		h.t.Fatal(err)
	}
	open, err := bd.OpenList()
	if err != nil {
		h.t.Fatal(err)
	}
	h.l.progress(ready, open, 0)
}

func (h *progHarness) startedIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.started)
}

const policyOn = "concurrency = 3\n[progression]\nenabled = true\n"

var t0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func sig(id string, prio int, age time.Duration, extra ...func(*bd.Bead)) bd.Bead {
	b := bd.Bead{ID: id, Kind: contract.KindSignal, Status: "open", Priority: prio, Created: t0.Add(age), Parent: "ini", Labels: []string{"kind:signal"}}
	for _, f := range extra {
		f(&b)
	}
	return b
}

var progBase = []bd.Bead{
	{ID: "ini", Kind: contract.KindInitiative, Status: "open", Container: true, Priority: 2},
	{ID: "ch", Kind: contract.KindChart, Status: "open", Container: true, Priority: 0, Parent: "ini", Description: "## Decisions-so-far"},
}

func with(base []bd.Bead, more ...bd.Bead) []bd.Bead { return append(slices.Clone(base), more...) }

// An authorized, ready Signal and Survey are launched with no human step: each gets a
// claim, the durable label, a session whose prompt is the stage prompt, then the policy
// brief, then the closing line last.
func TestProgressionLaunchesAuthorizedSignalAndSurvey(t *testing.T) {
	survey := bd.Bead{ID: "sv", Kind: contract.KindSurvey, Status: "open", Priority: 2, Parent: "ch", Created: t0.Add(time.Minute)}
	h := newProg(t, policyOn, with(progBase, sig("sg", 0, 0), survey)...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"sg", "sv"}) {
		t.Fatalf("started %v, want the P0 Signal then the Survey (effective P0 under its Chart)", got)
	}
	for _, id := range []string{"sg", "sv"} {
		b := h.g.Bead(id)
		if b.Status != "in_progress" || !b.HasLabel(ProgressionLaunchedLabel) {
			t.Errorf("%s = %s %v, want claimed and labelled %s", id, b.Status, b.Labels, ProgressionLaunchedLabel)
		}
		p := h.prompts[id]
		stage, brief, closing := strings.Index(p, "STAGE PROMPT"), strings.Index(p, "Policy-launched session"), strings.Index(p, contract.ClosingPhrase)
		if stage < 0 || brief < stage || closing < brief {
			t.Errorf("%s prompt order wrong (stage %d, brief %d, closing %d)", id, stage, brief, closing)
		}
	}
	if !strings.Contains(h.prompts["sg"], "Signal triage without a human") || !strings.Contains(h.prompts["sv"], "Charting without a human") {
		t.Error("each kind carries its own section of the brief")
	}
	if n := countEvents(*h.evs, "progression.launched"); n != 2 {
		t.Errorf("progression.launched events = %d, want 2 (dispatch accepted, one each)", n)
	}
}

func countEvents(evs []eventlogtest.Event, name string) int {
	n := 0
	for _, e := range evs {
		if e.Name == name {
			n++
		}
	}
	return n
}

func lastWait(evs []eventlogtest.Event, id string) (status, cause string) {
	for _, e := range slices.Backward(evs) {
		if e.Name == "progression.waiting" && e.Attrs["bead"] == id {
			return fmt.Sprint(e.Attrs["status"]), fmt.Sprint(e.Attrs["cause"])
		}
	}
	return "", ""
}

// Nothing the policy excludes starts: a manual hold, a pause inherited from the Chart,
// an exhausted provider, a full pool, work over the priority threshold, a disabled or
// narrower policy, an earlier launch, a wait on a human or an outside owner, a scope
// that does not name the bead, Auto-exit off. Each names its one status and cause.
func TestProgressionIneligibleDoesNotStart(t *testing.T) {
	cases := []struct {
		name         string
		config       string
		bead         bd.Bead
		more         []bd.Bead
		sessions     map[string]session.Info
		limited      bool
		status, why  StageStatus
		wantCause    string
		wantNoWaitEv bool
		offFrontier  bool // bd ready hides it: only the report reads its wait
	}{
		{name: "manual hold", config: policyOn, bead: sig("x", 0, 0, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") }), status: StatusManualHold, wantCause: "paused:manual"},
		{name: "pause inherited from the Chart", config: policyOn, bead: bd.Bead{ID: "x", Kind: contract.KindSurvey, Status: "open", Parent: "pch"},
			more: []bd.Bead{{ID: "pch", Kind: contract.KindChart, Status: "open", Container: true, Labels: []string{"paused:manual"}}}, status: StatusManualHold, wantCause: "inherited-pause"},
		{name: "failing pause", config: policyOn, bead: sig("x", 0, 0, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:failing") }), status: StatusOperationalFailure, wantCause: "paused:failing"},
		{name: "provider exhausted", config: policyOn, bead: sig("x", 0, 0), limited: true, status: StatusResourceWait, wantCause: "provider-limit"},
		{name: "pool full", config: policyOn, bead: sig("x", 0, 0), sessions: map[string]session.Info{"a": {State: session.Alive}, "b": {State: session.Alive}, "c": {State: session.Alive}}, status: StatusResourceWait, wantCause: "capacity-full"},
		{name: "waiting sessions full", config: "concurrency = 5\n[progression]\nenabled = true\nmax_waiting = 1\n", bead: sig("x", 0, 0), more: []bd.Bead{sig("live", 0, 0, func(b *bd.Bead) { b.Status = "in_progress"; b.Labels = append(b.Labels, ProgressionLaunchedLabel) })},
			sessions: map[string]session.Info{"live": {State: session.Alive, Waiting: session.WaitTurn}}, status: StatusResourceWait, wantCause: "waiting-sessions-full"},
		{name: "a working policy session holds a pool slot", config: "concurrency = 1\n[progression]\nenabled = true\n", bead: sig("x", 0, 0), more: []bd.Bead{sig("live", 0, 0, func(b *bd.Bead) { b.Status = "in_progress"; b.Labels = append(b.Labels, ProgressionLaunchedLabel) })},
			sessions: map[string]session.Info{"live": {State: session.Alive}}, status: StatusResourceWait, wantCause: "capacity-full"},
		{name: "over the priority threshold", config: policyOn, bead: sig("x", 2, 0), status: StatusReadyNotDispatched, wantCause: "human-launch-only:priority-P2-over-P1"},
		{name: "policy disabled", config: "[progression]\nenabled = false\n", bead: sig("x", 0, 0), wantNoWaitEv: true},
		{name: "kind not covered", config: "[progression]\nenabled = true\nkinds = [\"survey\"]\n", bead: sig("x", 0, 0), wantNoWaitEv: true},
		{name: "already launched once", config: policyOn, bead: sig("x", 0, 0, func(b *bd.Bead) { b.Labels = append(b.Labels, ProgressionLaunchedLabel) }), status: StatusAwaitingHumanDecision, wantCause: "autolaunched-session-ended-open"},
		{name: "waits on a human decision", config: policyOn, bead: sig("x", 0, 0, func(b *bd.Bead) { b.BlockedBy = []string{"pv"} }),
			more: []bd.Bead{{ID: "pv", Kind: contract.KindPivot, Status: "open"}}, status: StatusAwaitingPrerequisite, wantCause: "blocked-by-human-decision", offFrontier: true},
		{name: "waits on an outside owner", config: policyOn, bead: sig("x", 0, 0, func(b *bd.Bead) { b.BlockedBy = []string{"lt"} }),
			more: []bd.Bead{{ID: "lt", Kind: contract.KindLatch, Status: "open"}}, status: StatusAwaitingExternalOwner, wantCause: "blocked-by-external-owner", offFrontier: true},
		{name: "outside the named Initiatives", config: "concurrency = 3\n[progression]\nenabled = true\ninitiatives = [\"other\"]\n", bead: sig("x", 0, 0), status: StatusReadyNotDispatched, wantCause: "human-launch-only:outside-scope"},
		{name: "outside the named labels", config: "concurrency = 3\n[progression]\nenabled = true\nlabels = [\"area:corpus\"]\n", bead: sig("x", 0, 0), status: StatusReadyNotDispatched, wantCause: "human-launch-only:outside-scope"},
		{name: "auto-exit off", config: "concurrency = 3\nauto_exit = \"0s\"\n[progression]\nenabled = true\n", bead: sig("x", 0, 0), status: StatusReadyNotDispatched, wantCause: "auto-exit-off"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, c.config, with(progBase, append([]bd.Bead{c.bead}, c.more...)...)...)
			h.mu.Lock()
			for k, v := range c.sessions {
				h.sessions[k] = v
			}
			h.mu.Unlock()
			if c.limited {
				h.l.limitedUntil = now().Add(time.Hour)
			}
			h.progress()
			if got := h.startedIDs(); len(got) != 0 {
				t.Fatalf("started %v, want nothing", got)
			}
			if b := h.g.Bead("x"); b.Status != c.bead.Status || b.HasLabel(ProgressionLaunchedLabel) != c.bead.HasLabel(ProgressionLaunchedLabel) {
				t.Errorf("x was touched: %s %v", b.Status, b.Labels)
			}
			if c.wantNoWaitEv {
				return
			}
			st, why := lastWait(*h.evs, "x")
			if c.offFrontier {
				open, _ := bd.OpenList()
				s, _ := newProgressionEnv(ProgressionSetting("."), open, nil, false, 0).HITLStage(c.bead)
				st, why = string(s.Status), s.Cause
			}
			if st != string(c.status) || why != c.wantCause {
				t.Errorf("wait = %s/%s, want %s/%s", st, why, c.status, c.wantCause)
			}
		})
	}
}

// A bead that cannot launch never blocks an unrelated eligible one, whatever its age.
func TestProgressionBlockedItemDoesNotBlockUnrelatedWork(t *testing.T) {
	blocked := sig("old-blocked", 0, 0, func(b *bd.Bead) { b.BlockedBy = []string{"pv"} })
	held := sig("old-held", 0, time.Second, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
	free := sig("young-free", 1, time.Hour)
	h := newProg(t, policyOn, with(progBase, blocked, held, free, bd.Bead{ID: "pv", Kind: contract.KindPivot, Status: "open"})...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"young-free"}) {
		t.Errorf("started %v, want only the unrelated eligible Signal", got)
	}
}

// A failed launch of the first bead falls through to the next: its start error is its own.
func TestProgressionFailedLaunchDoesNotStopTheNext(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0), sig("b", 0, time.Second))...)
	n := 0
	oStart := startSession
	startSession = func(b bd.Bead, ac contract.AgentCommand, token string) error {
		if n++; n == 1 {
			return errors.New("tmux refused")
		}
		return oStart(b, ac, token)
	}
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("started %v, want only b", got)
	}
	if a := h.g.Bead("a"); a.Status != "open" || a.HasLabel(ProgressionLaunchedLabel) || a.Assignee != "" {
		t.Errorf("a after its failed start = %s %v by %q, want released: open, unlabelled, unassigned", a.Status, a.Labels, a.Assignee)
	}
}

// Three consecutive failed launches pause the bead paused:failing, as a failing effort does.
func TestProgressionRepeatedLaunchFailurePauses(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	h.startErr = errors.New("tmux refused")
	for range PauseAfter {
		h.progress()
	}
	if a := h.g.Bead("a"); !a.HasLabel("paused:failing") {
		t.Errorf("labels = %v, want paused:failing after %d failed launches", a.Labels, PauseAfter)
	}
	h.startErr = nil
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Errorf("a paused bead started: %v", got)
	}
}

// Launch order is effective priority, then own priority, then oldest first; each launch
// spends a slot, so a one-slot pool takes only the first.
func TestProgressionOrdersByPriorityThenAge(t *testing.T) {
	beads := with(progBase, sig("p1-old", 1, 0), sig("p0-young", 0, time.Hour), sig("p0-old", 0, time.Minute))
	h := newProg(t, "concurrency = 9\n[progression]\nenabled = true\n", beads...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"p0-old", "p0-young", "p1-old"}) {
		t.Errorf("order = %v", got)
	}
	h = newProg(t, "concurrency = 1\n[progression]\nenabled = true\n", beads...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"p0-old"}) {
		t.Errorf("one slot: started %v, want the oldest P0", got)
	}
}

// A live session or an AFK-full pool counts against capacity: the pool minus AFK efforts
// minus alive sessions is what the policy may take.
func TestProgressionCountsAFKAndLiveSessions(t *testing.T) {
	h := newProg(t, "concurrency = 3\n[progression]\nenabled = true\n", with(progBase, sig("a", 0, 0), sig("b", 0, time.Second), sig("c", 0, 2*time.Second))...)
	h.sessions["other"] = session.Info{State: session.Alive} // a human's session: one slot
	ready, _ := bd.Ready()
	open, _ := bd.OpenList()
	h.l.progress(ready, open, 1) // one AFK effort: another slot
	if got := h.startedIDs(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("started %v, want one launch in the single free slot", got)
	}
}

// One execution when the loop's launch races a manual one: both take the same status
// CAS (bd.Claim), so exactly one starts a session whichever wins, and a launch whose
// bead is already live or claimed is refused without a start.
func TestProgressionRaceWithManualLaunchStartsOnce(t *testing.T) {
	for range 25 {
		h := newProg(t, policyOn, with(progBase, sig("race", 0, 0))...)
		var manual atomic.Bool
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); h.progress() }()
		go func() {
			defer wg.Done()
			if err := bd.Claim("race"); err == nil { // the TUI launch's claim
				manual.Store(true)
			}
		}()
		wg.Wait()
		starts := len(h.startedIDs())
		if manual.Load() && starts != 0 || !manual.Load() && starts != 1 {
			t.Fatalf("manual won = %v but loop sessions started = %d: want exactly one executor", manual.Load(), starts)
		}
	}
	// a stale snapshot: the manual launch claimed after the tick read its ready list
	h := newProg(t, policyOn, with(progBase, sig("race", 0, 0))...)
	ready, _ := bd.Ready()
	open, _ := bd.OpenList()
	if err := bd.Claim("race"); err != nil {
		t.Fatal(err)
	}
	h.l.progress(ready, open, 0)
	if got := h.startedIDs(); len(got) != 0 {
		t.Errorf("started %v on a bead a manual launch claimed", got)
	}
	if h.g.Bead("race").HasLabel(ProgressionLaunchedLabel) || countEvents(*h.evs, "progression.claim_refused") != 1 {
		t.Error("a refused claim must write no label and record progression.claim_refused")
	}
	// and the other way: once the loop launched, a manual claim of the same bead is refused
	h = newProg(t, policyOn, with(progBase, sig("race", 0, 0))...)
	h.progress()
	if err := bd.Claim("race"); !errors.Is(err, bd.ErrClaimedSince) {
		t.Errorf("manual claim after the loop's = %v, want ErrClaimedSince", err)
	}
	// and a live session alone, with a stale open status, blocks a launch
	h = newProg(t, policyOn, with(progBase, sig("live", 0, 0))...)
	h.sessions["live"] = session.Info{State: session.Alive}
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Errorf("started %v over a live session", got)
	}
}

// A Signal whose session ended without closing it (it raised a decision) is awaiting a
// human decision and is not launched again; its claim was released at the session's exit.
func TestProgressionEscalatedSignalIsNotRelaunched(t *testing.T) {
	esc := sig("esc", 0, 0, func(b *bd.Bead) { b.Labels = append(b.Labels, ProgressionLaunchedLabel, "progression:decision") })
	h := newProg(t, policyOn, with(progBase, esc)...)
	for range 3 {
		h.progress()
	}
	if got := h.startedIDs(); len(got) != 0 {
		t.Fatalf("relaunched %v", got)
	}
	open, _ := bd.OpenList()
	ready, _ := bd.Ready()
	rows := classifyStages(newProgressionEnv(ProgressionSetting("."), open, nil, false, 0), ready, open, nil, 0, nil)
	if r := stageOf(rows, "esc"); r.Status != StatusAwaitingHumanDecision {
		t.Errorf("escalated Signal = %+v, want awaiting-human-decision", r)
	}
}

func stageOf(rows []StageRow, id string) StageRow {
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	return StageRow{}
}

// A decision raised as a grilling bead blocks only the work that depends on it: the
// dependent research bead waits on a human, the independent one is still the loop's candidate.
func TestStagesEscalationBlocksOnlyTheDependent(t *testing.T) {
	grill := bd.Bead{ID: "g", Kind: contract.KindGrilling, Status: "open", Parent: "ch"}
	dep := bd.Bead{ID: "dep", Kind: contract.KindResearch, Status: "open", Parent: "ch", BlockedBy: []string{"g"}}
	free := bd.Bead{ID: "free", Kind: contract.KindResearch, Status: "open", Parent: "ch"}
	h := newProg(t, policyOn, with(progBase, grill, dep, free)...)
	open, _ := bd.OpenList()
	ready, _ := bd.Ready()
	rows := classifyStages(newProgressionEnv(ProgressionSetting("."), open, nil, false, 0), ready, open, nil, 0, nil)
	_ = h
	if r := stageOf(rows, "dep"); r.Status != StatusAwaitingPrerequisite || r.Cause != "blocked-by-human-decision" || !slices.Equal(r.Holders, []string{"g"}) {
		t.Errorf("dependent = %+v, want awaiting-human-decision held by g", r.Stage)
	}
	if r := stageOf(rows, "free"); r.Status != StatusReadyNotDispatched || r.Cause != "loop-candidate" {
		t.Errorf("independent = %+v, want ready-not-dispatched loop-candidate", r.Stage)
	}
}

// The report keeps the vocabulary's words apart.
func TestStagesVocabulary(t *testing.T) {
	beads := with(progBase,
		bd.Bead{ID: "afk-live", Kind: contract.KindResearch, Status: "in_progress", Parent: "ch"},
		bd.Bead{ID: "afk-dead", Kind: contract.KindResearch, Status: "in_progress", Parent: "ch"},
		bd.Bead{ID: "afk-ready", Kind: contract.KindResearch, Status: "open", Parent: "ch"},
		bd.Bead{ID: "afk-ext", Kind: contract.KindResearch, Status: "open", Parent: "ch", BlockedBy: []string{"lt"}},
		bd.Bead{ID: "lt", Kind: contract.KindLatch, Status: "open", Parent: "ch"},
		bd.Bead{ID: "afk-pre", Kind: contract.KindResearch, Status: "open", Parent: "ch", BlockedBy: []string{"afk-ready"}},
		bd.Bead{ID: "afk-hold", Kind: contract.KindResearch, Status: "open", Parent: "ch", Labels: []string{"paused:manual"}},
		bd.Bead{ID: "hitl-ask", Kind: contract.KindSignal, Status: "in_progress", Priority: 0, Parent: "ini"},
		bd.Bead{ID: "hitl-turn", Kind: contract.KindSignal, Status: "in_progress", Priority: 0, Parent: "ini", Labels: []string{ProgressionLaunchedLabel}},
		bd.Bead{ID: "hitl-run", Kind: contract.KindSignal, Status: "in_progress", Priority: 0, Parent: "ini"},
		bd.Bead{ID: "hitl-gone", Kind: contract.KindSignal, Status: "in_progress", Priority: 0, Parent: "ini"},
		bd.Bead{ID: "hitl-exit", Kind: contract.KindSignal, Status: "in_progress", Priority: 0, Parent: "ini"},
		sig("hitl-off", 0, 0),
	)
	h := newProg(t, "", beads...)
	open, _ := bd.OpenList()
	ready, _ := bd.Ready()
	sessions := map[string]session.Info{
		"hitl-ask":  {State: session.Alive, Waiting: session.WaitAsk},
		"hitl-turn": {State: session.Alive, Waiting: session.WaitTurn},
		"hitl-run":  {State: session.Alive},
		"hitl-exit": {State: session.Exited, RC: 1},
	}
	_ = h
	env := newProgressionEnv(ProgressionSetting("."), open, sessions, false, 1)
	rows := classifyStages(env, ready, open, map[string]bool{"afk-dead": true}, 1, nil)
	want := map[string]StageStatus{
		"afk-live": StatusRunning, "afk-dead": StatusOperationalFailure, "afk-ready": StatusReadyNotDispatched,
		"afk-ext": StatusAwaitingExternalOwner, "afk-pre": StatusAwaitingPrerequisite, "afk-hold": StatusManualHold,
		"hitl-ask": StatusAwaitingHumanDecision, "hitl-turn": StatusAwaitingHumanDecision, "hitl-run": StatusRunning,
		"hitl-gone": StatusOperationalFailure, "hitl-exit": StatusOperationalFailure, "hitl-off": StatusReadyNotDispatched,
	}
	for id, w := range want {
		if r := stageOf(rows, id); r.Status != w {
			t.Errorf("%s = %+v, want %s", id, r.Stage, w)
		}
	}
	if r := stageOf(rows, "hitl-off"); r.Cause != "human-launch-only:policy-off" {
		t.Errorf("a ready Signal with the policy off = %s, want it said to need a human launch", r.Cause)
	}
	if r := stageOf(rows, "hitl-turn"); !strings.Contains(r.Cause, "turn-ended-no-closing-line") {
		t.Errorf("an ended turn with no closing line = %s", r.Cause)
	}
	if r := stageOf(rows, "hitl-turn"); r.Locator != "tmux:hitl-turn" {
		t.Errorf("an awaiting-human-decision session carries its locator, got %q", r.Locator)
	}
	if r := stageOf(rows, "hitl-run"); r.Locator != "" {
		t.Errorf("a working session needs no locator, got %q", r.Locator)
	}
	if lt := stageOf(rows, "lt"); lt.ID != "" {
		t.Error("a Latch is mechanical: it is a holder, not a row")
	}
}

// Evidence stages stay distinct: a launch is dispatch accepted, a later live session is
// work started, an ended turn with no closing line is stalled, and a gone session is
// ended with the bead's outcome.
func TestProgressionEvidenceStages(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	clock := t0
	oNow, oStall := now, stallAfter
	now = func() time.Time { return clock }
	stallAfter = 10 * time.Minute
	t.Cleanup(func() { now, stallAfter = oNow, oStall })
	h.progress()
	if n := countEvents(*h.evs, "progression.started"); n != 0 {
		t.Fatalf("progression.started right at the launch: dispatch accepted is not work started")
	}
	clock = clock.Add(15 * time.Second)
	h.progress()
	if countEvents(*h.evs, "progression.started") != 1 {
		t.Error("a live session on a later tick is work started")
	}
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Waiting: session.WaitTurn}
	h.mu.Unlock()
	h.progress()
	clock = clock.Add(11 * time.Minute)
	h.progress()
	h.progress()
	if n := countEvents(*h.evs, "progression.stalled"); n != 1 {
		t.Errorf("stalled events = %d, want exactly one for a turn that ended with no closing line", n)
	}
	h.mu.Lock()
	delete(h.sessions, "a")
	h.mu.Unlock()
	h.g.Seed(bd.Bead{ID: "a", Kind: contract.KindSignal, Status: "closed"})
	h.progress()
	var ended string
	for _, e := range *h.evs {
		if e.Name == "progression.ended" {
			ended = fmt.Sprint(e.Attrs["outcome"])
		}
	}
	if ended != "closed" {
		t.Errorf("progression.ended outcome = %q, want closed", ended)
	}
}

func TestProgressionSettingLayers(t *testing.T) {
	root := gitRepo(t)
	if p := ProgressionSetting(root); p.Enabled || p.Source != "default" {
		t.Errorf("no config = %+v, want off", p)
	}
	writeConfig(t, root, "[progression]\nenabled = true\n")
	p := ProgressionSetting(root)
	if !p.Enabled || p.MaxPriority != DefaultProgressionMaxPriority || p.MaxWaiting != DefaultProgressionMaxWaiting || !slices.Equal(p.Kinds, DefaultProgressionKinds) || p.Source != "config.toml" {
		t.Errorf("enabled with defaults = %+v", p)
	}
	writeConfig(t, root, "[progression]\nenabled = true\nkinds = [\"survey\"]\nmax_priority = 0\nmax_waiting = 2\ninitiatives = [\"i1\"]\nlabels = [\"a\"]\n")
	p = ProgressionSetting(root)
	if !slices.Equal(p.Kinds, []contract.Kind{contract.KindSurvey}) || p.MaxPriority != 0 || p.MaxWaiting != 2 || !slices.Equal(p.Initiatives, []string{"i1"}) || !slices.Equal(p.Labels, []string{"a"}) {
		t.Errorf("explicit = %+v", p)
	}
	for _, bad := range []string{
		"[progression]\nenabled = true\nkinds = [\"pivot\"]\n", // a kind that asks a human the decision itself
		"[progression]\nenabled = true\nmax_priority = 7\n",
		"[progression]\nenabled = true\nmax_waiting = 0\n",
		"[progression]\nenabled = \"yes\"\n",
	} {
		writeConfig(t, root, bad)
		if p := ProgressionSetting(root); p.Enabled || p.Unusable != "config.toml" {
			t.Errorf("%q = %+v, want off and unusable", bad, p)
		}
	}
	writeConfig(t, root, "[progression]\nenabled = true\n")
	writeLocal(t, root, "[progression]\nenabled = false\n")
	if p := ProgressionSetting(root); p.Enabled || p.Source != "local" {
		t.Errorf("a local layer turns the checked-in policy off as a whole table: %+v", p)
	}
}

// The real crewmates' launch prompts carry the policy brief after their own text, and
// the closing line after the brief, so Auto-exit arms on a session's last turn.
func TestProgressionLaunchesRealSignalAndSurveyPrompts(t *testing.T) {
	survey := bd.Bead{ID: "sv", Kind: contract.KindSurvey, Status: "open", Priority: 0, Parent: "ch", Created: t0.Add(time.Minute)}
	h := newProg(t, policyOn, with(progBase, sig("sg", 0, 0), survey)...)
	h.l.Crew = map[string]contract.Crewmate{"luffy": luffy.Luffy{}, "nami": nami.Nami{}}
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"sg", "sv"}) {
		t.Fatalf("started %v", got)
	}
	for id, stage := range map[string]string{"sg": "triaging a loose Signal", "sv": "charting a course"} {
		p := h.prompts[id]
		s, b, c := strings.Index(p, stage), strings.Index(p, "Policy-launched session"), strings.LastIndex(p, contract.ClosingPhrase)
		if s < 0 || b < s || c < b {
			t.Errorf("%s: stage text %d, brief %d, closing %d in the real prompt", id, s, b, c)
		}
	}
}

// A branch another worktree takes between the pre-check and the start is a wait, as the
// TUI reads it: the claim and the label are released, the bead is not counted failing
// however often it recurs, and it launches once the branch is free.
func TestProgressionBusyBranchRaceAfterPreCheckIsAWaitNotAFailure(t *testing.T) {
	survey := bd.Bead{ID: "sv", Kind: contract.KindSurvey, Status: "open", Priority: 0, Parent: "ch"}
	h := newProg(t, policyOn, with(progBase, survey)...)
	oHolder := branchHolder
	branchHolder = func(bd.Bead) (string, bool) { return "", false } // the pre-check read it free
	t.Cleanup(func() { branchHolder = oHolder })
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-c", "user.email=t@e.com", "-c", "user.name=t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("commit", "-q", "--allow-empty", "-m", "root")
	run("worktree", "add", "-q", "-b", "effort/sv", filepath.Join(t.TempDir(), "held"))
	h.startErr = exec.Command("sh", "-c", "exit 128").Run() // git's "branch is checked out elsewhere"
	for range PauseAfter + 1 {
		h.progress()
	}
	b := h.g.Bead("sv")
	if b.Status != "open" || b.HasLabel(ProgressionLaunchedLabel) || b.HasLabel("paused:failing") {
		t.Errorf("sv = %s %v, want open, unlabelled, not paused failing", b.Status, b.Labels)
	}
	if n := countEvents(*h.evs, "progression.busy"); n != PauseAfter+1 {
		t.Errorf("progression.busy events = %d, want one per attempt", n)
	}
	h.startErr = nil
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"sv"}) {
		t.Errorf("started %v once the branch was free", got)
	}
}

// A Survey is created at P2 under a P0 Chart (amw-0m2.7.1, amw-uuf.12.1 on 2026-12-08). The
// threshold reads the effective priority of the container chain (ADR 0410), so under a P0-only
// policy the Survey launches with its Chart, and one under a P2 Chart does not.
func TestProgressionSurveyUnderP0ChartUsesEffectivePriority(t *testing.T) {
	cfg := "concurrency = 3\n[progression]\nenabled = true\nmax_priority = 0\n"
	p0 := bd.Bead{ID: "sv0", Kind: contract.KindSurvey, Status: "open", Priority: 2, Parent: "ch"}
	p2chart := bd.Bead{ID: "ch2", Kind: contract.KindChart, Status: "open", Container: true, Priority: 2, Parent: "ini"}
	p2 := bd.Bead{ID: "sv2", Kind: contract.KindSurvey, Status: "open", Priority: 2, Parent: "ch2"}
	h := newProg(t, cfg, with(progBase, p0, p2chart, p2)...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"sv0"}) {
		t.Errorf("started %v, want only the Survey under the P0 Chart", got)
	}
	if st, why := lastWait(*h.evs, "sv2"); st != string(StatusReadyNotDispatched) || why != "human-launch-only:priority-P2-over-P0" {
		t.Errorf("sv2 wait = %s/%s", st, why)
	}
}

// Capacity is the shared pool: a policy session that is working holds a slot, one idle
// on a decision holds none and so never blocks another eligible launch (ADR 0471). The
// idle ones are capped apart by max_waiting, and a reached cap is a recorded resource wait.
func TestProgressionWorkingHoldsASlotIdleWaitingDoesNot(t *testing.T) {
	live := func(id string) bd.Bead {
		return sig(id, 0, 0, func(b *bd.Bead) { b.Status = "in_progress"; b.Labels = append(b.Labels, ProgressionLaunchedLabel) })
	}
	idle := session.Info{State: session.Alive, Waiting: session.WaitTurn}
	ask := session.Info{State: session.Alive, Waiting: session.WaitAsk}
	closing := session.Info{State: session.Alive, Waiting: session.WaitTurn, AutoExit: t0}

	// One slot, taken by a session idle on a decision and one with a prompt up: both free it.
	h := newProg(t, "concurrency = 1\n[progression]\nenabled = true\n", with(progBase, live("w1"), live("w2"), sig("new", 0, time.Hour))...)
	h.sessions["w1"], h.sessions["w2"] = idle, ask
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"new"}) {
		t.Fatalf("started %v, want the new Signal on the slot the idle sessions do not hold", got)
	}
	// Now the new one works and holds the slot: nothing more starts, a recorded wait.
	h.g.Seed(sig("next", 0, 2*time.Hour))
	h.progress()
	if got := h.startedIDs(); len(got) != 1 {
		t.Fatalf("started %v, want no second launch while the pool's one slot is working", got)
	}
	if st, why := lastWait(*h.evs, "next"); st != string(StatusResourceWait) || why != "capacity-full" {
		t.Errorf("wait = %s/%s, want a recorded resource wait for capacity-full", st, why)
	}

	// A session that armed Auto-exit is finishing, not idle: it still holds its slot.
	h = newProg(t, "concurrency = 1\n[progression]\nenabled = true\n", with(progBase, live("fin"), sig("new", 0, time.Hour))...)
	h.sessions["fin"] = closing
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Errorf("started %v, want none: a closing session still holds the slot", got)
	}

	// The cap on idle sessions: at the cap nothing launches and the wait is recorded
	// once, not skipped silently; below it, idle sessions never block.
	h = newProg(t, "concurrency = 9\n[progression]\nenabled = true\nmax_waiting = 2\n", with(progBase, live("w1"), live("w2"), sig("new", 0, time.Hour))...)
	h.sessions["w1"], h.sessions["w2"] = idle, idle
	h.progress()
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Fatalf("started %v at the waiting cap", got)
	}
	if st, why := lastWait(*h.evs, "new"); st != string(StatusResourceWait) || why != "waiting-sessions-full" {
		t.Errorf("wait = %s/%s, want a recorded resource wait for waiting-sessions-full", st, why)
	}
	if n := countEvents(*h.evs, "progression.waiting"); n != 1 {
		t.Errorf("progression.waiting events = %d, want one per change of cause, not one per tick", n)
	}
	h = newProg(t, "concurrency = 9\n[progression]\nenabled = true\nmax_waiting = 3\n", with(progBase, live("w1"), live("w2"), sig("new", 0, time.Hour))...)
	h.sessions["w1"], h.sessions["w2"] = idle, idle
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"new"}) {
		t.Errorf("started %v, want the launch under the waiting cap", got)
	}
}

// The AFK dispatch counts the working policy sessions as pool slots too (and never an
// idle one), and reads the session table only when a labelled bead is open.
func TestPolicyWorkingCountsAgainstTheAFKPool(t *testing.T) {
	live := func(id string) bd.Bead {
		return sig(id, 0, 0, func(b *bd.Bead) { b.Status = "in_progress"; b.Labels = append(b.Labels, ProgressionLaunchedLabel) })
	}
	h := newProg(t, policyOn, with(progBase, live("work"), live("idle"), live("gone"), sig("plain", 0, 0))...)
	h.sessions["work"] = session.Info{State: session.Alive}
	h.sessions["idle"] = session.Info{State: session.Alive, Waiting: session.WaitTurn}
	h.sessions["gone"] = session.Info{State: session.Exited}
	h.sessions["plain"] = session.Info{State: session.Alive} // a human's, not the policy's: the AFK dispatch never counted it
	open, _ := bd.OpenList()
	if n := h.l.policyWorking(open); n != 1 {
		t.Errorf("policyWorking = %d, want 1 (the working policy session only)", n)
	}
	reads := 0
	oRead := readSessions
	readSessions = func() (map[string]session.Info, error) { reads++; return oRead() }
	if n := h.l.policyWorking([]bd.Bead{sig("plain", 0, 0)}); n != 0 || reads != 0 {
		t.Errorf("policyWorking with no labelled bead = %d after %d reads, want 0 and no read", n, reads)
	}
}

// A policy session whose turn ends without the closing line is a decision waiting on the
// human: one progression.awaiting_decision per (bead, session, turn) with the locator
// and the message excerpt, none on later ticks of the same turn, a new one when a new
// turn ends. A turn that armed Auto-exit is finishing and records nothing.
func TestProgressionAwaitingDecisionOncePerTurn(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	h.progress()
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 0 {
		t.Fatalf("awaiting_decision at launch: %d", n)
	}
	endTurn := func(at time.Time, msg string) {
		h.mu.Lock()
		h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitTurn, TurnAt: at, TurnMsg: msg}
		h.mu.Unlock()
	}
	endTurn(t0.Add(time.Minute), "Which scope do you want for the chart?")
	for range 6 {
		h.progress()
	}
	var evs []eventlogtest.Event
	for _, e := range *h.evs {
		if e.Name == "progression.awaiting_decision" {
			evs = append(evs, e)
		}
	}
	if len(evs) != 1 {
		t.Fatalf("awaiting_decision events = %d across 6 ticks of one turn, want exactly 1", len(evs))
	}
	e := evs[0]
	if e.Attrs["bead"] != "a" || e.Attrs["session"] != "sess-a" || e.Attrs["locator"] != "tmux:a" || e.Attrs["message"] != "Which scope do you want for the chart?" || e.Attrs["turn"] == "" {
		t.Errorf("event attrs = %v, want bead, session, locator, message and turn", e.Attrs)
	}
	// The human answers, the agent works, a tick sees it working, then a second turn ends.
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a"}
	h.mu.Unlock()
	h.progress()
	endTurn(t0.Add(2*time.Minute), "Second question.")
	h.progress()
	h.progress()
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 2 {
		t.Errorf("events = %d after a second turn ended, want 2", n)
	}
	// A turn that ends between two ticks, never seen working, is still a new turn.
	endTurn(t0.Add(3*time.Minute), "Third question.")
	h.progress()
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 3 {
		t.Errorf("events = %d after a third turn ended between ticks, want 3", n)
	}
	// A turn that armed Auto-exit records nothing.
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitTurn, TurnAt: t0.Add(4 * time.Minute), AutoExit: t0.Add(time.Hour)}
	h.mu.Unlock()
	h.progress()
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 3 {
		t.Errorf("events = %d for a closing turn, want it still 3", n)
	}
}

func TestRoutineChartReviewAndDecision(t *testing.T) {
	review := child(progBase[1], "fr", contract.KindForgeReview, "closed")
	g := child(progBase[1], "g", contract.KindGrilling, "open")
	g.Description = "Source: !123 thread 45"
	g.DiscoveredFrom = []string{"fr"}
	question := child(progBase[1], "question", contract.KindGrilling, "open")
	h := newProg(t, policyOn+"routine=true\n", with(progBase, review, g, question)...)
	open, _ := bd.OpenList()
	sparse := g
	sparse.DiscoveredFrom = nil
	h.l.progress([]bd.Bead{sparse}, open, 0)
	if !slices.Equal(h.startedIDs(), []string{"g"}) || !strings.Contains(h.prompts["g"], "progression:decision") {
		t.Fatal(h.startedIDs(), *h.evs)
	}
	delete(h.sessions, "g")
	h.g.Mutate("g", func(x *bd.Bead) {
		x.Assignee = ""
		x.Status = "open"
		x.Labels = []string{DecisionLabel} // a quota hold returned the launch label
	})
	if why := stillLaunchable(g, ""); why != "already-launched-or-waiting" {
		t.Fatal(why)
	}
	if err := bd.AddComment("g", "ordinary comment"); err != nil {
		t.Fatal(err)
	}
	h.progress()
	if len(h.startedIDs()) != 1 {
		t.Fatal("retried without answer")
	}
	h.g.Mutate("g", func(x *bd.Bead) { x.Notes = "Recorded answer and scope"; x.Labels = nil })
	h.progress()
	if !slices.Equal(h.startedIDs(), []string{"g", "g"}) {
		t.Fatal(h.startedIDs())
	}
}

func TestApprovalFailureAndDecisionHaveDifferentOwners(t *testing.T) {
	env := ProgressionEnv{}
	a := bd.Bead{ID: "approval", Status: "open", Kind: contract.KindApproval}
	for _, c := range []struct {
		labels []string
		status StageStatus
		cause  string
	}{
		{nil, StatusAwaitingHumanDecision, "decision-record-open"},
		{[]string{registry.AutoApproveFailedLabel}, StatusOperationalFailure, registry.AutoApproveFailedLabel},
		{[]string{registry.AutoApproveFailedLabel, DecisionLabel}, StatusAwaitingHumanDecision, "decision-record-open"},
		{[]string{DecisionLabel, "paused:manual"}, StatusManualHold, "paused:manual"},
	} {
		a.Labels = c.labels
		if st, eligible := env.HITLStage(a); eligible || st.Status != c.status || st.Cause != c.cause {
			t.Fatalf("labels %v: got %+v, eligible=%t", a.Labels, st, eligible)
		}
	}
	a.Labels = []string{registry.AutoApproveFailedLabel}
	a.Description = "MR: !7"
	if st, eligible := env.HITLStage(a); eligible || st.Status != StatusAwaitingHumanDecision {
		t.Fatalf("lost human un-draft after fallback: %+v, eligible=%t", st, eligible)
	}
	a.Description = "Commit: abc"
	a.Notes = bd.ApprovalDecisionKey + " abc"
	if st, eligible := env.HITLStage(a); eligible || st.Status != StatusAwaitingHumanDecision {
		t.Fatal("interrupted label write hid the decision")
	}
}

func TestProgressionIdleManualSessions(t *testing.T) {
	h := newProg(t, "concurrency = 1\n[progression]\nenabled = true\nmax_waiting = 1\n", with(progBase, sig("new", 0, 0))...)
	h.sessions["prompt"] = session.Info{State: session.Alive, Waiting: session.WaitAsk}
	h.sessions["turn"] = session.Info{State: session.Alive, Waiting: session.WaitTurn}
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"new"}) {
		t.Fatalf("idle manual sessions took capacity or filled max_waiting: %v", got)
	}
	// A human can resume independently. Count that work on the next tick.
	h.sessions["turn"] = session.Info{State: session.Alive}
	if env := h.env(); env.Free != -1 || env.Waiting != 0 || env.Working != 1 {
		t.Fatalf("after resume: free=%d waiting=%d working=%d", env.Free, env.Waiting, env.Working)
	}
}

func TestRoutineStallOnlyAfterWatchThreshold(t *testing.T) {
	pinClock(t, t0.Add(time.Hour))
	h := newProg(t, policyOn+"routine = true\n", with(progBase, live("a"))...)
	end := session.Info{State: session.Alive, Waiting: session.WaitTurn, TurnAt: t0.Add(59 * time.Minute)}
	h.sessions["a"] = end // Auto-exit disarmed a minute after Stop, process about to exit.
	h.progress()
	end.TurnAt, end.Closing = t0, true
	h.sessions["a"] = end
	h.progress()
	if st := h.env().runningHITL(h.g.Bead("a")); st.Status != StatusRunning || h.env().Working != 1 {
		t.Errorf("closing session not working: %+v", st)
	}
	if len(stalledEvents(*h.evs)) != 0 || countEvents(*h.evs, "progression.awaiting_decision") != 0 {
		t.Fatal("reported a normal exit as a stall or decision")
	}
	pinClock(t, t0.Add(time.Hour+11*time.Minute))
	h.progress()
	h.progress()
	if evs := stalledEvents(*h.evs); len(evs) != 1 || evs[0].Attrs["cause"] != "session-closing" {
		t.Fatal("hung close should still be reported once", evs)
	}
	end.Closing = false // an actual long unmarked stop
	h.sessions["a"] = end
	h.progress()
	h.progress()
	if evs := stalledEvents(*h.evs); len(evs) != 2 || evs[1].Attrs["cause"] != "turn-ended-without-closing-line" {
		t.Fatal("expected one additional stall for the unmarked turn", evs)
	}
	// A decision published just after Stop still needs an immediate notice.
	x := h.g.Bead("a")
	x.Labels = append(x.Labels, DecisionLabel)
	h.g.Seed(x)
	h.progress()
	h.progress()
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 1 {
		t.Fatalf("got %d decision notices, want one", n)
	}
}

func TestErrandDisarmOnlyDefersTheSameTurn(t *testing.T) {
	b := live("errand")
	b.Kind = contract.KindErrand
	h := newProg(t, policyOn+"routine = true\n", b)
	s := session.Info{State: session.Alive, Session: "one", Waiting: session.WaitTurn, TurnAt: t0, AutoExit: t0.Add(time.Minute)}
	check := func(want int) {
		t.Helper()
		h.sessions[b.ID] = s
		h.l.noticeTurns(h.env())
		if got := countEvents(*h.evs, "progression.awaiting_decision"); got != want {
			t.Fatalf("notices: got %d, want %d", got, want)
		}
	}
	check(0)
	s.AutoExit = time.Time{}
	check(0) // exit in progress
	check(1) // still here, human attention needed
	check(1)
	s.TurnAt, s.AutoExit = t0.Add(time.Hour), t0.Add(2*time.Hour)
	check(1)
	s.TurnAt, s.AutoExit = t0.Add(3*time.Hour), time.Time{}
	check(2) // new question, immediate
}

func TestCloseDoesNotInheritAnUnstampedWait(t *testing.T) {
	pinClock(t, t0)
	h := newProg(t, policyOn, with(progBase, live("a"))...)
	s := session.Info{State: session.Alive, Waiting: session.WaitTurn}
	h.sessions["a"] = s
	h.progress()
	pinClock(t, t0.Add(time.Hour))
	s.Closing = true
	h.sessions["a"] = s
	h.progress()
	if evs := stalledEvents(*h.evs); len(evs) != 0 {
		t.Fatal("fresh close inherited previous wait", evs)
	}
}

func TestRoutineUnfinishedTurn(t *testing.T) {
	env := ProgressionEnv{Policy: Progression{Routine: true}, Sessions: map[string]session.Info{"x": {State: session.Alive, Waiting: session.WaitTurn}}}
	x := bd.Bead{ID: "x", Kind: contract.KindSignal}
	if env.runningHITL(x).Status != StatusAwaitingHumanDecision {
		t.Fatal("manual interview hidden")
	}
	x.Labels = []string{ProgressionLaunchedLabel}
	if env.runningHITL(x).Status != StatusOperationalFailure {
		t.Fatal("silent stop reported as decision")
	}
	x.Labels = append(x.Labels, DecisionLabel)
	if env.runningHITL(x).Status != StatusAwaitingHumanDecision {
		t.Fatal("decision hidden")
	}
}

// A manual hold or an Errand's own blockers explain a claim with no session. Nothing
// else does, and neither hides what a session shows.
func TestMissingSessionNamesItsHold(t *testing.T) {
	open := idleMap([]bd.Bead{
		{ID: "i1", Kind: contract.KindInitiative, Status: "open", ExternalRef: "jira-EX-1"},
		{ID: "i2", Kind: contract.KindInitiative, Status: "open", ExternalRef: "jira-EX-2"},
		{ID: "r1", Kind: contract.KindResearch, Status: "open", Parent: "i1"},
		{ID: "r2", Kind: contract.KindResearch, Status: "open", Parent: "i1"},
		{ID: "far", Kind: contract.KindResearch, Status: "open", Parent: "i2"},
		{ID: "unlinked", Kind: contract.KindResearch, Status: "open"},
		{ID: "lt", Kind: contract.KindLatch, Status: "open", Parent: "i1"},
	})
	const launched, manual, failing = ProgressionLaunchedLabel, "paused:manual", "paused:failing"
	exited := session.Info{State: session.Exited, RC: 1}
	prompt := session.Info{State: session.Alive, Waiting: session.WaitAsk}
	for _, c := range []struct {
		name    string
		kind    contract.Kind
		labels  []string
		blocked []string
		session session.Info
		status  StageStatus
		cause   string
		holders []string
	}{
		{name: "held survey", kind: contract.KindSurvey, labels: []string{launched, manual}, status: StatusManualHold, cause: "paused:manual"},
		{name: "lost survey", kind: contract.KindSurvey, labels: []string{launched}, status: StatusOperationalFailure, cause: "claim-without-session"},
		{name: "technical pause", kind: contract.KindSurvey, labels: []string{failing}, status: StatusOperationalFailure, cause: "claim-without-session"},
		{name: "lost survey with a blocker", kind: contract.KindSurvey, blocked: []string{"r1"}, status: StatusOperationalFailure, cause: "claim-without-session"},
		{name: "exited", kind: contract.KindSurvey, labels: []string{manual}, session: exited, status: StatusOperationalFailure, cause: "session-exited-rc-1"},
		{name: "prompt", kind: contract.KindSurvey, labels: []string{manual}, session: prompt, status: StatusAwaitingHumanDecision, cause: "prompt-up"},
		{name: "blocked errand", kind: contract.KindErrand, blocked: []string{"r1", "r2"}, status: StatusAwaitingPrerequisite, cause: "blocked-by-prerequisite", holders: []string{"r1", "r2"}},
		{name: "launched with local blocker", kind: contract.KindErrand, labels: []string{launched}, blocked: []string{"r1"}, status: StatusAwaitingHumanDecision, cause: "claim-at-rest"},
		{name: "held blocked errand", kind: contract.KindErrand, labels: []string{manual}, blocked: []string{"r1"}, status: StatusManualHold, cause: "paused:manual"},
		{name: "paused blocked errand", kind: contract.KindErrand, labels: []string{failing}, blocked: []string{"r1"}, status: StatusOperationalFailure, cause: "claim-at-rest"},
		{name: "unknown holder", kind: contract.KindErrand, blocked: []string{"gone"}, status: StatusOperationalFailure, cause: "claim-at-rest"},
		{name: "launched with distant blocker", kind: contract.KindErrand, labels: []string{launched}, blocked: []string{"far"}, status: StatusAwaitingHumanDecision, cause: "claim-at-rest"},
		{name: "other ticket", kind: contract.KindErrand, blocked: []string{"r1", "far"}, status: StatusOperationalFailure, cause: "claim-at-rest", holders: []string{"r1", "far"}},
		{name: "no ticket", kind: contract.KindErrand, blocked: []string{"unlinked"}, status: StatusOperationalFailure, cause: "claim-at-rest", holders: []string{"unlinked"}},
		{name: "latch", kind: contract.KindErrand, blocked: []string{"lt"}, status: StatusOperationalFailure, cause: "claim-at-rest", holders: []string{"lt"}},
	} {
		x := bd.Bead{ID: "x", Kind: c.kind, Status: "in_progress", Parent: "i1", Labels: c.labels, BlockedBy: c.blocked}
		env := ProgressionEnv{Open: open, Sessions: map[string]session.Info{"x": c.session}}
		if st := env.runningHITL(x); st.Status != c.status || st.Cause != c.cause || !slices.Equal(st.Holders, c.holders) {
			t.Errorf("%s = %+v, want %s %s %v", c.name, st, c.status, c.cause, c.holders)
		}
	}
}

func TestReviewSourceAloneDoesNotAuthorize(t *testing.T) {
	g := child(progBase[1], "g", contract.KindGrilling, "open")
	g.Description = "Source: !123 thread 45"
	g.DiscoveredFrom = []string{"fr"}
	rev := child(progBase[1], "fr", contract.KindForgeReview, "closed")
	env := ProgressionEnv{Policy: Progression{Enabled: true, Routine: true, Kinds: DefaultProgressionKinds}, Open: idleMap(with(progBase, rev, g))}
	if !env.routineGrilling(g) {
		t.Fatal("missing review")
	}
	env.Policy.Routine = false
	if env.routineGrilling(g) {
		t.Fatal("not opted in")
	}
	env.Policy.Routine = true
	rev.Parent = "other"
	env.Open["fr"] = rev
	if env.routineGrilling(g) {
		t.Fatal("wrong parent")
	}
	g.Labels = []string{ProgressionAutoLabel}
	g.Notes = "Recorded decision"
	if !env.routineGrilling(g) {
		t.Fatal("answer did not reach owner")
	}
	env.Open["cc"] = bd.Bead{Kind: contract.KindChartConflict, BlockedBy: []string{"g"}}
	if env.routineGrilling(g) {
		t.Fatal("conflict")
	}
}

func TestSpecDecisionVisibility(t *testing.T) {
	b := bd.Bead{Kind: contract.KindSpec, Labels: []string{"paused:failing"}}
	env := ProgressionEnv{}
	if st, _ := env.holdStage(b); st.Status != StatusOperationalFailure {
		t.Fatal(st)
	}
	b.Labels = append(b.Labels, DecisionLabel)
	if st, _ := env.holdStage(b); st.Status != StatusAwaitingHumanDecision {
		t.Fatal(st)
	}
	b.Labels = append(b.Labels, "paused:manual")
	if st, _ := env.holdStage(b); st.Status != StatusManualHold {
		t.Fatal(st)
	}
}
