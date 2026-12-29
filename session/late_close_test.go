package session

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contexts/contextstest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
)

func TestBackstopLateClosedChartEffort(t *testing.T) {
	for _, tc := range []struct {
		name      string
		nested    bool
		change    string
		attempts  int
		wantClean bool
		wantHeld  bool
	}{
		{name: "verified effort", wantClean: true},
		{name: "verified nested effort", nested: true, wantClean: true},
		{name: "missing cut", change: "cut", attempts: 1},
		{name: "switched effort", change: "other", wantHeld: true},
		{name: "detached unpublished commit", change: "detached", wantHeld: true},
		{name: "dirty nested effort", nested: true, change: "child", wantHeld: true},
		{name: "dirty nested host", nested: true, change: "host", wantHeld: true},
		{name: "unpublished nested host commit", nested: true, change: "host-commit", wantHeld: true},
		{name: "unreadable nested effort", nested: true, change: "admin", wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
				t.Setenv(k+"_NAME", "test")
				t.Setenv(k+"_EMAIL", "test@example.invalid")
			}
			ws, childRepo := contextstest.Workspace(t)
			chart := bd.Bead{ID: "ch", Kind: contract.KindChart, Status: "open", Container: true}
			leaf := bd.Bead{ID: "mc-b", Kind: contract.KindGrilling, Parent: chart.ID, Status: "in_progress", Title: "Confirm the mechanism"}
			repo := ws
			if tc.nested {
				chart.Labels = []string{"context:kid"}
				repo = childRepo
			}
			g := bdtest.New(t, chart, leaf)
			run := func(dir string, args ...string) string { return contextstest.Git(t, dir, args...) }
			run(repo, "branch", "chart/ch")
			d, err := route.Route(leaf)
			if err != nil {
				t.Fatal(err)
			}
			wt, teardown, err := CutTree(leaf.ID, d)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(teardown)
			tree := wt
			if tc.nested {
				tree = filepath.Join(wt, "kid")
			}
			write := func(dir, file string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, file), []byte("verified mechanism\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write(tree, "receipt.txt")
			run(tree, "add", "receipt.txt")
			run(tree, "commit", "-qm", "record evidence")
			kid := Child{Repo: git.Repo(tree), Main: git.Repo(repo)}
			var output bytes.Buffer
			if rc := IntegrateIn(kid, leaf, eventlog.ByAgent, &output); rc != ExitIntegrated {
				t.Fatalf("agent integrate exited %d: %s", rc, &output)
			}
			if text := run(repo, "show", "chart/ch:receipt.txt"); text != "verified mechanism" {
				t.Fatalf("the Chart does not contain the proved change: %q", text)
			}
			g.Mutate(leaf.ID, func(b *bd.Bead) { b.Status, b.CloseReason = "closed", "answered: mechanism confirmed" })
			g.Mutate(chart.ID, func(b *bd.Bead) { b.Status, b.CloseReason = "closed", bd.SpeccedReason+" spec" })
			run(repo, "branch", "-D", "chart/ch")
			switch tc.change {
			case "cut":
				run(repo, "update-ref", "-d", git.CutRef(leaf.ID))
			case "other":
				run(tree, "checkout", "-qb", "effort/other")
			case "detached":
				run(tree, "checkout", "-q", "--detach")
				run(tree, "commit", "--allow-empty", "-qm", "unpublished change")
			case "child":
				write(tree, "additional.txt")
			case "host":
				write(wt, "additional.txt")
			case "host-commit":
				run(wt, "commit", "--allow-empty", "-qm", "unpublished host change")
			case "admin":
				admin := filepath.Join(tree, ".git")
				if err := os.Rename(admin, admin+".saved"); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = os.Rename(admin+".saved", admin) }()
			}
			var attempts int
			swapSeam(t, &integrateIn, func(_ string, out io.Writer) int {
				attempts++
				return IntegrateIn(kid, leaf, eventlog.ByBackstop, out)
			})
			stranded, kept := Backstop(g.Bead(leaf.ID), wt, false, teardown, &output, liveHold())
			if attempts != tc.attempts || kept == tc.wantClean || stranded != tc.wantHeld {
				t.Fatalf("attempts=%d kept=%v stranded=%v: %s", attempts, kept, stranded, &output)
			}
			b := g.Bead(leaf.ID)
			if (b.Status == "closed") != tc.wantClean || bd.PausedBy(b, bd.PausedIntegrateConflict) != tc.wantHeld {
				t.Fatalf("late exit left %s, reason %q, labels %v", b.Status, b.CloseReason, b.Labels)
			}
			if _, err := os.Stat(wt); (tc.wantHeld && err != nil) || (!tc.wantHeld && !os.IsNotExist(err)) {
				t.Fatalf("worktree retention does not match hold: %v", err)
			}
			if _, err := git.Repo(repo).Head(git.EffortBranch(leaf.ID)); (err != nil) != tc.wantClean {
				t.Fatalf("effort ref retention does not match proof: %v", err)
			}
		})
	}
}
