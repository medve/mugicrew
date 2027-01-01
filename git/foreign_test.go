package git

import (
	"errors"
	"strings"
	"testing"
)

// commitAs commits content to file on the checked-out branch as name <email> and returns the commit.
func commitAs(t *testing.T, name, email, file, content string) string {
	t.Helper()
	writeFile(t, file, content)
	mustGit(t, "add", file)
	mustGit(t, "-c", "user.email="+email, "-c", "user.name="+name, "commit", "-m", "add "+file)
	return mustGit(t, "rev-parse", "HEAD")
}

// forgeLand lands pin on chart/x under pres and returns the error.
func forgeLand(pin string, pres MRPresentation) error {
	_, err := Land("chart/x", "Chart: x", Repo("").PinnedGitlab(pin, pres))
	return err
}

// foreignFixture lands c1 (ours) on chart/x, lets a reviewer push r1 on top of it straight
// to the Forge, and returns c1, r1 and the crew's next local commit c2 (a sibling of r1).
func foreignFixture(t *testing.T) (bare, c1, r1, c2 string) {
	t.Helper()
	bare, _ = gitlabForge(t)
	mustGit(t, "checkout", "-b", "chart/x")
	c1 = commitAs(t, "test", "test@example.com", "a.txt", "a\n")
	if err := forgeLand(c1, MRPresentation{Title: "x"}); !errors.Is(err, ErrLandPending) {
		t.Fatal(err)
	}
	mustGit(t, "checkout", "-q", "-b", "rev")
	r1 = commitAs(t, "Rae Reviewer", "rae@example.org", "r.txt", "r\n")
	mustGit(t, "push", "-q", "origin", "rev:refs/heads/chart/x")
	mustGit(t, "checkout", "-q", "chart/x")
	c2 = commitAs(t, "test", "test@example.com", "b.txt", "b\n")
	return bare, c1, r1, c2
}

// A reviewer's commit on the Forge branch is never overwritten: the land returns
// *ForeignCommits naming it by author name (no email) and the remote tip stays.
func TestLandGitlabRefusesForeignCommits(t *testing.T) {
	bare, _, r1, c2 := foreignFixture(t)
	err := forgeLand(c2, MRPresentation{Title: "x"})
	var fc *ForeignCommits
	if !errors.As(err, &fc) {
		t.Fatalf("land = %v, want *ForeignCommits", err)
	}
	if fc.Branch != "chart/x" || fc.Tip != r1 || len(fc.Commits) != 1 || fc.Commits[0].Sha != r1 || fc.Commits[0].Author != "Rae Reviewer" || fc.Commits[0].Subject != "add r.txt" {
		t.Errorf("ForeignCommits = %+v", fc)
	}
	if strings.Contains(err.Error(), "@") {
		t.Errorf("error leaks an email: %v", err)
	}
	if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); got != r1 {
		t.Errorf("Forge branch = %s, want the reviewer's %s untouched", got, r1)
	}
}

// A reviewer's change the pin already carries (cherry-picked, authorship kept) is not foreign.
func TestLandGitlabPushesWhenThePinHasTheForeignPatch(t *testing.T) {
	bare, _, r1, c2 := foreignFixture(t)
	mustGit(t, "-c", "user.email=test@example.com", "-c", "user.name=test", "cherry-pick", r1)
	pin := mustGit(t, "rev-parse", "HEAD")
	if pin == c2 {
		t.Fatal("cherry-pick did not move the branch")
	}
	if err := forgeLand(pin, MRPresentation{Title: "x"}); !errors.Is(err, ErrLandPending) {
		t.Fatalf("land = %v, want pending", err)
	}
	if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); got != pin {
		t.Errorf("Forge branch = %s, want %s", got, pin)
	}
}

// Our own identity's commits on the Forge branch (any case) are overwritten as always.
func TestLandGitlabOverwritesOwnCommits(t *testing.T) {
	bare, _ := gitlabForge(t)
	mustGit(t, "checkout", "-b", "chart/x")
	c1 := commitAs(t, "test", "test@example.com", "a.txt", "a\n")
	mustGit(t, "checkout", "-q", "-b", "other", "main")
	own := commitAs(t, "test", "Test@Example.COM", "o.txt", "o\n")
	mustGit(t, "push", "-q", "origin", "other:refs/heads/chart/x")
	if err := forgeLand(c1, MRPresentation{Title: "x"}); !errors.Is(err, ErrLandPending) {
		t.Fatalf("land = %v, want pending", err)
	}
	if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); got != c1 || got == own {
		t.Errorf("Forge branch = %s, want %s", got, c1)
	}
}

