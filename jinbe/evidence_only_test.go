package jinbe

import (
	"path/filepath"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

// evidenceCheckpoint is a disposable repo whose checkpoint/ws-cp has nothing ahead of main,
// and a graph where its sole Build was accepted as evidence-only at that tip.
func evidenceCheckpoint(t *testing.T) (dir, tip string, g *bdtest.Fake) {
	t.Helper()
	dir = t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "config", "user.name", "Fixture")
	projecttest.Git(t, dir, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(dir, "suite"), "fixture")
	projecttest.Commit(t, dir)
	projecttest.Git(t, dir, "branch", "checkpoint/ws-cp")
	t.Chdir(dir)
	tip, err := git.Repo(dir).Head("checkpoint/ws-cp")
	if err != nil {
		t.Fatal(err)
	}
	cp := openCheckpoint()
	cp.Container = true
	g = seedJinbe(t, &jinbeSeamRec{head: tip}, cp,
		bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: "ws-cp", Status: "closed", CloseReason: bd.BuiltReason,
			Metadata: bd.Meta{bd.EvidenceOnlyKey: []byte(`"` + tip + `"`)}})
	// The real reads; stubJinbeGitSeams restores them.
	landedBase, approvedAtHead = git.LandedBase, git.ApprovedAtHead
	probeBase = func(r git.Repo) (string, error) { return r.Head("main") }
	return dir, tip, g
}

func approveEvidence(g *bdtest.Fake, pin string) {
	g.Seed(bd.Bead{ID: "ws-appr", Kind: contract.KindApproval, Parent: "ws-cp", Status: "closed", CloseReason: bd.ApprovedReason, Description: git.CommitPin(pin)})
}

