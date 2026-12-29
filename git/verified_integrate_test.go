package git

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// VerifyEffortHead refuses a verification that is not for the clean effort HEAD, and
// both refusals are the retryable ErrVerificationStale (ADR 0468), not a plain error.
func TestVerifyEffortHeadRefusalsAreRetryable(t *testing.T) {
	integrateRepo(t)
	head := mustGit(t, "rev-parse", "HEAD")
	if got, err := Repo("").VerifyEffortHead("b1", head); err != nil || got != head {
		t.Fatalf("clean verified HEAD = %q, %v", got, err)
	}
	if _, err := Repo("").VerifyEffortHead("b1", strings.Repeat("a", 40)); !errors.Is(err, ErrVerificationStale) {
		t.Fatalf("another head: %v, want ErrVerificationStale", err)
	}
	if err := os.WriteFile("stray.txt", []byte("uncommitted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Repo("").VerifyEffortHead("b1", head); !errors.Is(err, ErrVerificationStale) {
		t.Fatalf("dirty tree: %v, want ErrVerificationStale", err)
	}
	if _, err := Repo("").VerifyEffortHead("other", head); err == nil || errors.Is(err, ErrVerificationStale) {
		t.Fatalf("another effort's checkout: %v, want a plain error", err)
	}
}

func TestVerifyCheckpointSuite(t *testing.T) {
	integrateRepo(t)
	r := Repo("")
	head := mustGit(t, "rev-parse", integCP)
	if err := r.VerifyCheckpointSuite(integCP, "b1", head); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "commit", "--allow-empty", "-qm", "same tree, wrong commit")
	if err := r.VerifyCheckpointSuite(integCP, "b1", mustGit(t, "rev-parse", "HEAD")); !errors.Is(err, ErrVerificationStale) {
		t.Fatal(err)
	}
	if got := mustGit(t, "rev-parse", integCP); got != head {
		t.Fatal("verification changed checkpoint", got)
	}
}

func TestUnchangedBuildNeedsDeliveryEvidence(t *testing.T) {
	integrateRepo(t)
	head := mustGit(t, "rev-parse", "HEAD")
	_, _, err := Repo("").IntegrateVerifiedBuild(integCP, "b1", "test", "Build: b1", head, "", "", "")
	if !errors.Is(err, ErrMissingIntegration) || errors.Is(err, ErrVerificationStale) {
		t.Fatalf("expected missing delivery, got %v", err)
	}
	if got := mustGit(t, "rev-parse", integCP); got != head {
		t.Fatal("unexpected integration", got)
	}
}

// An intervening tip change invalidates the no_change claim.
func TestAcceptNoChangeRefusesAMovedTip(t *testing.T) {
	integrateRepo(t)
	tip := mustGit(t, "rev-parse", integCP)
	if err := Repo("").acceptNoChange(integCP, tip); err != nil {
		t.Fatalf("current tip: %v", err)
	}
	siblingMoves(t, "sibling.txt", "moved")
	if err := Repo("").acceptNoChange(integCP, tip); !errors.Is(err, errMoved) {
		t.Fatalf("moved tip: %v, want errMoved", err)
	}
	moved := mustGit(t, "rev-parse", integCP)
	if err := Repo("").acceptNoChange(integCP, moved); err != nil {
		t.Fatalf("new tip: %v", err)
	}
}

// TrailersAhead reads, in one call, the commits in base..tip with their trailer lines:
// a squash's trailer paragraph, none for a plain commit, nothing for history already
// on base.
func TestTrailersAheadListsTheCommitsBaseLacksWithTheirTrailers(t *testing.T) {
	integrateRepo(t)
	base := mustGit(t, "rev-parse", integCP)
	if got, err := Repo("").TrailersAhead(base, integCP); err != nil || len(got) != 0 {
		t.Fatalf("nothing ahead = %+v, %v", got, err)
	}
	commit := func(msg ...string) string {
		args := []string{"commit", "--allow-empty", "-q"}
		for _, m := range msg {
			args = append(args, "-m", m)
		}
		mustGit(t, args...)
		return mustGit(t, "rev-parse", "HEAD")
	}
	plain := commit("chore: hand commit, no trailer")
	member := commit("feat(b1): deliver the scope [b1]", "Build: b1\nReviewed-by: someone")
	got, err := Repo("").TrailersAhead(base, "HEAD")
	if err != nil || len(got) != 2 {
		t.Fatalf("TrailersAhead = %+v, %v; want 2 commits", got, err)
	}
	if got[0].SHA != member || len(got[0].Trailers) != 2 || got[0].Trailers[0] != "Build: b1" || got[0].Trailers[1] != "Reviewed-by: someone" {
		t.Fatalf("newest commit = %+v, want the member delivery with both trailers", got[0])
	}
	if got[1].SHA != plain || len(got[1].Trailers) != 0 {
		t.Fatalf("older commit = %+v, want the hand commit with no trailers", got[1])
	}
}

