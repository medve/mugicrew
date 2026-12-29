package jinbe

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/forge"
	"jayulabs.org/mugicrew/git"
)

func TestChartPipelineRecovery(t *testing.T) {
	for _, tc := range []string{
		"merged results", "branch", "paused", "ancestor hold", "outside scope", "off",
		"current", "red", "missing", "stale main", "read error", "moved", "train", "armed",
		"review", "infra", "repeat", "concurrent request", "matching request", "human request",
		"late landing hold", "late chart hold", "late ancestor hold", "late blocker", "late policy withdrawal",
		"late review", "late used allowance",
	} {
		t.Run(tc, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := exec.Command("git", "init", "-q").Run(); err != nil {
				t.Fatal(err)
			}
			config := "[progression]\nenabled=true\nroutine=true\nauto_rebase=true\n"
			if tc == "outside scope" {
				config += "initiatives=['other']\n"
			}
			if tc != "off" {
				if err := os.Mkdir(".mugicrew", 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(".mugicrew/config.toml", []byte(config), 0600); err != nil {
					t.Fatal(err)
				}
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
				case "red":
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
			withdrawPolicy := func() {
				t.Helper()
				if err := os.WriteFile(".mugicrew/config.toml", []byte("[progression]\nenabled=false\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			concurrent = func() {
				switch tc {
				case "concurrent request":
					g.Seed(bd.Bead{ID: "ws-prev", Parent: cp.ID, Kind: contract.KindChartConflict, Status: "open", Description: "Base: base\nTip: cafef00d\nvariant: requested"})
					withdrawPolicy()
				case "late landing hold":
					g.Mutate(l.ID, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
				case "late chart hold":
					g.Mutate(cp.ID, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
				case "late ancestor hold":
					g.Mutate(parent.ID, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:manual") })
				case "late blocker":
					g.Seed(bd.Bead{ID: "ws-blocker", Kind: contract.KindSignal, Status: "open"})
					if err := g.AddEdge(cp.ID, "ws-blocker", "blocks"); err != nil {
						t.Fatal(err)
					}
				case "late policy withdrawal":
					withdrawPolicy()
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
				if len(holds) != 0 || len(kids) != 1 || kids[0].ID != "ws-prev" || g.Bead(l.ID).Open() {
					t.Fatalf("existing request blocked or replaced: %v %v", holds, kids)
				}
				return
			}
			if tc == "merged results" || tc == "branch" {
				if len(holds) != 0 || len(kids) != 1 || g.Bead(l.ID).Open() {
					t.Fatalf("holds %v conflicts %v", holds, kids)
				}
				wantInOrder(t, kids[0].Description, "Base: base", "Tip: cafef00d", "variant: requested", "Automatic CI rebase: !7", "Pipeline: 42")
				if ok, err := rebaseFailedChart(l, cp, legs{}, "base", mr, nil); err != nil || !ok || reads != 1 {
					t.Fatalf("replay: %v %v reads=%d", ok, err, reads)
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
