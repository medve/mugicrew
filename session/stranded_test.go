package session

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contexts/contextstest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/nami"
	"jayulabs.org/mugicrew/route"
)

func TestNestedChartConflictAfterMerge(t *testing.T) {
	for _, mode := range []string{"merged before", "merged during", "different", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			ws, dir := contextstest.Workspace(t)
			remote := t.TempDir()
			run := func(dir string, args ...string) string { return contextstest.Git(t, dir, args...) }
			run(ws, "clone", "-q", dir, remote)
			run(dir, "remote", "add", "origin", remote)
			strategy, verb := git.LandStrategyName, integrateIn
			t.Cleanup(func() { git.LandStrategyName, integrateIn = strategy, verb })
			git.LandStrategyName = func() (string, error) { return git.LandStrategyGitlab, nil }
			defer git.SetGraphID("ours")()
			chart := bd.Bead{ID: "ws-chart", Kind: contract.KindChart, Status: "open", Labels: []string{contextstest.Label}}
			base := run(dir, "rev-parse", "HEAD")
			run(dir, "switch", "-qc", "chart/ws-chart")
			run(dir, "commit", "--allow-empty", "-qm", "original")
			tip := run(dir, "rev-parse", "HEAD")
			b := bd.Bead{ID: "mc-b", Parent: chart.ID, Kind: contract.KindChartConflict, Status: "open",
				Description: nami.ChartConflictBody(chart.ID, base, tip, nami.ConflictRebase, nil)}
			graph := bdtest.New(t, chart, b)
			run(dir, "switch", "-qc", git.EffortBranch(b.ID), base)
			id := "ours"
			if mode == "foreign" {
				id = "elsewhere"
			}
			land := func() {
				run(remote, "commit", "--allow-empty", "-qm", "merge\n\nTip: "+tip+"\nChart: ws-chart\nGraph: "+id)
			}
			if mode == "merged before" {
				land()
			}
			if mode == "different" {
				projecttest.WriteFile(t, dir+"/unique", "keep")
				projecttest.Commit(t, dir)
			} else {
				run(dir, "commit", "--allow-empty", "-qm", "resolved")
			}
			if mode != "merged before" {
				land()
			}
			children := ProbeChildren(ws)
			if len(children) != 1 {
				t.Fatalf("expected one nested checkout, got %d", len(children))
			}
			kid := children[0]
			integrateIn = func(_ string, w io.Writer) int { return IntegrateIn(kid, b, eventlog.ByBackstop, w) }
			var out strings.Builder
			rc := IntegrateIn(kid, b, eventlog.ByAgent, &out)
			if mode == "foreign" {
				if rc != ExitTransient || !graph.Bead(b.ID).Open() {
					t.Fatal(rc, out.String())
				}
				return
			}
			if rc != ExitLanded {
				t.Fatal(rc, out.String())
			}
			stranded, kept := Backstop(b, ws, false, func() {}, &out, liveHold())
			signals, err := bd.SignalsFrom(b.ID)
			if err != nil || stranded || !kept || !kid.Main.HasBranch(git.EffortBranch(b.ID)) || graph.Bead(b.ID).Open() {
				t.Fatal(stranded, kept, err, out.String())
			}
			if mode == "different" {
				if len(signals) != 1 || graph.Bead(b.ID).CloseReason != bd.CarriedByReason(signals[0].ID) {
					t.Fatal("unique work lost", signals)
				}
			} else if len(signals) != 0 || graph.Bead(b.ID).CloseReason != bd.ContainerLandedReason {
				t.Fatal("redundant repair for identical tree")
			}
			refs, err := kid.Main.EffortRefs()
			if err != nil {
				t.Fatal(err)
			}
			if n, err := bd.OpenChildren(chart.ID, refs); err != nil || n != 0 {
				t.Fatalf("landed Chart still blocked: %d, %v", n, err)
			}
		})
	}
}

