package loop

import (
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/dispatch"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/liveness"
	"jayulabs.org/mugicrew/session"
)

// Regression tests of the independent review of ADR 0471: each probe the reviewer ran
// against the first implementation is a test here.

// A key the [progression] table does not know, and an empty initiatives or labels list,
// are mistakes in a grant that narrows or limits: the table is unusable and reads off,
// never the wider default.
func TestProgressionSettingUnknownKeysAndEmptyListsReadOff(t *testing.T) {
	for _, c := range []struct{ name, body string }{
		{"mistyped narrowing keys", "[progression]\nenabled = true\nmax_prioity = 0\ninitiative = [\"amw-only\"]\nlabel = [\"area:corpus\"]\n"},
		{"mistyped limit key", "[progression]\nenabled = true\nmax_waitting = 1\n"},
		{"empty initiatives", "[progression]\nenabled = true\ninitiatives = []\n"},
		{"empty labels", "[progression]\nenabled = true\nlabels = []\n"},
		{"empty label name", "[progression]\nenabled = true\nlabels = [\"\"]\n"},
		{"zero turn limit", "[progression]\nenabled = true\nmax_turn_minutes = 0\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			evs := eventlogtest.Capture(t)
			root := gitRepo(t)
			writeConfig(t, root, c.body)
			p := ProgressionSetting(root)
			if p.Enabled || p.Unusable != "config.toml" {
				t.Errorf("policy = %+v, want off and unusable", p)
			}
			if countEvents(*evs, "config.unusable") == 0 {
				t.Error("no config.unusable warning")
			}
		})
	}
	root := gitRepo(t)
	writeConfig(t, root, "[progression]\nenabled = true\nmax_turn_minutes = 30\ninitiatives = [\"i\"]\nlabels = [\"a\"]\n")
	if p := ProgressionSetting(root); !p.Enabled || p.MaxTurnMin != 30 || p.Unusable != "" {
		t.Errorf("valid table = %+v", p)
	}
	writeConfig(t, root, "[progression]\nenabled = true\n")
	if p := ProgressionSetting(root); p.MaxTurnMin != DefaultProgressionMaxTurnMin {
		t.Errorf("max_turn_minutes default = %d, want %d", p.MaxTurnMin, DefaultProgressionMaxTurnMin)
	}
}

// This table is an authority grant: an unusable layer reads OFF and never falls through
// to the shared table. The operator's off switch with a typo in it still turns it off.
func TestProgressionUnusableLocalLayerReadsOffNotShared(t *testing.T) {
	for _, local := range []string{
		"[progression]\nenabled = false\nmax_waiting = 0\n", // an invalid sibling value
		"[progression]\nenabled = false\nmax_prioity = 0\n", // an unknown key
		"[progression\nenabled = false\n",                   // malformed
	} {
		evs := eventlogtest.Capture(t)
		root := gitRepo(t)
		writeConfig(t, root, "[progression]\nenabled = true\n")
		writeLocal(t, root, local)
		p := ProgressionSetting(root)
		if p.Enabled || p.Source != "local" || p.Unusable != "local" {
			t.Errorf("%q: policy = %+v, want off from the unusable local layer", local, p)
		}
		if countEvents(*evs, "config.unusable") == 0 {
			t.Errorf("%q: no config.unusable warning", local)
		}
	}
}

// A closed ancestor that carries paused:manual still holds its descendants, as the AFK
// path's walk reads it; a closed ancestor without the pause holds nothing.
func TestProgressionClosedPausedAncestorHolds(t *testing.T) {
	for _, c := range []struct {
		name   string
		labels []string
		want   []string
	}{
		{"paused", []string{"paused:manual"}, nil},
		{"control, not paused", nil, []string{"sv"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ini := bd.Bead{ID: "ini", Kind: contract.KindInitiative, Status: "closed", Container: true, Priority: 2, Labels: c.labels}
			ch := bd.Bead{ID: "ch", Kind: contract.KindChart, Status: "open", Container: true, Priority: 0, Parent: "ini"}
			sv := bd.Bead{ID: "sv", Kind: contract.KindSurvey, Status: "open", Priority: 0, Parent: "ch", Created: t0}
			h := newProg(t, policyOn, ini, ch, sv)
			h.progress()
			if got := h.startedIDs(); !slices.Equal(got, c.want) {
				t.Errorf("started %v, want %v", got, c.want)
			}
			if c.want == nil {
				if st, why := lastWait(*h.evs, "sv"); st != string(StatusManualHold) || why != "inherited-pause" {
					t.Errorf("wait = %s/%s, want manual-hold/inherited-pause", st, why)
				}
			}
		})
	}
}

