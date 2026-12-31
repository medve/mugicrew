package jinbe

import (
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/git"
)

func foreignErr(tip string) *git.ForeignCommits {
	return &git.ForeignCommits{Branch: "checkpoint/ws-cp", Tip: tip, Commits: []git.ForeignCommit{{Sha: "aaa111", Author: "Rae Reviewer", Subject: "fix the typo"}}}
}

// stubForeignStrategy makes the gitlab strategy refuse with tip's foreign commits unless the
// presentation's Handled says that tip is handled, then it is pending. It returns the pushes made.
func stubForeignStrategy(t *testing.T, tip string) (pushed *int) {
	t.Helper()
	pushed = new(int)
	oLand := landBranch
	t.Cleanup(func() { landBranch = oLand })
	landBranch = func(branch, trailer string, st git.LandStrategy) (string, error) { return st(branch, trailer) }
	o := pinnedGitlab
	t.Cleanup(func() { pinnedGitlab = o })
	pinnedGitlab = func(_ git.Repo, _ string, p git.MRPresentation) git.LandStrategy {
		return func(string, string) (string, error) {
			if ok, err := handled(p, tip); err != nil || !ok {
				if err != nil {
					return "", err
				}
				return "", foreignErr(tip)
			}
			*pushed++
			return "", &git.LandPending{MR: 7}
		}
	}
	return pushed
}

// handled is p.Handled, nil meaning no tip is (a production without the wiring).
func handled(p git.MRPresentation, tip string) (bool, error) {
	if p.Handled == nil {
		return false, nil
	}
	return p.Handled(tip)
}

func secondLanding() bd.Bead {
	l := openLanding("cafef00d")
	l.ID = "ws-land2"
	return bdtest.Claimed(l)
}

