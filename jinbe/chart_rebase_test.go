package jinbe

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/forge"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/rebase"
)

func TestChartPipelineRecovery(t *testing.T) {
	for _, tc := range []string{
		"merged results", "branch", "paused", "ancestor hold", "outside scope", "off",
		"current", "red", "missing", "stale main", "read error", "moved", "train", "armed",
		"review", "infra", "repeat", "concurrent request", "matching request", "human request",
		"late landing hold", "late chart hold", "late ancestor hold", "late blocker", "late policy withdrawal",
		"late review", "late used allowance",
		"late review closes landing", "late review closes during graph read", "late landing hold with red target",
		"workspace policy disabled", "workspace policy withdrawn", "local policy withdrawn",
	} {
		t.Run(tc, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			run := func(args ...string) {
				t.Helper()
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			run("init", "-q")
			writePolicy := func(path, config string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(config), 0600); err != nil {
					t.Fatal(err)
				}
			}
			shared := cfglayer.SharedPath(root)
			const disabled = "[progression]\nenabled=false\n"
			config := "[progression]\nenabled=true\nroutine=true\nauto_rebase=true\n"
			if tc == "outside scope" {
				config += "initiatives=['other']\n"
			}
			if tc != "off" {
				writePolicy(shared, config)
			}
			switch tc {
			case "workspace policy disabled", "workspace policy withdrawn", "local policy withdrawn":
				run("add", shared)
				run("-c", "user.email=t@e.com", "-c", "user.name=t", "commit", "-qm", "Chart policy")
				wt := filepath.Join(t.TempDir(), "chart")
				run("worktree", "add", "-q", "--detach", wt, "HEAD")
				t.Chdir(wt)
			}
			local := cfglayer.LocalPath(root)
			switch tc {
			case "workspace policy disabled":
				writePolicy(shared, disabled)
			case "local policy withdrawn":
				writePolicy(shared, disabled)
				writePolicy(local, config)
			}
			old, orig := chartMainPipeline, chartMergeBase
			t.Cleanup(func() { chartMainPipeline, chartMergeBase = old, orig })
			chartMergeBase = func(git.Repo, string, string) (string, error) {
				if tc == "current" {
					return "base", nil
				}
				return "old", nil
			}
			reads := 0
			var concurrent func()
			chartMainPipeline = func(forge.Project) (*forge.Pipeline, error) {
				reads++
				if concurrent != nil {
					concurrent()
				}
				m := &forge.Pipeline{Status: "success", Ref: "master", SHA: "base"}
				switch tc {
				case "stale main":
					m.SHA = "old"
				case "red", "late landing hold with red target":
					m.Status = "failed"
				case "missing":
					return nil, nil
				case "read error":
					return nil, errors.New("unavailable")
				}
				return m, nil
			}
			l := openLanding("cafef00d")
			l.Description += "\nMR: !7\n"
			if tc == "branch" {
				l.Description += "Checked: base\n"
			} else {
				l.Description += "Retried: pipeline 42\n"
			}
			cp := bd.Bead{ID: "ws-cp", Kind: contract.KindChart, Title: "Research", Status: "in_progress", Parent: "ws-root"}
			parent := bd.Bead{ID: "ws-root", Kind: contract.KindInitiative, Status: "open"}
			if tc == "paused" {
				cp.Labels = []string{"paused:manual"}
			}
			if tc == "ancestor hold" {
				parent.Labels = []string{"paused:manual"}
			}
			job := forge.Job{ID: 5, Name: "scan", FailureReason: "script_failure"}
			if tc == "infra" {
				job.FailureReason = "runner_system_failure"
			}
			r := &jinbeSeamRec{head: "cafef00d", jobs: []forge.Job{job}}
			g := seedLandingRig(t, r, l, cp, parent)
			manualID := "ws-prev"
			closeLanding := func() {
				t.Helper()
				if err := bd.Close(l.ID, "obsolete: review comment"); err != nil {
					t.Fatal(err)
				}
			}
			concurrent = func() {
				switch tc {
				case "concurrent request":
					s := rebase.Real
					s.Repo = func(bd.Bead) (git.Repo, string) { return "", "" }
					s.HasBranch = func(git.Repo, string) bool { return true }
					s.Strategy = func() (string, error) { return git.LandStrategyLocal, nil }
					s.Landed = func(git.Repo, string) (bool, error) { return false, nil }
					s.Base = func(git.Repo) (string, error) { return "base", nil }
					s.Head = func(git.Repo, string) (string, error) { return "cafef00d", nil }
					s.IsAncestor = func(git.Repo, string, string) bool { return false }
					out, err := rebase.Request(s, cp.ID)
					if err != nil || out.Result != rebase.Filed {
						t.Fatalf("manual request: %+v, %v", out, err)
					}
					manualID = out.ID
					writePolicy(shared, disabled)
				case "late landing hold", "late landing hold with red target":
					g.Mutate(l.ID, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
				case "late review closes landing":
					closeLanding()
				case "late review closes during graph read":
					review := bd.Bead{ID: "ws-review", Parent: cp.ID, Kind: contract.KindForgeReview, Status: "open"}
					g.Seed(review)
					t.Cleanup(bd.Use(&closeOnChildRead{Core: g, parent: cp.ID, close: func() {
						closeLanding()
						if err := bd.Close(review.ID, "completed: changed Chart"); err != nil {
							t.Fatal(err)
						}
					}}))
				case "late chart hold":
					g.Mutate(cp.ID, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
				case "late ancestor hold":
					g.Mutate(parent.ID, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
				case "late blocker":
					g.Seed(bd.Bead{ID: "ws-blocker", Kind: contract.KindSignal, Status: "open"})
					if err := g.AddEdge(cp.ID, "ws-blocker", "blocks"); err != nil {
						t.Fatal(err)
					}
				case "late policy withdrawal", "workspace policy withdrawn":
					writePolicy(shared, disabled)
				case "local policy withdrawn":
					writePolicy(local, disabled)
				case "late review":
					g.Seed(bd.Bead{ID: "ws-review", Parent: cp.ID, Kind: contract.KindForgeReview, Status: "open"})
				case "late used allowance":
					g.Seed(bd.Bead{ID: "ws-prev", Parent: cp.ID, Kind: contract.KindChartConflict, Status: "closed", Description: "Automatic CI rebase: !7\nLanding: ws-old\n"})
				}
			}
			if tc == "review" {
				g.Seed(bd.Bead{ID: "ws-review", Parent: cp.ID, Kind: contract.KindForgeReview, Status: "open"})
			}
			if tc == "repeat" || tc == "human request" || tc == "matching request" {
				k := bd.Bead{ID: "ws-prev", Parent: cp.ID, Kind: contract.KindChartConflict, Status: "open"}
				if tc == "matching request" {
					k.Description = "Base: base\nTip: cafef00d\nvariant: requested"
				}
				if tc == "repeat" {
					k.Status = "closed"
					k.Description = "Automatic CI rebase: !7\nLanding: ws-old\n"
				}
				g.Seed(k)
			}
			pl := forge.Pipeline{ID: 42, Status: "failed", Ref: "refs/merge-requests/7/merge"}
			if tc == "train" {
				pl.Ref = "refs/merge-requests/7/train"
			}
			if tc == "branch" {
				pl.Ref = "chart/x"
			}
			mr := &forge.MR{IID: 7, SHA: "cafef00d", TargetBranch: "master", HeadPipeline: &pl, AutoMerge: tc == "armed"}
			if tc == "moved" {
				mr.SHA = "other"
			}
			if tc == "branch" {
				mr.State, mr.UserNotesCount, pl.SHA = forge.StateOpened, 1, mr.SHA
				r.mr = mr
				r.discussions = []forge.Discussion{thread(disc1, note(11, 5, "fix"))}
				tick := func() {
					t.Helper()
					if _, err := mirrorMR(g.Bead(l.ID), cp, "chart/ws-cp", "", legs{}, "base"); err != nil {
						t.Fatal(err)
					}
				}
				tick()
				reviews := spawnedReviews(t)
				if len(reviews) != 1 || len(r.retries) != 0 || reads != 0 {
					t.Fatalf("first poll: reviews %d, retries %v, target reads %d", len(reviews), r.retries, reads)
				}
				tick()
				if len(r.retries) != 1 || r.retries[0] != pl.ID || reads != 0 {
					t.Fatalf("second poll: retries %v, target reads %d", r.retries, reads)
				}
				g.Mutate(reviews[0].ID, func(b *bd.Bead) {
					b.Status = "closed"
					b.Description += "\nAwarded: 0\n"
				})
				tick()
			} else if _, err := pipelineFailed(g.Bead(l.ID), cp, legs{}, "base", mr); tc == "read error" {
				if err == nil || len(holdsOn(t, cp.ID)) != 0 || !g.Bead(l.ID).Open() {
					t.Fatalf("expected recoverable read error, got %v", err)
				}
				return
			} else if err != nil {
				t.Fatal(err)
			}
			holds := holdsOn(t, cp.ID)
			kids, err := bd.OpenChildrenOfKindBeads(cp.ID, contract.KindChartConflict)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "matching request" || tc == "concurrent request" {
				if len(holds) != 0 || len(kids) != 1 || kids[0].ID != manualID || g.Bead(l.ID).Open() {
					t.Fatalf("existing request blocked or replaced: %v %v", holds, kids)
				}
				if len(kids[0].DiscoveredFrom) != 0 || strings.Contains(kids[0].Description, "Automatic CI rebase:") {
					t.Fatalf("manual request acquired automatic provenance: %+v", kids[0])
				}
				return
			}
			if tc == "merged results" || tc == "branch" {
				if len(holds) != 0 || len(kids) != 1 || g.Bead(l.ID).Open() {
					t.Fatalf("holds %v conflicts %v", holds, kids)
				}
				wantInOrder(t, kids[0].Description, "Base: base", "Tip: cafef00d", "variant: requested", "Automatic CI rebase: !7", "Pipeline: 42")
				if outcome, err := rebaseFailedChart(l, cp, legs{}, "base", mr, nil); err != nil || outcome != chartRebaseHandled || reads != 1 {
					t.Fatalf("replay: %v %v reads=%d", outcome, err, reads)
				}
				if tc == "merged results" {
					g.Mutate(kids[0].ID, func(b *bd.Bead) { b.Status = "closed" })
					next := openLanding("newtip")
					next.ID = "ws-next-land"
					next.Description += "\nMR: !7\nRetried: pipeline 43\n"
					g.Seed(bdtest.Claimed(next))
					mr.SHA, pl.ID = "newtip", 43
					if _, err := pipelineFailed(g.Bead(next.ID), cp, legs{}, "newbase", mr); err != nil {
						t.Fatal(err)
					}
					all, err := bd.ChildrenOfKind(cp.ID, contract.KindChartConflict)
					if err != nil || len(all) != 1 || all[0].ID != kids[0].ID || reads != 1 || len(holdsOn(t, cp.ID)) != 1 {
						t.Fatalf("second failure after the target moved: requests %v, reads %d, err %v", all, reads, err)
					}
				}
				return
			}
			switch tc {
			case "late landing hold", "late landing hold with red target", "late review closes landing", "late review closes during graph read":
				fresh := g.Bead(l.ID)
				if strings.HasPrefix(tc, "late review closes") {
					if fresh.Open() || fresh.CloseReason != "obsolete: review comment" {
						t.Fatalf("review close was changed: %+v", fresh)
					}
				} else if !fresh.Open() || !bd.PausedBy(fresh, bd.PausedManual) {
					t.Fatalf("paused Landing did not stay open: %+v", fresh)
				}
				if reads != 1 || len(holds) > 0 || len(kids) > 0 {
					t.Fatalf("inactive Landing: reads %d, holds %v, conflicts %v", reads, holds, kids)
				}
				return
			case "workspace policy disabled":
				if reads != 0 {
					t.Fatalf("checked the target with no workspace grant: %d reads", reads)
				}
			case "workspace policy withdrawn", "local policy withdrawn":
				if reads != 1 {
					t.Fatalf("expected withdrawal during target check: %d reads", reads)
				}
			}
			wantHolds := 1
			if tc == "late blocker" {
				wantHolds++
			}
			if len(holds) != wantHolds || len(kids) > 0 && (tc != "human request" || kids[0].ID != "ws-prev") {
				t.Fatalf("holds %v conflicts %v", holds, kids)
			}
			if strings.HasPrefix(tc, "late ") && reads != 1 {
				t.Fatalf("expected the mutation during the target read, got %d reads", reads)
			}
			if tc == "infra" && (!strings.Contains(holds[0].Description, infraErrandLead) || reads != 0) {
				t.Fatal("infra routing changed")
			}
		})
	}
}

type closeOnChildRead struct {
	bd.Core
	parent string
	close  func()
}

func (s *closeOnChildRead) List(q bd.Query) ([]bd.Bead, error) {
	if q.Parent == s.parent && s.close != nil {
		s.close()
		s.close = nil
	}
	return s.Core.List(q)
}