// The tick's read is old by the time the launch claims: a pause, a close or a held
// ancestor that landed in between rolls the claim back (unclaimed, unlabelled), starts
// nothing, records progression.rolled_back with its reason and counts toward no
// failing pause however often it recurs.
func TestProgressionRollsBackWhenTheBeadChangedAfterTheClaim(t *testing.T) {
	for _, c := range []struct {
		name   string
		mutate func(t *testing.T)
		reason string
	}{
		{"bead paused", func(t *testing.T) {
			if err := bd.Pause("a", bd.PausedManual); err != nil {
				t.Fatal(err)
			}
		}, "paused:manual"},
		{"ancestor paused", func(t *testing.T) {
			if err := bd.Pause("ini", bd.PausedManual); err != nil {
				t.Fatal(err)
			}
		}, "held-ancestor:ini"},
		{"bead closed", func(t *testing.T) {
			if err := bd.Close("a", "done elsewhere"); err != nil {
				t.Fatal(err)
			}
		}, "status:closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
			land := func() {}
			take := claimPolicyBead
			claimPolicyBead = func(b bd.Bead) (*liveness.Hold, string, error) {
				hold, token, err := take(b)
				if err == nil {
					land() // the change lands after the claim, before the re-read
				}
				return hold, token, err
			}
			land = func() { c.mutate(t) }
			for range PauseAfter + 1 {
				h.progress()
				land = func() {} // only the first launch meets the change
			}
			if got := h.startedIDs(); len(got) != 0 {
				t.Fatalf("started %v after the bead changed under the claim", got)
			}
			if b := h.g.Bead("a"); b.Status == "in_progress" || b.HasLabel(ProgressionLaunchedLabel) || b.HasLabel("paused:failing") {
				t.Errorf("a = %s %v, want released, unlabelled and not failing", b.Status, b.Labels)
			}
			var reason string
			for _, e := range *h.evs {
				if e.Name == "progression.rolled_back" && e.Attrs["bead"] == "a" {
					reason = e.Attrs["reason"].(string)
				}
			}
			if reason != c.reason {
				t.Errorf("progression.rolled_back reason = %q, want %q", reason, c.reason)
			}
		})
	}
}

