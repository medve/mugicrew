package loop

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/liveness"
	"jayulabs.org/mugicrew/sanji"
)

func TestRoutinePrototypeUsesSharedPolicyAndNativeHandoff(t *testing.T) {
	p := child(progBase[1], "proof", contract.KindPrototype, "open")
	p.Priority, p.Created = 3, t0
	p.DiscoveredFrom = []string{"survey"}
	p.Notes = "Earlier check is applicable only to the desktop case."
	survey := child(progBase[1], "survey", contract.KindSurvey, "closed")
	decision := child(progBase[1], "decision", contract.KindPrototype, "open")
	decision.Labels = append(decision.Labels, DecisionLabel)
	conflict := child(progBase[1], "conflict", contract.KindChartConflict, "open")
	conflict.BlockedBy = []string{decision.ID}
	for _, tc := range []struct {
		name, config, want string
	}{
		{"requires routine", policyOn, "signal"},
		{"requires Survey", policyOn + "routine=true\nkinds=['signal']\n", "signal"},
		{"inherits Chart priority", policyOn + "routine=true\n", p.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := strings.Replace(tc.config, "concurrency = 3", "concurrency = 1", 1)
			h := newProg(t, cfg, with(progBase, p, survey, decision, conflict, sig("signal", 1, time.Second))...)
			h.l.Crew["sanji"] = sanji.Sanji{}
			h.progress()
			if !slices.Equal(h.startedIDs(), []string{tc.want}) {
				t.Fatalf("started %v, want [%s]", h.startedIDs(), tc.want)
			}
			if tc.want != p.ID {
				return
			}
			prompt := h.prompts[p.ID]
			if !strings.Contains(prompt, "bd comments survey --json") || !strings.Contains(prompt, "--add-label progression:decision --append-notes") ||
				!strings.HasSuffix(prompt, contract.ClosingLine()) {
				t.Fatal("launch omitted the handoff, decision record or clean exit")
			}
			// The native wrapper has returned an unresolved turn to an open bead.
			delete(h.sessions, p.ID)
			if err := bd.Unclaim(p.ID); err != nil {
				t.Fatal(err)
			}
			h.progress()
			if !slices.Equal(h.startedIDs(), []string{p.ID, "signal"}) {
				t.Fatal("the completed launch was duplicated or kept the shared slot", h.startedIDs())
			}
			if h.g.Bead(p.ID).Notes != p.Notes || !h.g.Bead(decision.ID).HasLabel(DecisionLabel) {
				t.Fatal("the launcher changed records it only needed to read")
			}
		})
	}
}

func TestPrototypeFreshLaunchRefusesChangedInputs(t *testing.T) {
	proof := child(progBase[1], "proof", contract.KindPrototype, "open")
	checkpoint := child(progBase[0], "cp", contract.KindCheckpoint, "open")
	chart := progBase[1]
	chart.Parent = checkpoint.ID
	other := chart
	other.ID = "other-chart"
	blocker := child(progBase[0], "hold", contract.KindErrand, "open")
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *progHarness)
	}{
		{"different kind", func(_ *testing.T, h *progHarness) {
			h.g.Mutate(proof.ID, func(b *bd.Bead) { b.Kind = contract.KindResearch })
		}},
		{"different Chart", func(_ *testing.T, h *progHarness) {
			h.g.Mutate(proof.ID, func(b *bd.Bead) { b.Parent = other.ID })
		}},
		{"closed Chart", func(_ *testing.T, h *progHarness) {
			h.g.Mutate(chart.ID, func(b *bd.Bead) { b.Status = "closed" })
		}},
		{"manual hold", func(t *testing.T, _ *progHarness) {
			if err := bd.Pause(checkpoint.ID, bd.PausedManual); err != nil {
				t.Fatal(err)
			}
		}},
		{"policy switched off", func(t *testing.T, _ *progHarness) { writeConfig(t, ".", "[progression]\nenabled=false\n") }},
		{"late Prototype blocker", func(t *testing.T, h *progHarness) {
			if err := h.g.AddEdge(proof.ID, blocker.ID, "blocks"); err != nil {
				t.Fatal(err)
			}
		}},
		{"late Chart blocker", func(t *testing.T, h *progHarness) {
			if err := h.g.AddEdge(chart.ID, blocker.ID, "blocks"); err != nil {
				t.Fatal(err)
			}
		}},
		{"late Checkpoint blocker", func(t *testing.T, h *progHarness) {
			if err := h.g.AddEdge(checkpoint.ID, blocker.ID, "blocks"); err != nil {
				t.Fatal(err)
			}
		}},
		{"late Chart conflict", func(t *testing.T, h *progHarness) {
			cc := child(chart, "conflict", contract.KindChartConflict, "open")
			h.g.Seed(cc)
			if err := h.g.AddEdge(cc.ID, proof.ID, "blocks"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newProg(t, policyOn+"routine=true\n", progBase[0], checkpoint, chart, other, proof, blocker)
			h.l.Crew["sanji"] = fakeCrew{}
			take := claimPolicyBead
			claimPolicyBead = func(b bd.Bead) (*liveness.Hold, string, error) {
				hold, token, err := take(b)
				if err == nil {
					tc.change(t, h)
				}
				return hold, token, err
			}
			h.progress()
			got := h.g.Bead(proof.ID)
			if len(h.startedIDs()) != 0 || got.Status != "open" || got.HasLabel(ProgressionLaunchedLabel) || bd.Paused(got) {
				t.Fatalf("started=%v, status=%s, labels=%v", h.startedIDs(), got.Status, got.Labels)
			}
		})
	}
}

func TestPrototypeLaunchPreservesReplacementClaimAndLabels(t *testing.T) {
	for _, duringStart := range []bool{false, true} {
		name := "before preflight"
		if duringStart {
			name = "during failed start"
		}
		t.Run(name, func(t *testing.T) {
			p := child(progBase[1], "proof", contract.KindPrototype, "open")
			h := newProg(t, policyOn+"routine=true\n", with(progBase, p)...)
			h.l.Crew["sanji"] = fakeCrew{}
			var replacement string
			replace := func() {
				if err := bd.Unclaim(p.ID); err != nil {
					t.Fatal(err)
				}
				var err error
				replacement, err = bd.ClaimWithToken(p.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			if duringStart {
				startSession = func(bd.Bead, contract.AgentCommand, string) error {
					replace()
					return errors.New("startup failed")
				}
			} else {
				take := claimPolicyBead
				claimPolicyBead = func(b bd.Bead) (*liveness.Hold, string, error) {
					hold, token, err := take(b)
					if err == nil {
						replace()
					}
					return hold, token, err
				}
			}
			h.progress()
			got := h.g.Bead(p.ID)
			if len(h.startedIDs()) != 0 || replacement == "" || got.Status != "in_progress" ||
				bd.ClaimTokenOf(got) != replacement || got.HasLabel(ProgressionLaunchedLabel) != duringStart || bd.Paused(got) {
				t.Fatalf("replacement launch changed: %+v, started %v", got, h.startedIDs())
			}
		})
	}
}