func landingsIn(t *testing.T) []bd.Bead {
	t.Helper()
	ls, err := bd.LandingsOf("ws-cp")
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

// An approved evidence-only Checkpoint closes with no Landing, commit or MR.
func TestEvidenceOnlyCheckpointClosesWithNothingToLand(t *testing.T) {
	dir, tip, g := evidenceCheckpoint(t)
	approveEvidence(g, tip)
	if err := reconcileCheckpoint(g.Bead("ws-cp")); err != nil {
		t.Fatal(err)
	}
	if cp := g.Bead("ws-cp"); cp.Status != "closed" || cp.CloseReason != "nothing to land: evidence only at "+tip {
		t.Fatalf("Checkpoint = %+v", cp)
	}
	if ls := landingsIn(t); len(ls) != 0 {
		t.Fatalf("Landings = %+v, want none", ls)
	}
	if main, err := git.Repo(dir).Head("main"); err != nil || main != tip {
		t.Fatalf("main = %s, %v; want it unmoved at %s", main, err, tip)
	}
	if _, err := git.Repo(dir).Head("refs/heads/checkpoint/ws-cp"); err == nil {
		t.Fatal("the merged Checkpoint branch was left behind")
	}
}

// Review comes first: with no Approval at head the drained Checkpoint only gets its Review.
func TestEvidenceOnlyCheckpointStillNeedsReviewAndApproval(t *testing.T) {
	for _, name := range []string{"no Approval", "Approval of another pin", "Approval not approved"} {
		t.Run(name, func(t *testing.T) {
			_, tip, g := evidenceCheckpoint(t)
			switch name {
			case "Approval of another pin":
				// The branch moved to a newer mainline commit after the Approval.
				old := tip
				projecttest.WriteFile(t, "suite", "newer mainline")
				projecttest.Commit(t, ".")
				projecttest.Git(t, ".", "branch", "-f", "checkpoint/ws-cp", "main")
				approveEvidence(g, old)
			case "Approval not approved":
				approveEvidence(g, tip)
				g.Mutate("ws-appr", func(b *bd.Bead) { b.CloseReason = bd.ObsoleteReason + " x" })
			}
			if err := reconcileCheckpoint(g.Bead("ws-cp")); err != nil {
				t.Fatal(err)
			}
			if cp := g.Bead("ws-cp"); !cp.Open() {
				t.Fatalf("closed without an Approval at head: %+v", cp)
			}
			reviews, err := bd.ChildrenOfKind("ws-cp", contract.KindReview)
			if err != nil || len(reviews) != 1 {
				t.Fatalf("Reviews = %+v, %v; want one", reviews, err)
			}
		})
	}
}

// Every hold a Landing would respect keeps the approved Checkpoint open.
func TestEvidenceOnlyCheckpointKeepsHolds(t *testing.T) {
	for _, name := range []string{"open blocker", "open Critique", "paused", "paused Initiative"} {
		t.Run(name, func(t *testing.T) {
			_, tip, g := evidenceCheckpoint(t)
			approveEvidence(g, tip)
			switch name {
			case "open blocker":
				g.Seed(bd.Bead{ID: "ws-errand", Kind: contract.KindErrand, Status: "open"})
				g.Mutate("ws-cp", func(b *bd.Bead) { b.BlockedBy = []string{"ws-errand"} })
			case "open Critique":
				g.Seed(bd.Bead{ID: "ws-crit", Kind: contract.KindCritique, Parent: "ws-cp", Status: "open"})
			case "paused":
				if err := bd.Pause("ws-cp", bd.PausedManual); err != nil {
					t.Fatal(err)
				}
			case "paused Initiative":
				g.Seed(bd.Bead{ID: "ws-ini", Kind: contract.KindInitiative, Status: "open", Container: true})
				g.Mutate("ws-cp", func(b *bd.Bead) { b.Parent = "ws-ini" })
				if err := bd.Pause("ws-ini", bd.PausedManual); err != nil {
					t.Fatal(err)
				}
			}
			if err := reconcileCheckpoint(g.Bead("ws-cp")); err != nil {
				t.Fatal(err)
			}
			if cp := g.Bead("ws-cp"); !cp.Open() {
				t.Fatalf("a held Checkpoint closed: %+v", cp)
			}
			if ls := landingsIn(t); len(ls) != 0 {
				t.Fatalf("a held Checkpoint got a Landing: %+v", ls)
			}
		})
	}
}

// Code, or an empty Checkpoint with no accepted evidence, keeps the ordinary Landing.
func TestOnlyAcceptedEvidenceSkipsTheLanding(t *testing.T) {
	for _, name := range []string{"code on the Checkpoint", "no accepted evidence", "a sibling claims code"} {
		t.Run(name, func(t *testing.T) {
			dir, tip, g := evidenceCheckpoint(t)
			switch name {
			case "code on the Checkpoint":
				projecttest.Git(t, dir, "checkout", "checkpoint/ws-cp")
				projecttest.WriteFile(t, filepath.Join(dir, "code.go"), "package code")
				projecttest.Commit(t, dir)
				projecttest.Git(t, dir, "checkout", "main")
				var err error
				if tip, err = git.Repo(dir).Head("checkpoint/ws-cp"); err != nil {
					t.Fatal(err)
				}
			case "no accepted evidence":
				g.Mutate("ws-build", func(b *bd.Bead) { b.Metadata = nil })
			case "a sibling claims code":
				g.Seed(bd.Bead{ID: "ws-code", Kind: contract.KindBuild, Parent: "ws-cp", Status: "closed", CloseReason: bd.BuiltReason})
			}
			approveEvidence(g, tip)
			if err := reconcileCheckpoint(g.Bead("ws-cp")); err != nil {
				t.Fatal(err)
			}
			if cp := g.Bead("ws-cp"); !cp.Open() {
				t.Fatalf("closed as nothing to land: %+v", cp)
			}
			if ls := landingsIn(t); len(ls) != 1 {
				t.Fatalf("Landings = %+v, want one", ls)
			}
		})
	}
}