func gitIn(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-c", "user.email=t@e.com", "-c", "user.name=t"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// A branch another worktree holds is read before the claim, so the bead is never
// written while it is held: one progression.waiting (resource wait, branch-busy) per
// holder, however many ticks, a new one when the holder changes, and a launch once free.
func TestProgressionBranchBusyIsCheckedBeforeTheClaim(t *testing.T) {
	survey := bd.Bead{ID: "sv", Kind: contract.KindSurvey, Status: "open", Priority: 0, Parent: "ch"}
	h := newProg(t, policyOn, with(progBase, survey)...)
	gitIn(t, "commit", "-q", "--allow-empty", "-m", "root")
	first, second := filepath.Join(t.TempDir(), "held1"), filepath.Join(t.TempDir(), "held2")
	gitIn(t, "worktree", "add", "-q", "-b", "effort/sv", first)
	writes := func() int {
		n := 0
		for _, c := range h.g.Calls() {
			if verb, _, _ := strings.Cut(c, " "); slices.Contains([]string{"Claim", "Unclaim", "AddLabels", "RemoveLabel", "Close", "Create"}, verb) {
				n++
			}
		}
		return n
	}
	branchBusyEvents := func() (n int) {
		for _, e := range *h.evs {
			if e.Name == "progression.waiting" && e.Attrs["cause"] == "branch-busy" {
				n++
			}
		}
		return n
	}
	for range 5 {
		h.progress()
	}
	if got := h.startedIDs(); len(got) != 0 {
		t.Fatalf("started %v on a held branch", got)
	}
	if n := writes(); n != 0 {
		t.Errorf("%d graph writes while the branch was held, want none (calls %v)", n, h.g.Calls())
	}
	if n := branchBusyEvents(); n != 1 {
		t.Errorf("branch-busy waits = %d over 5 ticks, want exactly one", n)
	}
	if b := h.g.Bead("sv"); b.Status != "open" || b.HasLabel(ProgressionLaunchedLabel) || b.HasLabel("paused:failing") {
		t.Errorf("sv = %s %v, want untouched", b.Status, b.Labels)
	}
	gitIn(t, "worktree", "remove", "--force", first)
	gitIn(t, "worktree", "add", "-q", second, "effort/sv") // another holder takes the branch
	h.progress()
	h.progress()
	if n := branchBusyEvents(); n != 2 || writes() != 0 {
		t.Errorf("after the holder changed: %d waits, %d writes, want 2 and 0", n, writes())
	}
	gitIn(t, "worktree", "remove", "--force", second)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"sv"}) {
		t.Errorf("started %v once the branch was free", got)
	}
}

// The labels scope reads the bead or any ancestor, as initiatives does: a Survey spawned
// with no label of its own is in scope under a labelled Chart, and out of it under one that is not.
func TestProgressionLabelScopeReadsAncestors(t *testing.T) {
	cfg := "concurrency = 9\n[progression]\nenabled = true\nlabels = [\"area:corpus\"]\n"
	labelled := bd.Bead{ID: "chl", Kind: contract.KindChart, Status: "open", Container: true, Priority: 0, Parent: "ini", Labels: []string{"area:corpus"}}
	svIn := bd.Bead{ID: "sv-in", Kind: contract.KindSurvey, Status: "open", Priority: 0, Parent: "chl", Labels: []string{"kind:survey", "drafted-by:sg"}}
	svOut := bd.Bead{ID: "sv-out", Kind: contract.KindSurvey, Status: "open", Priority: 0, Parent: "ch", Labels: []string{"kind:survey", "drafted-by:sg"}}
	own := sig("sg", 0, 0, func(b *bd.Bead) { b.Labels = append(b.Labels, "area:corpus") })
	h := newProg(t, cfg, with(progBase, labelled, svIn, svOut, own)...)
	h.progress()
	got := h.startedIDs()
	slices.Sort(got)
	if !slices.Equal(got, []string{"sg", "sv-in"}) {
		t.Errorf("started %v, want the labelled Signal and the Survey under the labelled Chart only", got)
	}
	if st, why := lastWait(*h.evs, "sv-out"); st != string(StatusReadyNotDispatched) || why != "human-launch-only:outside-scope" {
		t.Errorf("sv-out wait = %s/%s, want outside-scope", st, why)
	}
}

// No other HITL kind is ever launched, whatever the priority threshold: a Grilling or a
// Pivot is the question itself and reads awaiting-human-decision in the report.
func TestProgressionOtherHITLKindsNeverLaunch(t *testing.T) {
	var beads []bd.Bead
	for _, k := range []contract.Kind{contract.KindGrilling, contract.KindApproval, contract.KindPivot, contract.KindCheckup, contract.KindRemnant, contract.KindSurgery, contract.KindErrand, contract.KindDiscussion} {
		beads = append(beads, bd.Bead{ID: "x-" + string(k), Kind: k, Status: "open", Priority: 0, Parent: "ch", Created: t0})
	}
	h := newProg(t, "concurrency = 9\n[progression]\nenabled = true\nmax_priority = 4\nmax_waiting = 9\n", with(progBase, append(beads, sig("ctl", 0, 0))...)...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"ctl"}) {
		t.Errorf("started %v, want only the control Signal", got)
	}
	open, _ := bd.OpenList()
	ready, _ := bd.Ready()
	rows := classifyStages(newProgressionEnv(ProgressionSetting("."), open, nil, false, 0), ready, open, nil, 0, nil)
	for _, id := range []string{"x-grilling", "x-pivot"} {
		if r := stageOf(rows, id); r.Status != StatusAwaitingHumanDecision {
			t.Errorf("%s = %+v, want awaiting-human-decision", id, r.Stage)
		}
	}
}