func TestAlignRetryKeepsBothHistories(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "conflict"}[conflict], func(t *testing.T) {
			root := integrateRepo(t)
			if err := os.WriteFile("mine", []byte("retained"), 0644); err != nil {
				t.Fatal(err)
			}
			mustGit(t, "add", "mine")
			mustGit(t, "commit", "-qm", "work")
			head := mustGit(t, "rev-parse", "HEAD")
			siblingMoves(t, "other", "sibling")
			r := Repo("")
			if err := r.AlignRetry("b1", integCP); err != nil || mustGit(t, "rev-parse", "HEAD") != head {
				t.Fatal("changed same-base effort", err)
			}
			path := "new"
			if conflict {
				path = "mine"
			}
			if err := os.WriteFile(root+"/"+path, []byte("new"), 0644); err != nil {
				t.Fatal(err)
			}
			mustGit(t, "-C", root, "add", path)
			mustGit(t, "-C", root, "commit", "-qm", "new main")
			mustGit(t, "update-ref", "refs/heads/"+integCP, r.Mainline())
			if err := os.WriteFile("mine", []byte("dirty"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := r.AlignRetry("b1", integCP); err == nil {
				t.Fatal("dirty work overwritten")
			}
			if data, _ := os.ReadFile("mine"); string(data) != "dirty" {
				t.Fatal("lost local changes")
			}
			mustGit(t, "restore", "mine")
			err := r.AlignRetry("b1", integCP)
			if conflict {
				var c *AlignmentConflict
				if !errors.As(err, &c) || c.Head != head || c.Tip != mustGit(t, "rev-parse", integCP) {
					t.Fatal("missing exact conflict pair", err)
				}
				if mustGit(t, "rev-parse", "HEAD") != head || mustGit(t, "status", "--porcelain") != "" {
					t.Fatal("conflict changed retained checkout")
				}
				return
			}
			if err != nil || !r.IsAncestor(head, "HEAD") || !r.IsAncestor(integCP, "HEAD") {
				t.Fatal(err)
			}
			aligned := mustGit(t, "rev-parse", "HEAD")
			if err := r.AlignRetry("b1", integCP); err != nil || mustGit(t, "rev-parse", "HEAD") != aligned {
				t.Fatal("not idempotent", err)
			}
			sha, _, err := r.IntegrateVerifiedBuild(integCP, "b1", "Build", "Build: b1", aligned, "", "", "")
			if err != nil || sha == "" || mustGit(t, "rev-parse", sha+"^{tree}") != mustGit(t, "rev-parse", aligned+"^{tree}") {
				t.Fatal("aligned publication", err)
			}
			again, _, err := r.IntegrateVerifiedBuild(integCP, "b1", "Build", "Build: b1", aligned, "", "", "")
			if err != nil || again != "" || mustGit(t, "rev-parse", integCP) != sha {
				t.Fatal("repeated close lost the original publication", again, err)
			}
		})
	}
}

// An ordinary squash would import upstream files without their ancestry.
func TestVerifiedSquashDoesNotImportMainline(t *testing.T) {
	root := integrateRepo(t)
	r := Repo("")
	siblingMoves(t, "feature", "original")
	mustGit(t, "merge", "--ff-only", integCP)
	tip := mustGit(t, "rev-parse", integCP)
	if err := os.WriteFile(root+"/unrelated", []byte("upstream"), 0644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "-C", root, "add", "unrelated")
	mustGit(t, "-C", root, "commit", "-qm", "upstream")
	mustGit(t, "merge", "--no-edit", r.Mainline())
	head := mustGit(t, "rev-parse", "HEAD")
	_, _, err := r.IntegrateVerifiedBuild(integCP, "b1", "test", "Build: b1", head, "", "", "")
	if !errors.Is(err, ErrCheckpointBehind) || mustGit(t, "rev-parse", integCP) != tip || mustGit(t, "rev-parse", "HEAD") != head {
		t.Fatal("upstream changes squashed into the checkpoint", err)
	}
	// Once the checkpoint itself includes upstream, an ordinary slice can land.
	mustGit(t, "update-ref", "refs/heads/"+integCP, head, tip)
	if err := os.WriteFile("local", []byte("slice"), 0644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "add", "local")
	mustGit(t, "commit", "-qm", "slice")
	if _, _, err = r.IntegrateVerifiedBuild(integCP, "b1", "test", "Build: b1", mustGit(t, "rev-parse", "HEAD"), "", "", ""); err != nil {
		t.Fatal(err)
	}
}