// A refused push files one Critique blocking the Checkpoint, keyed on the Forge tip, and
// closes the Landing obsolete; the next Landing under the open Critique files none.
func TestForeignCommitsFileOneCritique(t *testing.T) {
	evs := eventlogtest.Capture(t)
	r := &jinbeSeamRec{head: "cafef00d"}
	g := seedLandingRig(t, r, openLanding("cafef00d"), openCheckpoint(), secondLanding())
	stubForeignStrategy(t, "f0e1d2")
	if err := reconcileLanding(g.Bead("ws-land")); err != nil {
		t.Fatal(err)
	}
	if l := g.Bead("ws-land"); l.Open() || l.CloseReason != "obsolete: commits pushed to the branch" {
		t.Errorf("Landing open=%v reason %q, want closed obsolete", l.Open(), l.CloseReason)
	}
	cs := childrenOf(t, contract.KindCritique)
	if len(cs) != 1 {
		t.Fatalf("Critiques %+v, want one", cs)
	}
	if want := "Ship the thing: bring commits pushed to checkpoint/ws-cp into the branch"; cs[0].Title != want {
		t.Errorf("title %q, want %q", cs[0].Title, want)
	}
	for _, want := range []string{"Foreign tip: f0e1d2\n", "Branch: checkpoint/ws-cp\n", "aaa111 Rae Reviewer: fix the typo", "cherry-pick it", "co-authored-by", "does not survive", "prefer the colleague's version", "say so in the close reason", "never drop a colleague's change silently"} {
		if !strings.Contains(strings.ToLower(cs[0].Description)+"\n", strings.ToLower(want)) {
			t.Errorf("Critique body lacks %q:\n%s", want, cs[0].Description)
		}
	}
	if strings.Contains(cs[0].Description, "@") {
		t.Errorf("Critique body carries an email:\n%s", cs[0].Description)
	}
	if !contains(eventlogtest.Names(*evs), "land.foreign_commits") {
		t.Errorf("events %v lack land.foreign_commits", eventlogtest.Names(*evs))
	}
	if err := reconcileLanding(g.Bead("ws-land2")); err != nil {
		t.Fatal(err)
	}
	if cs := childrenOf(t, contract.KindCritique); len(cs) != 1 {
		t.Errorf("Critiques %d after a second tick, want one", len(cs))
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// Once the Critique for a tip is closed that tip is handled and the land goes on; a newer
// foreign tip is a new key and files a new Critique.
func TestClosedForeignCritiqueLetsTheLandProceed(t *testing.T) {
	r := &jinbeSeamRec{head: "cafef00d"}
	g := seedLandingRig(t, r, openLanding("cafef00d"), openCheckpoint(), secondLanding())
	pushed := stubForeignStrategy(t, "f0e1d2")
	if err := reconcileLanding(g.Bead("ws-land")); err != nil {
		t.Fatal(err)
	}
	cs := childrenOf(t, contract.KindCritique)
	if len(cs) != 1 {
		t.Fatalf("Critiques %+v, want one", cs)
	}
	if err := bd.Close(cs[0].ID, "cherry-picked"); err != nil {
		t.Fatal(err)
	}
	if err := reconcileLanding(g.Bead("ws-land2")); err != nil {
		t.Fatal(err)
	}
	if *pushed != 1 || g.Bead("ws-land2").CloseReason != "" && !g.Bead("ws-land2").Open() {
		t.Errorf("pushed %d, Landing 2 %+v, want the push to go on", *pushed, g.Bead("ws-land2"))
	}
	if cs := childrenOf(t, contract.KindCritique); len(cs) != 1 {
		t.Errorf("Critiques %d, want still one", len(cs))
	}
	// a newer foreign tip is a new key
	h, err := foreignHandled(openCheckpoint())("0ther")
	if err != nil || h {
		t.Errorf("handled(newer tip) = %v, %v; want false", h, err)
	}
	if err := holdForeign("ws-land2", bd.UnderClaim("ws-land2"), openCheckpoint(), "cafef00d", "checkpoint/ws-cp", foreignErr("0ther")); err != nil {
		t.Fatal(err)
	}
	if cs := childrenOf(t, contract.KindCritique); len(cs) != 2 {
		t.Errorf("Critiques %d, want a second for the newer tip", len(cs))
	}
}

// A Chart holds on a blocking Errand keyed on the tip, as its failed pipeline does.
func TestForeignCommitsHoldAChartWithAnErrand(t *testing.T) {
	chart := bd.Bead{ID: "ws-cp", Kind: contract.KindChart, Status: "in_progress", Title: "Ship the chart"}
	// rewritten: the Chart has commits ahead of main, so it lands through its MR, not as an Anchor
	r := &jinbeSeamRec{head: "cafef00d", rewritten: true}
	g := seedLandingRig(t, r, openLanding("cafef00d"), chart, secondLanding())
	stubForeignStrategy(t, "f0e1d2")
	for _, id := range []string{"ws-land", "ws-land2"} {
		if err := reconcileLanding(g.Bead(id)); err != nil {
			t.Fatal(err)
		}
	}
	if l := g.Bead("ws-land"); l.Open() {
		t.Errorf("Landing %+v, want it closed obsolete", l)
	}
	holds := holdsOn(t, "ws-cp")
	if len(holds) != 1 || !strings.Contains(holds[0].Description, "Foreign tip: f0e1d2\n") || !strings.Contains(holds[0].Title, "bring commits pushed to checkpoint/ws-cp into the branch") {
		t.Fatalf("holds %+v, want one Errand keyed on the tip", holds)
	}
	if h, _ := foreignHandled(chart)("f0e1d2"); h {
		t.Error("handled while the Errand is open")
	}
	if err := bd.Close(holds[0].ID, "done"); err != nil {
		t.Fatal(err)
	}
	if h, err := foreignHandled(chart)("f0e1d2"); err != nil || !h {
		t.Errorf("handled after close = %v, %v; want true", h, err)
	}
}

// An Approval's MR open that is refused files the Critique and still errors, so the Approval
// does not publish without its MR.
func TestOpenApprovalMRForeignCommitsFilesTheCritique(t *testing.T) {
	approval := bdtest.Claimed(bd.Bead{ID: "ws-appr", Kind: contract.KindApproval, Status: "open", Parent: "ws-cp",
		Description: git.CommitPin("cafef00d") + "\n\n### Decision Packet\nWhy it ships.\n"})
	g := seedJinbe(t, &jinbeSeamRec{head: "cafef00d"}, approval, openCheckpoint())
	stubForeignStrategy(t, "f0e1d2")
	for i := 0; i < 2; i++ {
		if err := OpenApprovalMR(openCheckpoint(), g.Bead("ws-appr"), true); err == nil {
			t.Fatal("OpenApprovalMR = nil, want the refusal")
		}
	}
	if cs := childrenOf(t, contract.KindCritique); len(cs) != 1 {
		t.Errorf("Critiques %+v, want one", cs)
	}
}

// An Approval whose pin is no longer the container branch's head is stale (a closed hold's fix
// moved the tip): its MR open refuses before any strategy runs, so the old pin never goes out.
func TestOpenApprovalMRRefusesAMovedBranchBeforeAnyPush(t *testing.T) {
	approval := bdtest.Claimed(bd.Bead{ID: "ws-appr", Kind: contract.KindApproval, Status: "open", Parent: "ws-cp",
		Description: git.CommitPin("cafef00d") + "\n\n### Decision Packet\nWhy it ships.\n"})
	g := seedJinbe(t, &jinbeSeamRec{head: "newtip"}, approval, openCheckpoint())
	pushed := stubForeignStrategy(t, "f0e1d2")
	builds := 0
	o := pinnedGitlab
	t.Cleanup(func() { pinnedGitlab = o })
	pinnedGitlab = func(git.Repo, string, git.MRPresentation) git.LandStrategy {
		builds++
		return func(string, string) (string, error) { *pushed++; return "", &git.LandPending{MR: 7} }
	}
	err := OpenApprovalMR(openCheckpoint(), g.Bead("ws-appr"), true)
	if err == nil || !strings.Contains(err.Error(), "moved") {
		t.Errorf("OpenApprovalMR = %v, want a moved-branch refusal", err)
	}
	if builds != 0 || *pushed != 0 {
		t.Errorf("strategy built %d times, pushed %d, want neither", builds, *pushed)
	}
}

// An unrelated open Critique does not absorb the foreign-tip hold: its own Critique is filed,
// keyed on the tip, and a second call files no more.
func TestForeignHoldIsFiledBesideAnUnrelatedOpenCritique(t *testing.T) {
	other := bd.Bead{ID: "ws-other", Kind: contract.KindCritique, Status: "open", Parent: "ws-cp", Title: "a review finding", Description: "plain finding\n"}
	seedLandingRig(t, &jinbeSeamRec{head: "cafef00d"}, openLanding("cafef00d"), openCheckpoint(), other)
	for i := 0; i < 2; i++ {
		if err := holdForeign("ws-land", bd.UnderClaim("ws-land"), openCheckpoint(), "cafef00d", "checkpoint/ws-cp", foreignErr("f0e1d2")); err != nil {
			t.Fatal(err)
		}
	}
	keyed := 0
	for _, c := range childrenOf(t, contract.KindCritique) {
		if hasBodyLine(c.Description, foreignLine("f0e1d2")) {
			keyed++
		}
	}
	if keyed != 1 {
		t.Errorf("%d Critiques carry the foreign tip, want exactly one", keyed)
	}
}
