package loop

import (
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/session"
)

func TestProgressionCodexAutoExitHonorsHoldsAndDelay(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		config                                  string
		age                                     time.Duration
		manual, resumed, held, ancestor, racing bool
		closed                                  bool
		wantProbe, wantExit                     bool
	}{
		{name: "completed detached Survey", wantProbe: true, wantExit: true},
		{name: "completed Errand outside open set", closed: true, wantProbe: true, wantExit: true},
		{name: "closed manual Errand", closed: true, manual: true, wantProbe: true},
		{name: "delay has not elapsed", age: time.Second},
		{name: "auto exit disabled", config: "auto_exit = \"0s\"\n"},
		{name: "manual session", manual: true},
		{name: "resumed session", resumed: true},
		{name: "manual hold", held: true},
		{name: "inherited manual hold", ancestor: true, wantProbe: true},
		{name: "hold arrives after reading open beads", racing: true, wantProbe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bead := bd.Bead{ID: "sv", Kind: contract.KindSurvey, Status: "in_progress", Parent: "chart"}
			if !tc.manual {
				bead.Labels = append(bead.Labels, ProgressionLaunchedLabel)
			}
			if tc.held {
				bead.Labels = append(bead.Labels, "paused:manual")
			}
			chart := bd.Bead{ID: "chart", Kind: contract.KindChart, Status: "open"}
			if tc.ancestor {
				chart.Status = "closed"
				chart.Labels = []string{"paused:manual"}
			}
			open := []bd.Bead{bead}
			if tc.closed {
				bead.Status = "closed"
				bead.Kind = contract.KindErrand
				open = nil
			}
			h := newProg(t, tc.config+"[progression]\nenabled = true\n", bead, chart)
			age := tc.age
			if age == 0 {
				age = 2 * time.Minute
			}
			h.sessions[bead.ID] = session.Info{State: session.Alive, Activity: now().Add(-age), Resumed: tc.resumed}
			original := tryCodexExit
			t.Cleanup(func() { tryCodexExit = original })
			probed, exited := false, false
			tryCodexExit = func(id string, _ time.Time, permit func() bool) bool {
				probed = true
				if tc.racing {
					if err := bd.Pause(id, bd.PausedManual); err != nil {
						t.Fatal(err)
					}
				}
				exited = permit()
				return exited
			}
			h.l.policyPlan(nil, open, 0)
			if probed != tc.wantProbe || exited != tc.wantExit {
				t.Errorf("(probed, exited) = (%t, %t), want (%t, %t)", probed, exited, tc.wantProbe, tc.wantExit)
			}
		})
	}
}
