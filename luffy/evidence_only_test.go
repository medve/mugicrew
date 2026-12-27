package luffy

import (
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/registry"
)

// evidenceApproval is a gitlab Approval pinned on a disposable repo's mainline tip, whose
// Checkpoint's sole Build was accepted as evidence-only. Any MR read or open fails the test.
func evidenceApproval(t *testing.T, auto bool) (*afkRun, string) {
	t.Helper()
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "config", "user.name", "Fixture")
	projecttest.Git(t, dir, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(dir, "suite"), "fixture")
	projecttest.Commit(t, dir)
	t.Chdir(dir)
	pin, err := git.Repo(dir).Head("main")
	if err != nil {
		t.Fatal(err)
	}
	line := ""
	if auto {
		line = afkLine
	}
	r := &afkRun{initial: git.CommitPin(pin), body: afkPacket(pin, line), out: "Approved: the evidence covers every criterion"}
	stubAFK(t, r)
	r.f.Seed(bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: "ws-cp", Status: "closed", CloseReason: bd.BuiltReason,
		Metadata: bd.Meta{bd.EvidenceOnlyKey: []byte(`"` + pin + `"`)}})
	swap(t, &git.LandStrategyName, func() (string, error) { return git.LandStrategyGitlab, nil })
	swap(t, &ReadAutoApprove, func() AutoApprove { return AutoApprove{On: auto, Source: "config.toml"} })
	swap(t, &ApprovalMR.Draft, func(bd.Bead) (bool, bool, error) { t.Error("MR read"); return false, false, nil })
	swap(t, &ApprovalMR.Open, func(bd.Bead, bd.Bead, bool) error { t.Error("an empty MR was opened"); return nil })
	return r, pin
}

func TestEvidenceOnlyApprovalOpensNoMRUnderAutoApprove(t *testing.T) {
	r, _ := evidenceApproval(t, true)
	if err := runAFK(r); err != nil {
		t.Fatal(err)
	}
	if len(r.closes) != 1 || len(r.runs) != 1 {
		t.Fatalf("closes %v after %d sessions, want one approved close after the session", r.closes, len(r.runs))
	}
}

// With auto-approve off there is no un-draft to approve by, so the Approval waits for a
// human, whose session closes it on their OK.
func TestEvidenceOnlyApprovalWaitsForAHumanWithNoMR(t *testing.T) {
	r, pin := evidenceApproval(t, false)
	for range 2 { // a re-dispatch hands off again without another verdict
		if err := runAFK(r); err != nil {
			t.Fatal(err)
		}
	}
	a := r.f.Bead("ws-appr")
	if !a.Open() || !a.HasLabel(registry.DecisionLabel) || !a.HasLabel(registry.AutoApproveFailedLabel) || strings.Count(a.Notes, evidenceOnlyDecision) != 1 || len(r.runs) != 1 {
		t.Fatalf("Approval = %+v after %d sessions, want one handoff to a human", a, len(r.runs))
	}
	h := &stubHarness{}
	if _, err := (Luffy{}).Launch(stubCtx{h}, contract.Bead{ID: a.ID, Kind: a.Kind}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.inv.Prompt, "bd close ws-appr --reason=approved") || strings.Contains(h.inv.Prompt, "opens as a GitLab Draft") {
		t.Fatal("the human's session must close the Approval itself, not wait for an MR")
	}
	// A clean exit without the human's close publishes nothing and approves nothing.
	r.f.Mutate(a.ID, func(b *bd.Bead) { b.Description = afkPacket(pin, resolvedLine(pin)) })
	if err := bd.RemoveLabel(a.ID, registry.DecisionLabel); err != nil {
		t.Fatal(err)
	}
	if err := OpenFallbackMR(a.ID); err != nil {
		t.Fatal(err)
	}
	if !r.f.Bead(a.ID).Open() {
		t.Fatal("the Approval closed without a human")
	}
}

// The packet checks still come first.
func TestEvidenceOnlyApprovalStillNeedsAPacket(t *testing.T) {
	for _, auto := range []bool{true, false} {
		r, pin := evidenceApproval(t, auto)
		r.body = git.CommitPin(pin)
		if err := runAFK(r); err == nil || len(r.closes) != 0 || r.f.Bead("ws-appr").HasLabel(registry.DecisionLabel) {
			t.Errorf("auto=%v: err %v closes %v, want a refusal", auto, err, r.closes)
		}
	}
}
