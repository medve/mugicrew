package luffy

import (
	"errors"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/registry"
)

func TestApprovalDecisionBeforePublication(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		auto         bool
	}{
		{"sibling", "!5791 uses a permitted base. May this owner publish the sibling's pending search changes?", true},
		{"limit", "!5794 adds 22 cases. Does the owner amend the Spec's exact limit of 20?", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Even an earlier valid packet and an already open MR must not exercise reapproval.
			r := &afkRun{body: afkPacket(afkPin, ""), out: "Decision required: " + tc.reason}
			stubAFK(t, r)
			swap(t, &git.LandStrategyName, func() (string, error) { return git.LandStrategyGitlab, nil })
			swap(t, &ReadAutoApprove, func() AutoApprove { return AutoApprove{On: tc.auto, Source: "config.toml"} })
			swap(t, &ApprovalMR.Draft, func(bd.Bead) (bool, bool, error) {
				t.Error("attempted reapproval")
				return true, false, nil
			})
			var opened int
			swap(t, &ApprovalMR.Open, func(_ bd.Bead, _ bd.Bead, draft bool) error {
				if !draft {
					t.Error("opened ready MR")
				}
				opened++
				return nil
			})
			if err := runAFK(r); err != nil {
				t.Fatal(err)
			}
			a := r.f.Bead("ws-appr")
			if !a.Open() || !a.HasLabel(registry.DecisionLabel) || !a.HasLabel(registry.AutoApproveFailedLabel) || !strings.Contains(a.Notes, tc.reason) || !strings.Contains(a.Notes, afkPin) {
				t.Fatalf("decision missing on the existing Approval: %+v", a)
			}
			for _, want := range []string{"Decision required:", "pending work", "exact scope limit", "git diff main...<sha>"} {
				if !strings.Contains(r.runs[0].Prompt, want) {
					t.Errorf("missing AFK instruction %q", want)
				}
			}
			h := &stubHarness{}
			if _, err := (Luffy{}).Launch(stubCtx{h}, contract.Bead{ID: a.ID, Kind: a.Kind}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(h.inv.Prompt, resolvedLine(afkPin)) || strings.Contains(h.inv.Prompt, fellBackLine) {
				t.Error("HITL needs a pin-specific answer, not a three-failure report")
			}
			// A clean exit or a packet claiming resolution cannot override the open decision.
			write := func(pin, history string) {
				r.f.Mutate(a.ID, func(b *bd.Bead) { b.Description = afkPacket(pin, history) })
			}
			write(afkPin, resolvedLine(afkPin))
			if err := OpenFallbackMR(a.ID); err != nil || opened != 0 {
				t.Fatalf("marked fallback: err=%v opened=%d", err, opened)
			}
			if err := bd.RemoveLabel(a.ID, registry.DecisionLabel); err != nil {
				t.Fatal(err)
			}
			write(afkPin, resolvedLine("deadbee"))
			if err := OpenFallbackMR(a.ID); err != nil || opened != 0 {
				t.Fatalf("stale confirmation: err=%v opened=%d", err, opened)
			}
			write("deadbee", resolvedLine("deadbee"))
			if err := OpenFallbackMR(a.ID); err == nil || opened != 0 {
				t.Fatalf("stale decision: err=%v opened=%d", err, opened)
			}
			write(afkPin, resolvedLine(afkPin))
			if err := OpenFallbackMR(a.ID); err != nil || opened != 1 || !r.f.Bead(a.ID).Open() {
				t.Fatalf("confirmed fallback: err=%v opened=%d", err, opened)
			}
		})
	}
}

func TestApprovalDecisionResumesHandoffOnly(t *testing.T) {
	for _, operation := range []string{"AddLabels", "AppendNotes"} {
		t.Run(operation, func(t *testing.T) {
			testInterruptedDecision(t, operation)
		})
	}
}

func testInterruptedDecision(t *testing.T, operation string) {
	r := &afkRun{body: git.CommitPin(afkPin), out: "Decision required: Which scope applies?"}
	stubAFK(t, r)
	r.f.FailOn(operation, "ws-appr", errors.New("interrupted"))
	if err := runAFK(r); err == nil {
		t.Fatal("missing write failure")
	}
	r.f.Heal(operation, "ws-appr")
	r.out, r.body = "Approved: ignored", afkPacket(afkPin, afkLine)
	for range 2 {
		if err := runAFK(r); err != nil {
			t.Fatal(err)
		}
	}
	a := r.f.Bead("ws-appr")
	if !a.Open() || len(r.runs) != 1 || strings.Count(a.Notes, decisionOutcome) != 1 || !a.HasLabel(registry.AutoApproveFailedLabel) || !a.HasLabel(registry.DecisionLabel) {
		t.Fatalf("unrecovered handoff: %d sessions, %+v", len(r.runs), a)
	}
	r.f.Mutate(a.ID, func(b *bd.Bead) { b.Description = git.CommitPin("deadbee") })
	if _, err := (Luffy{}).Launch(stubCtx{&stubHarness{}}, contract.Bead{ID: a.ID, Kind: a.Kind}); err == nil {
		t.Fatal("local HITL launched with a decision from another pin")
	}
}

func TestApprovalOrdinaryConcernsProceed(t *testing.T) {
	r := &afkRun{body: afkPacket(afkPin, afkLine), out: "Approved: amendment authorizes 22 cases and the inherited changes"}
	r.body = strings.Replace(r.body, "body", "## Merge Danger\nDecision required: resolved by amendment. Minor duplication remains.", 1)
	stubAFK(t, r)
	if err := runAFK(r); err != nil || len(r.closes) != 1 {
		t.Fatalf("approved work blocked by prose: %v closes=%v", err, r.closes)
	}
}

func TestApprovalLabelOnlyFallback(t *testing.T) {
	r := &afkRun{body: git.CommitPin(afkPin), out: "Decision required: Which scope applies?"}
	stubAFK(t, r)
	r.f.FailOn("AppendNotes", "ws-appr", errors.New("interrupted"))
	for range 3 {
		if err := runAFK(r); err == nil {
			t.Fatal("missing handoff error")
		}
	}
	r.f.Heal("AppendNotes", "ws-appr")
	if err := bd.AddLabel("ws-appr", registry.AutoApproveFailedLabel); err != nil {
		t.Fatal(err)
	}
	h := &stubHarness{}
	if _, err := (Luffy{}).Launch(stubCtx{h}, contract.Bead{ID: "ws-appr", Kind: contract.KindApproval}); err != nil {
		t.Fatal(err)
	}
	a := r.f.Bead("ws-appr")
	if len(r.runs) != 1 || !strings.Contains(h.inv.Prompt, resolvedLine(afkPin)) || !strings.Contains(a.Notes, afkPin) || !a.HasLabel(registry.DecisionLabel) {
		t.Fatal("label-only fallback lost the decision")
	}
}