// A Stage report is read-only: it writes no bead and starts no session.
func TestStagesWritesNothing(t *testing.T) {
	survey := bd.Bead{ID: "sv", Kind: contract.KindSurvey, Status: "open", Priority: 0, Parent: "ch", Created: t0}
	h := newProg(t, policyOn, with(progBase, sig("sg", 0, 0), survey, live("work"))...)
	h.sessions["work"] = session.Info{State: session.Alive, Waiting: session.WaitTurn}
	before := len(h.g.Calls())
	if _, err := Stages(false); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.g.Calls()[before:] {
		if verb, _, _ := strings.Cut(c, " "); !slices.Contains([]string{"Ready", "List", "Show", "Edges", "Comments"}, verb) {
			t.Errorf("Stages made a %q call", c)
		}
	}
	if got := h.startedIDs(); len(got) != 0 {
		t.Errorf("Stages started %v", got)
	}
}

// The real dispatch.Claim (the per-bead hold plus the status CAS) is the claim: a hold
// another launch has refuses the policy launch and writes nothing; the hold is free after
// a launch.
func TestProgressionRealClaimHeldLockRefuses(t *testing.T) {
	t.Setenv("BEADS_DIR", t.TempDir())
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	claimPolicyBead = dispatch.ClaimWithToken
	hold, err := liveness.Acquire("a") // a TUI run-now host or an AFK effort holds the bead
	if err != nil {
		t.Fatal(err)
	}
	h.progress()
	if b := h.g.Bead("a"); len(h.startedIDs()) != 0 || b.Status != "open" || b.HasLabel(ProgressionLaunchedLabel) {
		t.Errorf("with the hold taken: started %v, a = %s %v, want nothing", h.startedIDs(), b.Status, b.Labels)
	}
	hold.Release()
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("hold released: started %v", got)
	}
	if h2, err := liveness.Acquire("a"); err != nil {
		t.Errorf("the hold is still taken after the launch: %v", err)
	} else {
		h2.Release()
	}
}

// A loop restart (a fresh Loop, no memory) while the policy session is alive never
// relaunches, nor after the pane is gone with the bead still claimed; a turn still
// waiting is re-announced once.
func TestProgressionRestartDoesNotRelaunch(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	h.progress()
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitTurn, TurnAt: t0, TurnMsg: "q?"}
	h.mu.Unlock()
	h.progress()
	h.l = &Loop{Ctx: fakeCtx{}, Crew: h.l.Crew} // restart
	for range 4 {
		h.progress()
	}
	if got := h.startedIDs(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("starts = %v, want only the first", got)
	}
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 2 {
		t.Errorf("awaiting_decision = %d, want 1 before and 1 re-announced after the restart", n)
	}
	h.mu.Lock()
	delete(h.sessions, "a")
	h.mu.Unlock()
	for range 3 {
		h.progress()
	}
	if got := h.startedIDs(); len(got) != 1 || h.g.Bead("a").Status != "in_progress" {
		t.Errorf("after the pane vanished: starts %v, status %s, want no relaunch of the claimed bead", got, h.g.Bead("a").Status)
	}
}

