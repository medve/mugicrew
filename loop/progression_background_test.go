package loop

import (
	"slices"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/session"
)

// ADR 0478: a lapsed background_grace is working, a real human wait is not.
func TestBackgroundWaitCountsAsWorkingNotWaiting(t *testing.T) {
	policy := func(id string, extra ...string) bd.Bead {
		return sig(id, 0, 0, func(b *bd.Bead) {
			b.Status = "in_progress"
			b.Labels = append(b.Labels, ProgressionLaunchedLabel)
			b.Labels = append(b.Labels, extra...)
		})
	}
	bg := session.Info{State: session.Alive, Waiting: session.WaitTurn, Background: true}
	cases := []struct {
		name          string
		s             session.Info
		b             bd.Bead
		work, waiting int
	}{
		{"lapsed on background work", bg, policy("x"), 1, 0},
		{"control: a turn nobody is working on", session.Info{State: session.Alive, Waiting: session.WaitTurn}, policy("x"), 0, 1},
		{"a prompt up stays a human wait", session.Info{State: session.Alive, Waiting: session.WaitAsk, Background: true}, policy("x"), 0, 1},
		{"a decision label stays a human wait", bg, policy("x", DecisionLabel), 0, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			open := map[string]bd.Bead{"x": c.b}
			work, waiting, other := policySplit(open, map[string]session.Info{"x": c.s})
			if work != c.work || waiting != c.waiting || other != 0 {
				t.Errorf("working/waiting/other = %d/%d/%d, want %d/%d/0", work, waiting, other, c.work, c.waiting)
			}
			if got := PolicyWorking([]bd.Bead{c.b}, map[string]session.Info{"x": c.s}); got != c.work {
				t.Errorf("PolicyWorking = %d, want %d", got, c.work)
			}
		})
	}
}

// Three lapsed sessions do not fill max_waiting = 3 (the live failure), and they hold pool slots.
func TestBackgroundWaitDoesNotFillMaxWaiting(t *testing.T) {
	live := func(id string) bd.Bead {
		return sig(id, 0, 0, func(b *bd.Bead) { b.Status = "in_progress"; b.Labels = append(b.Labels, ProgressionLaunchedLabel) })
	}
	cfg := "concurrency = 4\n[progression]\nenabled = true\nmax_waiting = 3\n"
	for _, c := range []struct {
		name    string
		info    session.Info
		started []string
	}{
		{"lapsed background work", session.Info{State: session.Alive, Waiting: session.WaitTurn, Background: true}, []string{"new"}},
		{"control: real human waits", session.Info{State: session.Alive, Waiting: session.WaitTurn}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, cfg, with(progBase, live("w1"), live("w2"), live("w3"), sig("new", 0, time.Hour))...)
			h.sessions["w1"], h.sessions["w2"], h.sessions["w3"] = c.info, c.info, c.info
			h.progress()
			if got := h.startedIDs(); !slices.Equal(got, c.started) {
				t.Errorf("started %v, want %v", got, c.started)
			}
			if c.started == nil {
				if _, why := lastWait(*h.evs, "new"); why != "waiting-sessions-full" {
					t.Errorf("control wait = %s, want waiting-sessions-full", why)
				}
			}
		})
	}
	// The lapsed sessions hold their slots: with a pool of 3, nothing launches.
	h := newProg(t, "concurrency = 3\n[progression]\nenabled = true\nmax_waiting = 3\n", with(progBase, live("w1"), live("w2"), live("w3"), sig("new", 0, time.Hour))...)
	bg := session.Info{State: session.Alive, Waiting: session.WaitTurn, Background: true}
	h.sessions["w1"], h.sessions["w2"], h.sessions["w3"] = bg, bg, bg
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Errorf("started %v, want none: lapsed sessions hold pool slots", got)
	}
	if _, why := lastWait(*h.evs, "new"); why != "capacity-full" {
		t.Errorf("wait = %s, want capacity-full", why)
	}
}

func TestBackgroundWaitStageCause(t *testing.T) {
	for _, c := range []struct {
		name   string
		info   session.Info
		labels []string
		status StageStatus
		cause  string
	}{
		{"lapsed on background work", session.Info{State: session.Alive, Waiting: session.WaitTurn, Background: true}, nil, StatusRunning, "background-work-pending:autolaunched"},
		{"control: real human wait", session.Info{State: session.Alive, Waiting: session.WaitTurn}, nil, StatusOperationalFailure, "turn-ended-no-closing-line:autolaunched"},
		{"decision label", session.Info{State: session.Alive, Waiting: session.WaitTurn, Background: true}, []string{DecisionLabel}, StatusAwaitingHumanDecision, "turn-ended-no-closing-line:autolaunched"},
		{"prompt up", session.Info{State: session.Alive, Waiting: session.WaitAsk, Background: true}, nil, StatusAwaitingHumanDecision, "prompt-up:autolaunched"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := sig("x", 0, 0, func(b *bd.Bead) {
				b.Status = "in_progress"
				b.Labels = append(b.Labels, ProgressionLaunchedLabel)
				b.Labels = append(b.Labels, c.labels...)
			})
			env := ProgressionEnv{Policy: Progression{Routine: true}, Sessions: map[string]session.Info{"x": c.info}}
			if st := env.runningHITL(b); st.Status != c.status || st.Cause != c.cause {
				t.Errorf("stage = %s/%s, want %s/%s", st.Status, st.Cause, c.status, c.cause)
			}
		})
	}
}

// A lapsed session is stalled only past max_turn_minutes (default 90) from the turn's end,
// with its own cause; a real human wait stalls at the ten-minute limit as before.
func TestBackgroundWaitStallLimit(t *testing.T) {
	end := t0.Add(10 * time.Hour)
	pinClock(t, end)
	for _, c := range []struct {
		name  string
		bg    bool
		age   time.Duration
		cause string // "" = no event
		cfg   string
	}{
		{"past the limit", true, 91 * time.Minute, "background-work-too-long", policyOn},
		{"within the limit: no false alarm", true, 30 * time.Minute, "", policyOn},
		{"limit raised in config", true, 91 * time.Minute, "", "concurrency = 3\n[progression]\nenabled = true\nmax_turn_minutes = 200\n"},
		{"control: a human wait at 30 minutes", false, 30 * time.Minute, "turn-ended-without-closing-line", policyOn},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, c.cfg, with(progBase, live("a"))...)
			h.sessions["a"] = session.Info{State: session.Alive, Session: "s", Waiting: session.WaitTurn, Background: c.bg, TurnAt: end.Add(-c.age)}
			h.progress()
			evs := stalledEvents(*h.evs)
			if c.cause == "" {
				if len(evs) != 0 {
					t.Fatalf("stalled events = %v, want none", evs)
				}
				return
			}
			if len(evs) != 1 || evs[0].Attrs["cause"] != c.cause {
				t.Fatalf("stalled events = %v, want one %s", evs, c.cause)
			}
		})
	}
}
