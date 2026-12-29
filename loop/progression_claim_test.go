package loop

import (
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
)

// A policy-launched HITL session takes the same atomic claim as every other launch and
// starts under that claim's token, so session.Start hands it MUGICREW_CLAIM and its end is
// fenced on it (ADR 0470 with ADR 0471). The integration of the two is what this pins:
// at the moment the session starts, the bead is claimed and carries a token, and a second
// launch of the same bead is refused with nothing started.
func TestPolicyLaunchStartsUnderTheClaimToken(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("sg", 0, 0))...)
	var token string
	var status string
	oStart := startSession
	startSession = func(b bd.Bead, ac contract.AgentCommand, claimedToken string) error {
		cur, err := bd.Show(b.ID)
		if err != nil {
			t.Fatal(err)
		}
		token, status = bd.ClaimTokenOf(cur), cur.Status
		if claimedToken != token {
			t.Errorf("session got %q, want the claim's %q", claimedToken, token)
		}
		if got := bd.CurrentClaimToken(b.ID); got != token {
			t.Errorf("CurrentClaimToken = %q, want the claim's %q", got, token)
		}
		return oStart(b, ac, claimedToken)
	}
	h.progress()
	if got := h.startedIDs(); len(got) != 1 || got[0] != "sg" {
		t.Fatalf("started %v, want [sg]", got)
	}
	if status != "in_progress" || token == "" {
		t.Errorf("at session start: status %q, claim token %q; want in_progress with a token", status, token)
	}
	if err := h.l.launchProgression(bd.Bead{ID: "sg", Kind: contract.KindSignal, Status: "open", Parent: "ini", Labels: []string{"kind:signal"}}); err == nil {
		t.Error("a second launch of a claimed bead succeeded, want the claim refused")
	}
	if got := h.startedIDs(); len(got) != 1 {
		t.Errorf("second launch started a session: %v", got)
	}
}