// A session that never stamped a turn (an older hook, a failed stamp) announces each
// turn once, the next when it has worked in between.
func TestProgressionUnstampedTurnsAnnounceOncePerTurn(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	h.progress()
	set := func(w session.Waiting) {
		h.mu.Lock()
		h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: w}
		h.mu.Unlock()
	}
	for round := 1; round <= 3; round++ {
		set(session.WaitTurn)
		h.progress()
		h.progress()
		set(session.NotWaiting)
		h.progress()
		if n := countEvents(*h.evs, "progression.awaiting_decision"); n != round {
			t.Fatalf("round %d: awaiting_decision = %d, want %d", round, n, round)
		}
	}
}

// A global start failure (no tmux) fails every bead the same way: it is not any bead's
// failure, so it counts toward no bead's three-strike pause, and the tick stops trying.
func TestProgressionNoTmuxCountsTowardNoPause(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0), sig("b", 0, time.Second))...)
	h.startErr = session.ErrNoTmux
	attempts := 0
	oStart := startSession
	startSession = func(b bd.Bead, ac contract.AgentCommand, token string) error {
		attempts++
		return oStart(b, ac, token)
	}
	for range PauseAfter + 2 {
		h.progress()
	}
	for _, id := range []string{"a", "b"} {
		if b := h.g.Bead(id); b.HasLabel("paused:failing") || b.Status != "open" || b.HasLabel(ProgressionLaunchedLabel) {
			t.Errorf("%s = %s %v, want untouched", id, b.Status, b.Labels)
		}
	}
	if attempts != PauseAfter+2 {
		t.Errorf("start attempts = %d over %d ticks, want one per tick: the first no-tmux failure ends the tick's launches", attempts, PauseAfter+2)
	}
	h.startErr = nil
	h.progress()
	if got := h.startedIDs(); len(got) != 2 {
		t.Errorf("started %v once tmux was back, want both", got)
	}
}

// An Admit error is recorded, not swallowed.
func TestProgressionAdmitErrorIsRecorded(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	h.l.Ctx = errCtx{}
	h.g.FailOn("AddLabels", "a", errors.New("write refused")) // the paused:profile write Admit makes
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Errorf("started %v", got)
	}
	var found bool
	for _, e := range *h.evs {
		if e.Name == "progression.admit_failed" && e.Attrs["bead"] == "a" && e.Attrs["mode"] == "hitl" {
			found = true
		}
	}
	if !found {
		t.Error("no progression.admit_failed event with the bead and mode")
	}
}

// errCtx is a Ctx whose Admit-time profile resolution fails.
type errCtx struct{ fakeCtx }

func (errCtx) ForKind(contract.Kind) (contract.Ctx, string, error) {
	return nil, "", io.ErrUnexpectedEOF
}

// --- the shared pool, through the real tick ---------------------------------------

// tickRig runs the real tick() over the policy harness with a recording AFK stub.
func tickRig(t *testing.T, cfg string, beads ...bd.Bead) (*progHarness, func() []string) {
	t.Helper()
	oRun, oOrph, oTrees, oLanded := runEffort, readOrphans, effortTrees, landedBase
	t.Cleanup(func() { runEffort, readOrphans, effortTrees, landedBase = oRun, oOrph, oTrees, oLanded })
	landedBase = func(string) (string, error) { return "", git.ErrNotLanded }
	effortTrees = func() (map[string]string, bool) { return nil, true }
	readOrphans = func([]liveness.Effort, []int) map[string]bool { return nil }
	var mu sync.Mutex
	var ran []string
	runEffort = func(_ contract.Ctx, _ contract.Crewmate, b bd.Bead, _ io.Writer, _ string, _ dispatch.InflightFunc) (dispatch.Outcome, error) {
		mu.Lock()
		ran = append(ran, b.ID)
		mu.Unlock()
		return dispatch.Outcome{}, nil
	}
	h := newProg(t, cfg, beads...)
	return h, func() []string {
		h.l.wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(ran)
	}
}

// tickBase is the Initiative alone: a Chart in the graph would be an AFK candidate of its own.
var tickBase = []bd.Bead{{ID: "ini", Kind: contract.KindInitiative, Status: "open", Container: true, Priority: 2}}

