package jinbe

import (
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/forge"
)

// A filed Critique the loop carried out from under a landed Checkpoint closes with
// bd.CarriedByReason, so the MR thread reads "not shipped with this MR: carried by <title>"
// (ADR 0473 §2), merged or not.
func TestCloseOutReadsALoopCarriedCritiqueAsCarried(t *testing.T) {
	sig := bd.Bead{ID: "ws-sig", Kind: contract.KindSignal, Title: "Fix ws-a: carried after cp landed"}
	merged := closeOutTarget{head: "merged", merged: true, landing: bd.Bead{ID: "ws-land"}}
	for tn, target := range map[string]closeOutTarget{"merged": merged, "late": {head: "pushed"}} {
		c := &coRec{signals: []bd.Bead{sig}}
		r := &jinbeSeamRec{discussions: []forge.Discussion{thread(disc1, note(1, 5, "x"))}}
		if err := closeOutRun(t, r, c, target, filed("ws-a", "closed", bd.CarriedByReason(sig.ID), disc1+" 1")); err != nil {
			t.Fatal(tn, err)
		}
		got := strings.Join(replies(r), "\n")
		if !strings.Contains(got, "not shipped with this MR: carried by **Fix ws-a: carried after cp landed**") {
			t.Errorf("%s: reply = %q", tn, got)
		}
	}
}