func TestNestedConflictAfterMerge(t *testing.T) {
	dir, linked := projecttest.Worktrees(t, func(d string) { projecttest.WriteFile(t, d+"/wallet", "original") })
	repo := git.Repo(dir)
	sha := func(ref string) string {
		t.Helper()
		s, e := repo.Head(ref)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	base := sha("HEAD")
	projecttest.WriteFile(t, dir+"/other", "mainline")
	projecttest.Git(t, dir, "add", ".")
	projecttest.Git(t, dir, "-c", "user.name=fixture", "-c", "user.email=test@example.org", "commit", "-qm", "merge\n\nTip: "+base)
	landed := sha("HEAD")
	projecttest.Git(t, dir, "switch", "-qc", "effort/mc-b")
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Title: "billing"}
	l := bd.Bead{ID: "land", Parent: cp.ID, Kind: contract.KindLanding, Status: "open"}
	b := bd.Bead{ID: "mc-b", Kind: contract.KindConflict, Parent: cp.ID, Status: "open", Description: git.TipPin(base)}
	graph := bdtest.New(t, cp, l, b)
	check := func(want string) {
		t.Helper()
		got, e := conflictOwner(b, repo, landed)
		if e != nil || got != want {
			t.Fatalf("owner %q, %v; want %q", got, e, want)
		}
	}
	check(bd.ContainerLandedReason)
	// Only a pinned rebase with the same tree may retire a Chart Conflict.
	chart := b
	chart.Kind = contract.KindChartConflict
	checkChartOpen := func(body string) {
		t.Helper()
		chart.Description = body
		if got, err := conflictOwner(chart, repo, landed); err != nil || got != "" {
			t.Fatalf("unexpected Chart owner for %q: %q, %v", body, got, err)
		}
	}
	for _, variant := range []string{"", nami.ConflictReplay, nami.ConflictSweep, nami.ConflictRequested, nami.ConflictNumberClash, nami.ConflictGateFailed} {
		checkChartOpen(git.TipPin(base) + "\nvariant: " + variant)
	}
	checkChartOpen("variant: rebase-conflict")
	projecttest.WriteFile(t, dir+"/wallet", "test")
	projecttest.Commit(t, dir)
	projecttest.WriteFile(t, linked+"/wallet", "test")
	projecttest.WriteFile(t, linked+"/extra", "also carried")
	projecttest.Commit(t, linked)
	projecttest.Git(t, linked, "branch", "checkpoint/ws-cp")
	check(bd.CarriedByReason(cp.ID))
	l.Status = "closed"
	graph.Seed(l)
	check("")
	sig := bd.Bead{ID: "sg", Title: nami.StalePinTitle(cp), Kind: contract.KindSignal, Status: "open", Description: "Landed Tip: " + base + "\nHead: " + sha("checkpoint/ws-cp")}
	graph.Seed(sig)
	if err := graph.AddEdge(sig.ID, l.ID, "discovered-from"); err != nil {
		t.Fatal(err)
	}
	check(bd.CarriedByReason(sig.ID))
	checkChartOpen(git.TipPin(sha("HEAD")) + "\nvariant: rebase-conflict")
	sig = graph.Bead(sig.ID)
	sig.Description = "Landed Tip: " + landed + "\nHead: " + sha("checkpoint/ws-cp")
	l.Status = "open"
	graph.Seed(sig, l)
	check("")
	sig.Description = "Landed Tip: " + base + "\nHead: " + sha("checkpoint/ws-cp")
	graph.Seed(sig)
	check(bd.CarriedByReason(sig.ID))
	projecttest.WriteFile(t, dir+"/more", "unique")
	projecttest.Commit(t, dir)
	check("")
	// A new file absent from the existing carrier must survive exactly once.
	prev := landedFacts
	t.Cleanup(func() { landedFacts = prev })
	landedFacts = func(b bd.Bead, _ *Child) (strandedInfo, error) {
		return strandedInfo{Landed: landed, Title: "unowned change", Body: "keep effort/mc-b"}, nil
	}
	for range 2 {
		if _, _, _, err := carryStranded(b, &Child{Main: repo}, liveHold()); err != nil {
			t.Fatal(err)
		}
	}
	signals, err := bd.SignalsFrom(b.ID)
	if err != nil || len(signals) != 1 || graph.Bead(b.ID).CloseReason != bd.CarriedByReason(signals[0].ID) {
		t.Fatalf("offshoots %v, %v", signals, err)
	}
}