func live(id string) bd.Bead {
	return sig(id, 0, 0, func(b *bd.Bead) { b.Status = "in_progress"; b.Labels = append(b.Labels, ProgressionLaunchedLabel) })
}

func research(id string, prio int, age time.Duration) bd.Bead {
	return bd.Bead{ID: id, Kind: contract.KindResearch, Status: "open", Priority: prio, Parent: "ini", Created: t0.Add(age)}
}

// One shared pool, one order: a P0 Signal is not starved by a P2 build for the single
// slot, a P0 build still beats a P2 Signal, and at the same priority the older goes first.
func TestTickSharesTheOnePoolByUrgency(t *testing.T) {
	for _, c := range []struct {
		name        string
		cfg         string
		beads       []bd.Bead
		sessions    map[string]session.Info
		wantRan     []string
		wantStarted []string
	}{
		{"P0 Signal over a P2 build, pool 1", "concurrency = 1\n[progression]\nenabled = true\n",
			with(tickBase, sig("sg", 0, 0), research("res", 2, 0)), nil, nil, []string{"sg"}},
		{"P0 build over a P2 Signal, pool 1", "concurrency = 1\n[progression]\nenabled = true\nmax_priority = 2\n",
			with(tickBase, sig("sg", 2, 0), research("res", 0, time.Hour)), nil, []string{"res"}, nil},
		{"same priority, the older build first", "concurrency = 1\n[progression]\nenabled = true\n",
			with(tickBase, sig("sg", 0, time.Hour), research("res", 0, 0)), nil, []string{"res"}, nil},
		{"same priority, the older Signal first", "concurrency = 1\n[progression]\nenabled = true\n",
			with(tickBase, sig("sg", 0, 0), research("res", 0, time.Hour)), nil, nil, []string{"sg"}},
		{"pool 2, one working policy session: the free slot goes to the P0 Signal", "concurrency = 2\n[progression]\nenabled = true\n",
			with(tickBase, live("work"), sig("sg", 0, 0), research("res", 2, 0)), map[string]session.Info{"work": {State: session.Alive}}, nil, []string{"sg"}},
		{"pool 2, the working session idle: it frees its slot, both run", "concurrency = 2\n[progression]\nenabled = true\n",
			with(tickBase, live("work"), sig("sg", 0, 0), research("res", 2, 0)), map[string]session.Info{"work": {State: session.Alive, Waiting: session.WaitTurn}}, []string{"res"}, []string{"sg"}},
		{"policy off: the AFK build runs", "concurrency = 1\n",
			with(tickBase, sig("sg", 0, 0), research("res", 2, 0)), nil, []string{"res"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, ran := tickRig(t, c.cfg, c.beads...)
			for k, v := range c.sessions {
				h.sessions[k] = v
			}
			if err := h.l.tick(); err != nil {
				t.Fatal(err)
			}
			if got := ran(); !slices.Equal(got, c.wantRan) {
				t.Errorf("AFK ran %v, want %v", got, c.wantRan)
			}
			if got := h.startedIDs(); !slices.Equal(got, c.wantStarted) {
				t.Errorf("policy started %v, want %v", got, c.wantStarted)
			}
		})
	}
}

// A policy session launched in one tick holds its slot in the next: the AFK dispatch
// counts it with its efforts.
func TestTickPolicySessionHoldsItsSlotAgainstTheNextAFKPick(t *testing.T) {
	h, ran := tickRig(t, "concurrency = 1\n[progression]\nenabled = true\n", with(tickBase, sig("sg", 0, 0))...)
	if err := h.l.tick(); err != nil {
		t.Fatal(err)
	}
	h.g.Seed(research("res", 2, 0))
	if err := h.l.tick(); err != nil {
		t.Fatal(err)
	}
	if got := ran(); len(got) != 0 || !slices.Equal(h.startedIDs(), []string{"sg"}) {
		t.Errorf("AFK ran %v, policy started %v, want the build to wait on the working session", got, h.startedIDs())
	}
	h.mu.Lock()
	h.sessions["sg"] = session.Info{State: session.Alive, Waiting: session.WaitTurn} // its turn ended: the slot frees
	h.mu.Unlock()
	if err := h.l.tick(); err != nil {
		t.Fatal(err)
	}
	if got := ran(); !slices.Equal(got, []string{"res"}) {
		t.Errorf("AFK ran %v once the session idled, want the build", got)
	}
}

