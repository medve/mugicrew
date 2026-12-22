package franky

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/zoro"
)

func TestPrepareBranchBeforeRewrite(t *testing.T) {
	for _, kind := range []string{"ordinary", "repin", "stale", "unchanged", "conflict", "pinned", "tip-only", "moved", "unexpected", "retained"} {
		t.Run(kind, func(t *testing.T) {
			ctxRepo(t, "")
			g := func(args ...string) string {
				out, e := exec.Command("git", args...).CombinedOutput()
				if e != nil {
					t.Fatalf("%v %v %s", args, e, out)
				}
				return strings.TrimSpace(string(out))
			}
			g("config", "user.name", "test")
			g("config", "user.email", "test@example.org")
			g("add", ".mugicrew/config.toml")
			g("symbolic-ref", "HEAD", "refs/heads/main")
			g("commit", "--allow-empty", "-qm", "old")
			old := g("rev-parse", "HEAD")
			if err := os.WriteFile("base.txt", []byte("upstream"), 0644); err != nil {
				t.Fatal(err)
			}
			g("add", "base.txt")
			g("commit", "-qm", "new")
			base := g("rev-parse", "HEAD")
			g("switch", "-qc", "effort/ws-build", old)
			worker := "worker.txt"
			if kind == "conflict" {
				worker = "base.txt"
			}
			if err := os.WriteFile(worker, []byte("work"), 0644); err != nil {
				t.Fatal(err)
			}
			g("add", worker)
			g("commit", "-qm", "work")
			tip := g("rev-parse", "HEAD")
			cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: "ws-spec", Container: true}
			spec := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Labels: []string{"context:caselaw-corpus"}}
			b := bd.Bead{ID: "ws-build", Kind: contract.KindCritique, Parent: cp.ID, Status: "open"}
			switch kind {
			case "pinned", "repin", "stale":
				b.Description = "Tip: " + tip + "\nBase: " + base
				g("branch", "checkpoint/ws-cp", tip)
			case "ordinary", "conflict":
				g("branch", "checkpoint/ws-cp", base)
			default:
				g("branch", "checkpoint/ws-cp", old)
				if kind == "tip-only" {
					b.Description = "Tip: " + old
				}
			}
			if kind == "retained" {
				b.Kind = contract.KindBuild
				b.Description = "Tip: " + tip + "\nBase: " + base
				cp.CausedBy = ""
				f := bdtest.New(t, cp, bdtest.Claimed(b))
				g("merge", "--no-edit", base)
				head := g("rev-parse", "HEAD")
				h := &recordingHarness{}
				err := runImplement(stubCtx{h}, b)
				if err == nil || len(h.invs) != 0 || !bd.PausedBy(f.Bead(b.ID), bd.PausedBehindMainline) || g("rev-parse", "HEAD") != head || g("rev-parse", "checkpoint/ws-cp") != old {
					t.Fatal("expected checkpoint rebase before starting a worker", err)
				}
				return
			}
			a := bd.AdoptedPlan{Base: old, Rows: "Acceptance IDs: AC1\nVerify AC1 | local | pass SQL test", Methods: true}
			a.Digest = a.DigestFor(cp.ID, spec)
			raw, _ := json.Marshal(a)
			cp.Metadata = bd.Meta{bd.Adoption: raw}
			f := bdtest.New(t, spec, cp, bdtest.Claimed(b))
			h := &recordingHarness{}
			w := buildAttempt{started: b, specID: spec.ID}
			if kind == "repin" {
				next := g("commit-tree", g("rev-parse", "HEAD^{tree}"), "-p", tip, "-m", "sibling")
				g("branch", "-f", "checkpoint/ws-cp", next)
				err := w.prepareBranch()
				cur := f.Bead(b.ID)
				if pin, _ := git.ParseTip(cur.Description); err == nil || pin != next || bd.Paused(cur) || len(h.invs) != 0 {
					t.Fatal("expected clean re-pin", err, cur.Description)
				}
				return
			}
			err := w.prepareBranch()
			if kind == "conflict" {
				if err == nil || !bd.PausedBy(f.Bead(b.ID), bd.PausedNotBuilt) || len(h.invs) != 0 || g("rev-parse", "HEAD") != tip || g("status", "--porcelain") != "" {
					t.Fatal("conflict must preserve work before review", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			w.scope = verificationScope(b, cp, spec)
			switch kind {
			case "pinned", "stale":
				if g("rev-parse", "HEAD") != tip || w.base != base || len(h.invs) != 0 {
					t.Fatal("expected pinned target without a plan review")
				}
				g("rebase", base)
				if kind == "stale" {
					g("branch", "-f", "checkpoint/ws-cp", base)
				}
			case "unchanged", "tip-only":
				if len(h.invs) != 0 {
					t.Fatal("unnecessary adoption")
				}
			case "moved":
				g("branch", "-f", "checkpoint/ws-cp", base)
				g("merge", "--no-edit", base)
			case "unexpected":
				g("merge", "--no-edit", base)
			}
			reported := g("rev-parse", "HEAD")
			err = w.completeBuild(stubCtx{h}, f.Bead(b.ID), strings.ReplaceAll(verifiedLine(""), verifiedHead, reported))
			if kind == "stale" {
				cur := f.Bead(b.ID)
				if err == nil || !bd.PausedBy(cur, bd.PausedNotBuilt) || cur.HasLabel(bd.VerificationRetryUsedLabel) || g("rev-parse", "HEAD") != reported {
					t.Fatal("lost retained rewrite or spent retry", err)
				}
				return
			}
			if kind == "moved" || kind == "unexpected" {
				if kind == "unexpected" && (!bd.PausedBy(f.Bead(b.ID), bd.PausedBehindMainline) || f.Bead(b.ID).HasLabel(bd.VerificationRetryUsedLabel)) {
					t.Fatal("expected upstream hold without spending the retry", err)
				}
				if err == nil || strings.Contains(err.Error(), "new Checkpoint tip") != (kind == "moved") || f.Bead(b.ID).Metadata["verification_checks"] != nil {
					t.Fatal("expected distinct refusal before recording", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if g("rev-parse", "checkpoint/ws-cp^{tree}") != g("rev-parse", "HEAD^{tree}") || f.Bead(b.ID).HasLabel(bd.VerificationRetryUsedLabel) {
				t.Fatal("wrong publication or unnecessary retry")
			}
			g("show", "checkpoint/ws-cp:worker.txt")
			if kind == "pinned" {
				// Recreate an open owner after the Git publication but before close.
				bdtest.New(t, spec, cp, bdtest.Claimed(b))
				if got, e := zoro.VerificationBase(git.Repo(""), b, "HEAD"); e != nil || got != base {
					t.Fatal("published rewrite", got, e)
				}
			}
			if kind == "pinned" || kind == "ordinary" {
				g("show", "checkpoint/ws-cp:base.txt")
			}
		})
	}
}

func TestBaselineRepairInstructions(t *testing.T) {
	p := implementPrompt(promptArgs{Combined: true, VerificationRepo: "caselaw-corpus"})
	if !strings.Contains(p, "compare the failing") || !strings.Contains(p, "behind-mainline") || !strings.Contains(p, "required final branch check") {
		t.Fatal("missing upstream repair guidance")
	}
}

func TestPriorNoticeGuidance(t *testing.T) {
	if !strings.Contains(implementPrompt(promptArgs{SpecID: "ws-spec"}), "mugicrew record-impact CHANGE OWNER") {
		t.Fatal("existing notices lack scope guidance")
	}
}
