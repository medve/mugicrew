package loop

import (
	"slices"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/session"
)

// ADR 0478: a lapsed background_grace is working until max_turn_minutes after the turn's end,
// then a human wait again. A real human wait is never working.

var bgEnd = t0.Add(10 * time.Hour) // the pinned clock of these tests

// bgInfo is a lapsed session whose turn ended age ago, with @turnat (turnAt) or only the lapse time.
func bgInfo(age time.Duration, turnAt bool) session.Info {
	s := session.Info{State: session.Alive, Session: "s", Waiting: session.WaitTurn, Background: true}
	if turnAt {
		s.TurnAt = bgEnd.Add(-age)
	} else {
		s.BackgroundAt = bgEnd.Add(-age + time.Minute)
	}
	return s
}

func policyBead(id string, extra ...string) bd.Bead {
	return sig(id, 0, 0, func(b *bd.Bead) {
		b.Status = "in_progress"
		b.Labels = append(b.Labels, ProgressionLaunchedLabel)
		b.Labels = append(b.Labels, extra...)
	})
}

func TestBackgroundWaitCountsAsWorkingNotWaiting(t *testing.T) {
	pinClock(t, bgEnd)
	limit := backgroundLimit(0)
	human := sig("x", 0, 0, func(b *bd.Bead) { b.Status = "in_progress" }) // a human's own session
	cases := []struct {
		name                 string
		s                    session.Info
		b                    bd.Bead
		work, waiting, other int
	}{
		{"lapsed on background work", bgInfo(5*time.Minute, true), policyBead("x"), 1, 0, 0},
		{"lapse time only, no @turnat", bgInfo(5*time.Minute, false), policyBead("x"), 1, 0, 0},
		{"past the limit: a human wait again", bgInfo(91*time.Minute, true), policyBead("x"), 0, 1, 0},
		{"past the limit, lapse time only", bgInfo(91*time.Minute, false), policyBead("x"), 0, 1, 0},
		{"no clock at all: a human wait", session.Info{State: session.Alive, Waiting: session.WaitTurn, Background: true}, policyBead("x"), 0, 1, 0},
		{"control: a turn nobody is working on", session.Info{State: session.Alive, Waiting: session.WaitTurn}, policyBead("x"), 0, 1, 0},
		{"a prompt up stays a human wait", session.Info{State: session.Alive, Waiting: session.WaitAsk, Background: true}, policyBead("x"), 0, 1, 0},
		{"a decision label stays a human wait", bgInfo(5*time.Minute, true), policyBead("x", DecisionLabel), 0, 1, 0},
		{"human-launched, lapsed: holds a slot", bgInfo(5*time.Minute, true), human, 0, 0, 1},
		{"human-launched, past the limit: holds none", bgInfo(91*time.Minute, true), human, 0, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			open := map[string]bd.Bead{"x": c.b}
			work, waiting, other := policySplit(open, map[string]session.Info{"x": c.s}, limit)
			if work != c.work || waiting != c.waiting || other != c.other {
				t.Errorf("working/waiting/other = %d/%d/%d, want %d/%d/%d", work, waiting, other, c.work, c.waiting, c.other)
			}
		})
	}
}

func TestBackgroundLimitDefaultsWhenBelowOne(t *testing.T) {
	for _, m := range []int{0, -5} {
		if got := backgroundLimit(m); got != time.Duration(DefaultProgressionMaxTurnMin)*time.Minute {
			t.Errorf("backgroundLimit(%d) = %v, want the default", m, got)
		}
	}
	if got := backgroundLimit(10); got != 10*time.Minute {
		t.Errorf("backgroundLimit(10) = %v", got)
	}
}

