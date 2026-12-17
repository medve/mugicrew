package loop

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/forge"
	"jayulabs.org/mugicrew/git"
)

func TestReplacementEvidence(t *testing.T) {
	a := &forge.MR{IID: 41, State: "closed", TargetBranch: "master"}
	b := &forge.MR{IID: 42, State: "merged", TargetBranch: "master", MergeCommitSHA: "sha"}
	if !replacementPair(a, b, "master", "sha") || replacementPair(a, nil, "master", "sha") || replacementPair(a, b, "main", "sha") || replacementPair(a, b, "master", "other") {
		t.Fatal("target or revision")
	}
	b.State = "closed"
	if replacementPair(a, b, "master", "sha") {
		t.Fatal("never merged")
	}
	ids := []string{"A"}
	checks := []bd.PlannedCheck{{ID: "A", Method: "ci", Evidence: "billing"}}
	if !covered(ids, ids, checks, checks) || covered(ids, ids, checks, nil) || covered(ids, nil, checks, checks) {
		t.Fatal("coverage")
	}
	w := bd.Bead{ID: "w", Kind: contract.KindMRWatch, Status: "open", Parent: "old"}
	if !watchIndependent(w, nil) || watchIndependent(w, map[string]bd.Bead{"d": {BlockedBy: []string{"old"}}}) {
		t.Fatal("dependency")
	}
	w.Labels = []string{"paused:manual"}
	if watchIndependent(w, nil) {
		t.Fatal("manual hold")
	}
}
func TestReplacementRevert(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.org")
	run("config", "user.name", "test")
	run("commit", "--allow-empty", "-qm", "base")
	if err := os.WriteFile(dir+"/billing", []byte("fixed"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "billing")
	run("commit", "-qm", "fix")
	repo := git.Repo(dir)
	sha, err := repo.Head("HEAD")
	if err != nil || !unchanged(repo, sha, "HEAD") {
		t.Fatal(err)
	}
	run("revert", "--no-edit", "HEAD")
	if unchanged(repo, sha, "HEAD") {
		t.Fatal("reverted")
	}
}

func TestWatchWarningRestoredOnEvidenceLoss(t *testing.T) {
	now := time.Now()
	w := bd.Bead{ID: "w", Kind: contract.KindMRWatch, Status: "open", Parent: "old"}
	open := map[string]bd.Bead{w.ID: w}
	prev := SprintBoard{Watches: map[string]time.Time{"w": now.Add(-time.Hour)}}
	dir := t.TempDir()
	for _, proof := range []bool{true, true, false} {
		b := SprintBoard{At: now}
		if proof {
			b.replaced = []bd.Bead{w}
		}
		b.checkWatches(dir, open, prev)
		if (len(b.StaleWatches) == 0) != proof {
			t.Fatal(proof, b.Gaps, b.StaleWatches)
		}
		prev = b
	}
}
