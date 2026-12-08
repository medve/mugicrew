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

// The no_change acceptance passes only against the tip the claim was compared with:
// a container that moved under it is errMoved, so the caller retries against the new
// tip instead of accepting a claim verified against a stale one.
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