// Three lapsed sessions do not fill max_waiting = 3 (the live failure) and hold pool slots; past
// the limit they are human waits again and fill it.
func TestBackgroundWaitDoesNotFillMaxWaiting(t *testing.T) {
	pinClock(t, bgEnd)
	cfg := "concurrency = 4\n[progression]\nenabled = true\nmax_waiting = 3\n"
	for _, c := range []struct {
		name    string
		info    session.Info
		started []string
		wait    string
	}{
		{"lapsed background work", bgInfo(5*time.Minute, true), []string{"new"}, ""},
		{"past the limit", bgInfo(91*time.Minute, true), nil, "waiting-sessions-full"},
		{"control: real human waits", session.Info{State: session.Alive, Waiting: session.WaitTurn}, nil, "waiting-sessions-full"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, cfg, with(progBase, policyBead("w1"), policyBead("w2"), policyBead("w3"), sig("new", 0, time.Hour))...)
			h.sessions["w1"], h.sessions["w2"], h.sessions["w3"] = c.info, c.info, c.info
			h.progress()
			if got := h.startedIDs(); !slices.Equal(got, c.started) {
				t.Errorf("started %v, want %v", got, c.started)
			}
			if c.wait != "" {
				if _, why := lastWait(*h.evs, "new"); why != c.wait {
					t.Errorf("wait = %s, want %s", why, c.wait)
				}
			}
		})
	}
	// The lapsed sessions hold their slots: with a pool of 3, nothing launches; past the limit they free them.
	for _, c := range []struct {
		age     time.Duration
		started []string
	}{{5 * time.Minute, nil}, {91 * time.Minute, []string{"new"}}} {
		h := newProg(t, "concurrency = 3\n[progression]\nenabled = true\nmax_waiting = 4\n", with(progBase, policyBead("w1"), policyBead("w2"), policyBead("w3"), sig("new", 0, time.Hour))...)
		h.sessions["w1"], h.sessions["w2"], h.sessions["w3"] = bgInfo(c.age, true), bgInfo(c.age, true), bgInfo(c.age, true)
		h.progress()
		if got := h.startedIDs(); !slices.Equal(got, c.started) {
			t.Errorf("age %v: started %v, want %v", c.age, got, c.started)
		}
	}
}

// A human-launched session with the mark holds a slot for policy launches until the limit.
func TestBackgroundWaitHumanSessionHoldsSlotUntilLimit(t *testing.T) {
	pinClock(t, bgEnd)
	for _, c := range []struct {
		age     time.Duration
		started []string
	}{{5 * time.Minute, nil}, {91 * time.Minute, []string{"new"}}} {
		h := newProg(t, "concurrency = 1\n[progression]\nenabled = true\n", with(progBase,
			sig("plain", 0, 0, func(b *bd.Bead) { b.Status = "in_progress" }), sig("new", 0, time.Hour))...)
		h.sessions["plain"] = bgInfo(c.age, true)
		h.progress()
		if got := h.startedIDs(); !slices.Equal(got, c.started) {
			t.Errorf("age %v: started %v, want %v", c.age, got, c.started)
		}
	}
}

func TestBackgroundWaitStageCause(t *testing.T) {
	pinClock(t, bgEnd)
	for _, c := range []struct {
		name   string
		info   session.Info
		labels []string
		status StageStatus
		cause  string
	}{
		{"lapsed on background work", bgInfo(5*time.Minute, true), nil, StatusRunning, "background-work-pending:autolaunched"},
		{"past the limit: back to the human wait", bgInfo(91*time.Minute, true), nil, StatusOperationalFailure, "turn-ended-no-closing-line:autolaunched"},
		{"control: real human wait", session.Info{State: session.Alive, Waiting: session.WaitTurn}, nil, StatusOperationalFailure, "turn-ended-no-closing-line:autolaunched"},
		{"decision label", bgInfo(5*time.Minute, true), []string{DecisionLabel}, StatusAwaitingHumanDecision, "turn-ended-no-closing-line:autolaunched"},
		{"prompt up", session.Info{State: session.Alive, Waiting: session.WaitAsk, Background: true}, nil, StatusAwaitingHumanDecision, "prompt-up:autolaunched"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// max_turn_minutes unset (0) falls back to the default limit.
			env := ProgressionEnv{Policy: Progression{Routine: true}, Sessions: map[string]session.Info{"x": c.info}}
			if st := env.runningHITL(policyBead("x", c.labels...)); st.Status != c.status || st.Cause != c.cause {
				t.Errorf("stage = %s/%s, want %s/%s", st.Status, st.Cause, c.status, c.cause)
			}
		})
	}
}