// A handled foreign tip lets the push through; an unhandled one and a failed read do not.
func TestLandGitlabHandledForeignTip(t *testing.T) {
	bare, _, r1, c2 := foreignFixture(t)
	boom := errors.New("bd down")
	for _, tc := range []struct {
		name    string
		handled func(string) (bool, error)
		want    error
		pushed  bool
	}{
		{"unhandled", func(string) (bool, error) { return false, nil }, nil, false},
		{"read error", func(string) (bool, error) { return false, boom }, boom, false},
		{"other tip", func(tip string) (bool, error) { return tip != r1, nil }, nil, false},
		{"handled", func(tip string) (bool, error) { return tip == r1, nil }, ErrLandPending, true},
	} {
		err := forgeLand(c2, MRPresentation{Title: "x", Handled: tc.handled})
		var fc *ForeignCommits
		switch {
		case tc.want == nil && !errors.As(err, &fc), tc.want != nil && !errors.Is(err, tc.want):
			t.Errorf("%s: land = %v, want %v", tc.name, err, tc.want)
		}
		got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x")
		if tc.pushed != (got == c2) {
			t.Errorf("%s: Forge branch = %s, pushed = %v", tc.name, got, tc.pushed)
		}
	}
}

// A fetch or listing that fails is returned and nothing is pushed.
func TestLandGitlabForeignReadFailureDoesNotPush(t *testing.T) {
	bare, _, r1, c2 := foreignFixture(t)
	mustGit(t, "config", "user.email", "")
	mustGit(t, "config", "--unset", "user.email")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	err := forgeLand(c2, MRPresentation{Title: "x"})
	if err == nil || errors.Is(err, ErrLandPending) {
		t.Fatalf("land = %v, want an error", err)
	}
	if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); got != r1 {
		t.Errorf("Forge branch = %s, want %s untouched", got, r1)
	}
}

// The push leases the tip read by ls-remote, in the way runForge pushes: a branch that moved
// since is refused, and an empty lease refuses a branch that appeared since.
func TestForgePushLeaseRefusesARace(t *testing.T) {
	bare, c1, r1, c2 := foreignFixture(t)
	r := Repo("")
	if _, err := r.runForge("origin", "push", "--force-with-lease=refs/heads/chart/x:"+c1, "origin", c2+":refs/heads/chart/x"); err == nil {
		t.Error("stale lease pushed over the reviewer's commit")
	}
	if _, err := r.runForge("origin", "push", "--force-with-lease=refs/heads/chart/y:", "origin", c2+":refs/heads/chart/y"); err != nil {
		t.Errorf("empty lease on a missing branch: %v", err)
	}
	if _, err := r.runForge("origin", "push", "--force-with-lease=refs/heads/chart/y:", "origin", c1+":refs/heads/chart/y"); err == nil {
		t.Error("empty lease pushed over an existing branch")
	}
	if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); got != r1 {
		t.Errorf("Forge branch = %s, want %s", got, r1)
	}
	if _, err := r.runForge("origin", "push", "--force-with-lease=refs/heads/chart/x:"+r1, "origin", c2+":refs/heads/chart/x"); err != nil {
		t.Errorf("right lease: %v", err)
	}
}

// landedFixture lands c1 (ours) on chart/x and leaves the work tree on it.
func landedFixture(t *testing.T) (bare, c1 string) {
	t.Helper()
	bare, _ = gitlabForge(t)
	mustGit(t, "checkout", "-b", "chart/x")
	c1 = commitAs(t, "test", "test@example.com", "a.txt", "a\n")
	if err := forgeLand(c1, MRPresentation{Title: "x"}); !errors.Is(err, ErrLandPending) {
		t.Fatal(err)
	}
	return bare, c1
}

// wantForeign lands pin and checks the refusal names sha and the Forge tip stays at tip.
func wantForeign(t *testing.T, bare, pin, tip string, shas ...string) {
	t.Helper()
	var fc *ForeignCommits
	if err := forgeLand(pin, MRPresentation{Title: "x"}); !errors.As(err, &fc) {
		t.Fatalf("land = %v, want *ForeignCommits", err)
	}
	var got []string
	for _, c := range fc.Commits {
		got = append(got, c.Sha)
	}
	if strings.Join(got, ",") != strings.Join(shas, ",") {
		t.Errorf("foreign commits %v, want %v", got, shas)
	}
	if now := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); now != tip {
		t.Errorf("Forge branch = %s, want %s untouched", now, tip)
	}
}

// Item 8: the lease works through landGitlabAt: a tip that moves between its ls-remote and
// its push (here from the Handled callback, which runs in between) is refused, not erased.
func TestLandGitlabLeaseRefusesATipThatMovedAfterLsRemote(t *testing.T) {
	bare, c1 := landedFixture(t)
	mustGit(t, "checkout", "-q", "-b", "rev")
	r1 := commitAs(t, "Rae Reviewer", "rae@example.org", "r.txt", "r\n")
	mustGit(t, "push", "-q", "origin", "rev:refs/heads/chart/x")
	mustGit(t, "checkout", "-q", "chart/x")
	c2 := commitAs(t, "test", "test@example.com", "b.txt", "b\n")
	mustGit(t, "checkout", "-q", "rev")
	r2 := commitAs(t, "Rae Reviewer", "rae@example.org", "r2.txt", "r2\n")
	moved := func(tip string) (bool, error) { // the reviewer pushes again after we read the tip
		mustGit(t, "push", "-q", "origin", r2+":refs/heads/chart/x")
		return true, nil // this tip is handled: only the lease can still save r2
	}
	err := forgeLand(c2, MRPresentation{Title: "x", Handled: moved})
	if err == nil || errors.Is(err, ErrLandPending) {
		t.Fatalf("land = %v, want the lease refusal", err)
	}
	if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); got != r2 {
		t.Errorf("Forge branch = %s, want the reviewer's %s untouched (was %s, ours %s, %s)", got, r2, r1, c2, c1)
	}
}