// A landed-refused child's stranded-commits Signal names the range a reader can
// diff: squash mode from the container ref now (the landed squash's Tip: when
// the ref is gone), replace mode from the child's Base: pin; a nested effort
// names its Dir. The landing sha is the mainline trailer's, never the branch's.
func TestStrandedSignal(t *testing.T) {
	reads := landedReads{
		landedBase: func(trailer string) (string, error) {
			if trailer != "Checkpoint: mc-cp" {
				t.Errorf("trailer = %q", trailer)
			}
			return "land123", nil
		},
		head: func(ref string) (string, error) {
			if ref == "refs/heads/checkpoint/mc-cp" {
				return "head456", nil
			}
			return "", git.ErrMissingRef
		},
		landedTip: func(sha string) (string, bool) { return "tip789", sha == "land123" },
	}
	build := bd.Bead{ID: "mc-b", Title: "Do it", Kind: contract.KindBuild, Parent: "mc-cp"}
	crit := bd.Bead{ID: "mc-c", Title: "Fix it", Kind: contract.KindCritique, Parent: "mc-cp",
		Description: "Base: base111\nTip: tip222\n"}
	gone := reads
	gone.head = func(string) (string, error) { return "", git.ErrMissingRef }
	failing := reads
	failing.head = func(string) (string, error) { return "", errors.New("boom") }

	cases := []struct {
		name  string
		b     bd.Bead
		dir   string
		reads landedReads
		want  []string
		err   bool
	}{
		{"squash", build, "", reads, []string{
			"Do it: commits stranded after mc-cp landed",
			"mc-b (Do it) was open when mc-cp landed at land123; its integrate was refused.\n",
			"Landed: land123\n", "Branch: effort/mc-b\n", "Range: head456..effort/mc-b\n",
			"Fix: these commits are not on mainline. Land them as new work.\n"}, false},
		{"squash, ref missing", build, "", gone, []string{"Range: tip789..effort/mc-b\n"}, false},
		{"squash, ref missing, no Tip:", build, "", landedReads{reads.landedBase, gone.head, func(string) (string, bool) { return "", false }}, nil, true},
		{"squash, head read fails", build, "", failing, nil, true},
		{"replace", crit, "", reads, []string{"Range: base111..effort/mc-c\n", "Landed: land123\n"}, false},
		{"replace without Base:", bd.Bead{ID: "mc-c", Kind: contract.KindConflict, Parent: "mc-cp", Description: "Tip: t\n"}, "", reads, nil, true},
		{"nested", build, "svc", reads, []string{"Repo: svc\nLanded: land123\n"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := route.Route(c.b)
			if err != nil {
				t.Fatal(err)
			}
			s, err := strandedSignal(c.b, d, c.dir, c.reads)
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error %v", err, c.err)
			}
			for _, w := range c.want {
				if !strings.Contains(s.Title+"\n"+s.Body, w) {
					t.Errorf("missing %q in title %q body:\n%s", w, s.Title, s.Body)
				}
			}
			if c.dir == "" && strings.Contains(s.Body, "Repo:") {
				t.Errorf("non-nested body names a Repo:\n%s", s.Body)
			}
		})
	}
}

// settle releases an in_progress Initiative; closed and open ones, and in_progress
// Errand, Surgery and Discussion, are left alone (Spec mc-so2z FR8, FR9).
func TestSettleInitiativeClaim(t *testing.T) {
	for _, tc := range []struct {
		kind    contract.Kind
		status  string
		release bool
	}{
		{contract.KindInitiative, "in_progress", true},
		{contract.KindInitiative, "closed", false},
		{contract.KindInitiative, "open", false},
		{contract.KindErrand, "in_progress", false},
		{contract.KindSurgery, "in_progress", false},
		{contract.KindDiscussion, "in_progress", false},
		{contract.KindCheckup, "in_progress", false},
	} {
		t.Run(string(tc.kind)+"/"+tc.status, func(t *testing.T) {
			b := bd.Bead{ID: "b", Kind: tc.kind, Status: tc.status}
			if tc.status == "in_progress" {
				b = bdtest.Claimed(b)
			}
			g := bdtest.New(t, b)
			if _, err := settle("b"); err != nil {
				t.Fatalf("settle: %v", err)
			}
			if released := slices.Contains(g.Calls(), "Unclaim b"); released != tc.release {
				t.Errorf("released = %v, want released %v", released, tc.release)
			}
		})
	}
}