func TestMergeByUrgency(t *testing.T) {
	eff := func(b bd.Bead) int { return b.Priority }
	b := func(id string, p int, age time.Duration) bd.Bead {
		return bd.Bead{ID: id, Priority: p, Created: t0.Add(age)}
	}
	got := new(sprintPoll).mergeByUrgency(
		[]bd.Bead{b("a0", 0, 5), b("a2", 2, 0), b("a2b", 2, 1)},
		[]bd.Bead{b("p0", 0, 3), b("p1", 1, 0), b("p2", 2, 0)}, eff)
	var ids []string
	for _, s := range got {
		ids = append(ids, s.b.ID)
	}
	// p0 (P0, age 3) before a0 (P0, age 5); then p1; then P2: a2 ties p2 on priority and age, the AFK pick first.
	if want := []string{"p0", "a0", "p1", "a2", "p2", "a2b"}; !slices.Equal(ids, want) {
		t.Errorf("order = %v, want %v", ids, want)
	}
}

// --- the watchdog and the provider limit ------------------------------------------

// pinClock fixes the loop's clock for a test.
func pinClock(t *testing.T, at time.Time) {
	t.Helper()
	old := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = old })
}

func stalledEvents(evs []eventlogtest.Event) (out []eventlogtest.Event) {
	for _, e := range evs {
		if e.Name == "progression.stalled" {
			out = append(out, e)
		}
	}
	return out
}

// A turn that has not ended for max_turn_minutes while its pane has been quiet is one
// progression.stalled with the locator; the session is not touched. The clocks are tmux's
// (the session's creation, its last output, @turnat), so a restart does not reset them.
func TestProgressionWatchdogStalledTurns(t *testing.T) {
	pinClock(t, t0.Add(10*time.Hour))
	h := newProg(t, policyOn, with(progBase, live("a"))...)
	working := session.Info{State: session.Alive, Session: "sess-a", Created: t0.Add(10*time.Hour - 100*time.Minute), Activity: t0.Add(10*time.Hour - 30*time.Minute)}
	h.sessions["a"] = working
	h.progress()
	h.progress()
	evs := stalledEvents(*h.evs)
	if len(evs) != 1 || evs[0].Attrs["cause"] != "turn-not-ended" || evs[0].Attrs["locator"] != "tmux:a" || evs[0].Attrs["bead"] != "a" {
		t.Fatalf("stalled events = %v, want exactly one turn-not-ended with the locator", evs)
	}
	h.l = &Loop{Ctx: fakeCtx{}, Crew: h.l.Crew} // restart: the clocks are tmux's, not the loop's
	h.progress()
	if n := len(stalledEvents(*h.evs)); n != 2 {
		t.Errorf("stalled events after a restart = %d, want the stall re-derived at once (2 in all)", n)
	}
	if h.sessions["a"] != working || h.g.Bead("a").Status != "in_progress" {
		t.Error("the watchdog touched the session or the bead")
	}
	for _, c := range []struct {
		name string
		info session.Info
		cfg  string
	}{
		{"recent output: not quiet", session.Info{State: session.Alive, Session: "s", Created: working.Created, Activity: t0.Add(10*time.Hour - time.Minute)}, policyOn},
		{"turn younger than the limit", session.Info{State: session.Alive, Session: "s", Created: t0.Add(10*time.Hour - 60*time.Minute), Activity: working.Activity}, policyOn},
		{"limit raised in config", working, "concurrency = 3\n[progression]\nenabled = true\nmax_turn_minutes = 200\n"},
		{"no clock from tmux", session.Info{State: session.Alive, Session: "s"}, policyOn},
		{"closing: auto-exit armed", session.Info{State: session.Alive, Session: "s", Created: working.Created, Activity: working.Activity, AutoExit: t0.Add(11 * time.Hour)}, policyOn},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, c.cfg, with(progBase, live("a"))...)
			h.sessions["a"] = c.info
			h.progress()
			if evs := stalledEvents(*h.evs); len(evs) != 0 {
				t.Errorf("stalled events = %v, want none", evs)
			}
		})
	}
}