// Item 3a: a commit of ours that a colleague amended (our author, their committer) is foreign.
func TestLandGitlabRefusesACommitWithAForeignCommitter(t *testing.T) {
	bare, _ := landedFixture(t)
	mustGit(t, "checkout", "-q", "-b", "rev")
	writeFile(t, "r.txt", "r\n")
	mustGit(t, "add", "r.txt")
	mustGit(t, "-c", "user.email=rae@example.org", "-c", "user.name=Rae Reviewer", "commit", "-m", "amend", "--author=test <test@example.com>")
	r1 := mustGit(t, "rev-parse", "HEAD")
	mustGit(t, "push", "-q", "origin", "rev:refs/heads/chart/x")
	mustGit(t, "checkout", "-q", "chart/x")
	c2 := commitAs(t, "test", "test@example.com", "b.txt", "b\n")
	wantForeign(t, bare, c2, r1, r1)
}

// Item 3b and 5: a clean merge of mainline by a colleague is not foreign, even when the
// mainline commit it brings is not fetched yet; a merge with an extra edit is.
func TestLandGitlabMergeCommits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra bool
	}{{"clean merge of an unfetched mainline commit", false}, {"merge with an extra edit", true}} {
		t.Run(tc.name, func(t *testing.T) {
			bare, _ := landedFixture(t)
			old := mustGit(t, "rev-parse", "main")
			mustGit(t, "checkout", "-q", "main")
			m1 := commitAs(t, "Mia Mainline", "mia@example.org", "m.txt", "m\n")
			mustGit(t, "push", "-q", "origin", "main")
			mustGit(t, "update-ref", "refs/remotes/origin/main", old) // the mainline is not fetched
			mustGit(t, "checkout", "-q", "-b", "rev", "chart/x")
			mustGit(t, "-c", "user.email=rae@example.org", "-c", "user.name=Rae Reviewer", "merge", "--no-commit", "--no-ff", m1)
			if tc.extra {
				writeFile(t, "extra.txt", "x\n")
				mustGit(t, "add", "extra.txt")
			}
			mustGit(t, "-c", "user.email=rae@example.org", "-c", "user.name=Rae Reviewer", "commit", "-m", "merge main")
			mg := mustGit(t, "rev-parse", "HEAD")
			mustGit(t, "push", "-q", "origin", "rev:refs/heads/chart/x")
			mustGit(t, "checkout", "-q", "chart/x")
			c2 := commitAs(t, "test", "test@example.com", "b.txt", "b\n")
			if tc.extra {
				wantForeign(t, bare, c2, mg, mg)
				return
			}
			if err := forgeLand(c2, MRPresentation{Title: "x"}); !errors.Is(err, ErrLandPending) {
				t.Fatalf("land = %v, want pending", err)
			}
			if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/chart/x"); got != c2 {
				t.Errorf("Forge branch = %s, want %s", got, c2)
			}
		})
	}
}

// Item 6: the branch fetch creates no remote-tracking ref for the branch.
func TestRefuseForeignCreatesNoTrackingRef(t *testing.T) {
	bare, _, r1, c2 := foreignFixture(t)
	mustGit(t, "update-ref", "-d", "refs/remotes/origin/chart/x") // the fixture's own pushes made it
	wantForeign(t, bare, c2, r1, r1)
	if out := mustGit(t, "for-each-ref", "refs/remotes/origin/chart"); out != "" {
		t.Errorf("tracking refs created: %s", out)
	}
}

// Item 4: the lineage MR's push is guarded and leased like a Land's.
func TestLandLineageGitlabRefusesForeignCommits(t *testing.T) {
	bare, _, _ := lineageGitlab(t)
	base := mustGit(t, "rev-parse", "main")
	mustGit(t, "checkout", "-q", "-b", "rev", base)
	r1 := commitAs(t, "Rae Reviewer", "rae@example.org", "r.txt", "r\n")
	mustGit(t, "push", "-q", "origin", "rev:refs/heads/lin")
	mustGit(t, "checkout", "-q", "main")
	var fc *ForeignCommits
	if _, err := LandLineage("lin"); !errors.As(err, &fc) || len(fc.Commits) != 1 || fc.Commits[0].Sha != r1 {
		t.Fatalf("LandLineage = %v, want *ForeignCommits for %s", err, r1)
	}
	if got := mustGit(t, "-C", bare, "rev-parse", "refs/heads/lin"); got != r1 {
		t.Errorf("Forge branch = %s, want %s untouched", got, r1)
	}
}