// noticeTurns: a lapsed session is no awaiting_decision, even in a non-routine workspace; a real
// turn is, and so is the same session once the limit has passed.
func TestBackgroundWaitRecordsNoAwaitingDecision(t *testing.T) {
	pinClock(t, bgEnd)
	for _, c := range []struct {
		name string
		info session.Info
		want int
	}{
		{"lapsed", bgInfo(5*time.Minute, true), 0},
		{"control: a real turn", session.Info{State: session.Alive, Session: "s", Waiting: session.WaitTurn, TurnAt: bgEnd.Add(-time.Minute)}, 1},
		{"past the limit", bgInfo(91*time.Minute, true), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, policyOn, with(progBase, policyBead("a"))...) // policyOn is not routine
			h.sessions["a"] = c.info
			for range 3 {
				h.progress()
			}
			if n := countEvents(*h.evs, "progression.awaiting_decision"); n != c.want {
				t.Errorf("awaiting_decision = %d, want %d", n, c.want)
			}
		})
	}
}

// One background-work-too-long report, after max_turn_minutes from the turn's end (or from the
// lapse when @turnat is missing), and never the turn-ended report for the same lapse.
func TestBackgroundWaitStallReport(t *testing.T) {
	pinClock(t, bgEnd)
	for _, c := range []struct {
		name  string
		info  session.Info
		cause string // "" = no event
		cfg   string
	}{
		{"past the limit", bgInfo(91*time.Minute, true), "background-work-too-long", policyOn},
		{"past the limit, no @turnat", bgInfo(91*time.Minute, false), "background-work-too-long", policyOn},
		{"within the limit: no false alarm", bgInfo(30*time.Minute, true), "", policyOn},
		{"limit raised in config", bgInfo(91*time.Minute, true), "", "concurrency = 3\n[progression]\nenabled = true\nmax_turn_minutes = 200\n"},
		{"control: a human wait at 30 minutes", session.Info{State: session.Alive, Session: "s", Waiting: session.WaitTurn, TurnAt: bgEnd.Add(-30 * time.Minute)}, "turn-ended-without-closing-line", policyOn},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, c.cfg, with(progBase, policyBead("a"))...)
			h.sessions["a"] = c.info
			for range 3 { // the report is once, whatever the ticks
				h.progress()
			}
			evs := stalledEvents(*h.evs)
			if c.cause == "" {
				if len(evs) != 0 {
					t.Fatalf("stalled events = %v, want none", evs)
				}
				return
			}
			if len(evs) != 1 || evs[0].Attrs["cause"] != c.cause {
				t.Fatalf("stalled events = %v, want exactly one %s", evs, c.cause)
			}
		})
	}
}

// PolicyWorking reads max_turn_minutes from the root it is given, not from the cwd (the TUI can
// start in a subdirectory): a 30-minute limit in that root ends a 40-minute-old background wait.
func TestPolicyWorkingReadsTheLimitFromTheGivenRoot(t *testing.T) {
	pinClock(t, bgEnd)
	root := gitRepo(t)
	writeConfig(t, root, "[progression]\nenabled = true\nmax_turn_minutes = 30\ninitiatives = [\"i\"]\nlabels = [\"a\"]\n")
	t.Chdir(t.TempDir()) // not the root
	b := policyBead("x")
	s := map[string]session.Info{"x": bgInfo(40*time.Minute, true)}
	if got := PolicyWorking(root, []bd.Bead{b}, s); got != 0 {
		t.Errorf("PolicyWorking = %d, want 0: past the root's 30-minute limit", got)
	}
	s["x"] = bgInfo(20*time.Minute, true)
	if got := PolicyWorking(root, []bd.Bead{b}, s); got != 1 {
		t.Errorf("PolicyWorking = %d, want 1: within the limit", got)
	}
}