// A turn that ended with no closing line stalls ten minutes after @turnat, not after the
// loop first saw it, so a restart does not start the clock over.
func TestProgressionWatchdogEndedTurnClockIsTurnAt(t *testing.T) {
	pinClock(t, t0.Add(time.Hour))
	h := newProg(t, policyOn, with(progBase, live("a"))...)
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitTurn, TurnAt: t0.Add(time.Hour - 11*time.Minute)}
	h.progress()
	evs := stalledEvents(*h.evs)
	if len(evs) != 1 || evs[0].Attrs["cause"] != "turn-ended-without-closing-line" || evs[0].Attrs["locator"] != "tmux:a" {
		t.Fatalf("stalled events = %v, want one on the first tick, with the locator", evs)
	}
	h.progress()
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitTurn, TurnAt: t0.Add(time.Hour - 2*time.Minute)} // a new, young turn
	h.mu.Unlock()
	h.progress()
	if n := len(stalledEvents(*h.evs)); n != 1 {
		t.Errorf("stalled events = %d, want one (a young new turn is not stalled)", n)
	}
}

// limitCtx is a Ctx whose Harness reports a Plan usage limit on the session's record.
type limitCtx struct {
	fakeCtx
	reset time.Time
}

type limitHarness struct {
	fakeHarness
	reset time.Time
}

func (h limitHarness) SessionLimit(string) (contract.Limit, bool) {
	return contract.Limit{ResetsAt: h.reset, Source: "message"}, true
}
func (c limitCtx) Harness() contract.Harness { return limitHarness{reset: c.reset} }

// A policy session whose turn ended on the Plan usage limit is a provider wait, not a
// decision: the dispatch is held until the reset (the AFK mechanism's hold: memory only,
// so a restart forgets it until the next limited effort or session sets it again), the
// bead gets its launch label back, no awaiting_decision is recorded, and the next
// eligible Signal reads a resource wait.
func TestProgressionLimitedSessionHoldsDispatchAndKeepsItsLaunchLabel(t *testing.T) {
	reset := t0.Add(3 * time.Hour)
	pinClock(t, t0)
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0), sig("b", 0, time.Minute))...)
	h.l.Ctx = limitCtx{reset: reset}
	h.progress() // a and b launch
	if got := h.startedIDs(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("started %v", got)
	}
	h.g.Seed(sig("c", 0, 2*time.Minute))
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitTurn, TurnAt: t0}
	h.mu.Unlock()
	h.progress()
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 0 {
		t.Errorf("awaiting_decision = %d for a limited turn, want none", n)
	}
	var lim eventlogtest.Event
	for _, e := range *h.evs {
		if e.Name == "progression.limited" {
			lim = e
		}
	}
	if lim.Attrs["bead"] != "a" || lim.Attrs["locator"] != "tmux:a" || lim.Attrs["source"] != "message" {
		t.Errorf("progression.limited = %v", lim.Attrs)
	}
	if h.g.Bead("a").HasLabel(ProgressionLaunchedLabel) {
		t.Error("a limited session kept the launch label: the limit spent the one automatic launch")
	}
	if !h.l.limitHeld() {
		t.Error("the dispatch hold was not set")
	}
	if st, why := lastWait(*h.evs, "c"); st != string(StatusResourceWait) || why != "provider-limit" {
		t.Errorf("c wait = %s/%s, want a provider-limit resource wait", st, why)
	}
	if got := h.startedIDs(); len(got) != 2 {
		t.Errorf("started %v while limited", got)
	}
}
