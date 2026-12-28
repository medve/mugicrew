package franky

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
	"jayulabs.org/mugicrew/zoro"
)

func rewriteRepo(t *testing.T) func(...string) string {
	t.Helper()
	ctxRepo(t, "")
	g := func(args ...string) string {
		t.Helper()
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
	return g
}

func TestPrepareBranchBeforeRewrite(t *testing.T) {
	for _, kind := range []string{"ordinary", "repin", "stale", "unchanged", "conflict", "pinned", "tip-only", "moved", "unexpected", "retained"} {
		t.Run(kind, func(t *testing.T) {
			g := rewriteRepo(t)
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

type mergeHarness struct {
	recordingHarness
	work func() (string, error)
}

func (h *mergeHarness) Run(_ contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	h.invs = append(h.invs, inv)
	text, err := h.work()
	return contract.Result{Output: text}, err
}

func TestRetainedBuildConflict(t *testing.T) {
	for _, action := range []string{
		"resolve", "retry", "discard", "failed", "unmerged", "manual", "evidence", "now-evidence",
		"superseded", "quota", "pending", "already-merging", "replaced", "decision",
		"lost-decision", "lost-repair", "lost-quota", "lost-invalid",
	} {
		t.Run(action, func(t *testing.T) {
			g := rewriteRepo(t)
			commit := func(text string) string {
				if err := os.WriteFile("both", []byte(text), 0644); err != nil {
					t.Fatal(err)
				}
				g("add", "both")
				g("commit", "-qm", text)
				return g("rev-parse", "HEAD")
			}
			tip := commit("upstream")
			expected := tip
			g("branch", "checkpoint/cp", tip)
			g("switch", "-qc", "effort/build", "main^")
			head := commit("mine")
			b := bd.Bead{ID: "build", Kind: contract.KindBuild, Parent: "cp", Status: "open"}
			cp := bd.Bead{ID: "cp", Kind: contract.KindCheckpoint, Status: "open", Container: true}
			if action == "evidence" {
				b.Description = bd.EvidenceOnlyLine
			}
			if action == "already-merging" {
				g("merge", "--no-commit", "-s", "ours", tip)
			}
			f := bdtest.New(t, cp, bdtest.Claimed(b))
			h := &mergeHarness{work: func() (string, error) {
				if g("rev-parse", "HEAD") != head || g("status", "--porcelain") != "" {
					t.Fatal("handoff touched the retained tree")
				}
				if strings.HasPrefix(action, "lost-") || action == "discard" || action == "failed" || action == "superseded" {
					g("reset", "--hard", tip)
				}
				switch action {
				case "quota", "lost-quota":
					return "", &contract.LimitError{Err: errors.New("quota")}
				case "decision", "lost-decision":
					return `{"build_result":"hold","detail":"Which requirement supersedes the other?"}`, nil
				case "lost-repair":
					return `{"build_result":"hold","cause":"technical-repair","repair":"fix-1","detail":"repair needed"}`, nil
				case "lost-invalid":
					return "not JSON", nil
				case "failed":
					return "", errors.New("worker failed")
				case "superseded":
					return "", bd.ErrSuperseded
				case "retry", "discard":
					return `{"build_result":"retry","cause":"local-check","detail":"not ready"}`, nil
				case "manual":
					f.Mutate(b.ID, func(v *bd.Bead) { v.Labels = append(v.Labels, "paused:manual") })
				case "now-evidence":
					f.Mutate(b.ID, func(v *bd.Bead) { v.Description = bd.EvidenceOnlyLine })
				}
				reported := head
				if action != "unmerged" {
					if err := exec.Command("git", "merge", "--no-edit", tip).Run(); err == nil {
						t.Fatal("expected a real conflict")
					}
					reported = commit("upstream and mine")
					switch action {
					case "pending", "replaced":
						next := g("commit-tree", "HEAD^{tree}", "-p", tip, "-m", "same contents")
						if action == "pending" {
							g("merge", "--no-commit", "-s", "ours", next)
							if g("status", "--porcelain") != "" {
								t.Fatal("fixture should have clean porcelain and pending merge")
							}
						} else {
							g("branch", "-f", "checkpoint/cp", next)
							expected = next
						}
					}
				}
				return strings.ReplaceAll(verifiedLine(""), verifiedHead, reported), nil
			}}
			err := runImplement(stubCtx{h}, b)
			cur := f.Bead(b.ID)
			if action == "evidence" || action == "already-merging" {
				if len(h.invs) != 0 || !bd.PausedBy(cur, bd.PausedNotBuilt) {
					t.Fatal("ineligible owner got a merge", err)
				}
				return
			}
			if len(h.invs) != 1 || !strings.Contains(h.invs[0].Prompt, head) || !strings.Contains(h.invs[0].Prompt, tip) {
				t.Fatal("missing handoff to original Build", err)
			}
			if action == "resolve" {
				if err != nil || g("show", "checkpoint/cp:both") != "upstream and mine" {
					t.Fatal("failed to integrate the resolution", err)
				}
				return
			}
			if err == nil || g("rev-parse", "checkpoint/cp") != expected || !cur.Open() {
				t.Fatal("published unverified work", err)
			}
			if cur.HasLabel(bd.VerificationRetryUsedLabel) != (action == "retry" || action == "replaced") {
				t.Fatal("wrong retry disposition", err, cur.Labels)
			}
			var limit *contract.LimitError
			if errors.As(err, &limit) != strings.HasSuffix(action, "quota") {
				t.Fatal("wrong quota signal", err)
			}
			switch action {
			case "manual", "superseded", "quota":
				if bd.PausedBy(cur, bd.PausedNotBuilt) || bd.PausedBy(cur, bd.PausedManual) != (action == "manual") {
					t.Fatal("overrode operator or new owner", cur.Labels)
				}
			case "retry", "replaced":
			default:
				if !bd.PausedBy(cur, bd.PausedNotBuilt) {
					t.Fatal("missing technical hold", err)
				}
				if strings.HasSuffix(action, "decision") && session.HoldOf(cur).Reason != "needs-human" {
					t.Fatal("lost decision", cur.Metadata)
				}
				if strings.HasPrefix(action, "lost-") {
					notes, _ := f.Comments(b.ID)
					if len(notes) == 0 || !strings.Contains(notes[0].Text, head) || !strings.Contains(notes[0].Text, tip) {
						t.Fatal("lost recovery evidence", notes)
					}
					if action == "lost-decision" && !strings.Contains(notes[0].Text, "Which requirement") {
						t.Fatal("lost question", notes)
					}
					if action == "lost-repair" && (session.HoldOf(cur).Repair != "" || !strings.Contains(notes[0].Text, "fix-1")) {
						t.Fatal("repair alone cannot restore the original history", notes)
					}
				}
			}
		})
	}
}

func TestRetainedBuildNoChangeUsesSameSiblingProof(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(map[bool]string{false: "stable", true: "trailer lost"}[moved], func(t *testing.T) {
			g := rewriteRepo(t)
			g("commit", "--allow-empty", "-qm", "new upstream")
			g("switch", "-qc", "checkpoint/cp")
			g("commit", "--allow-empty", "-qm", "sibling", "-m", git.TrailerFor("build", "sibling"))
			tip := g("rev-parse", "HEAD")
			g("switch", "-qc", "effort/build", "main^")
			g("commit", "--allow-empty", "-qm", "retained")
			head := g("rev-parse", "HEAD")
			g("merge", "--no-edit", tip)
			cut := g("rev-parse", "main^")
			g("update-ref", git.CutRef("build"), cut)
			b := bd.Bead{ID: "build", Kind: contract.KindBuild, Parent: "cp", Status: "open"}
			cp := bd.Bead{ID: "cp", Kind: contract.KindCheckpoint, Status: "open", Container: true}
			sibling := bd.Bead{ID: "sibling", Parent: "cp", Kind: contract.KindBuild, Status: "closed", CloseReason: bd.BuiltReason}
			f := bdtest.New(t, cp, sibling, bdtest.Claimed(b))
			a := buildAttempt{started: b, startTip: tip, base: g("rev-parse", "main"),
				alignment: &git.AlignmentConflict{Head: head, Tip: tip}}
			prev := integrateVerifiedNoChange
			t.Cleanup(func() { integrateVerifiedNoChange = prev })
			accepted := false
			integrateVerifiedNoChange = func(b bd.Bead, wt, head, proofTip string) error {
				if proofTip != tip {
					t.Fatalf("wrong evidence tip: %s", proofTip)
				}
				if moved {
					g("branch", "-f", "checkpoint/cp", "main")
				}
				err := prev(b, wt, head, proofTip)
				accepted = err == nil
				return err
			}
			line := verifiedLine(`"no_change":{"evidence":"sibling delivered"},`)
			err := a.completeBuild(stubCtx{&recordingHarness{}}, f.Bead(b.ID), strings.ReplaceAll(line, verifiedHead, g("rev-parse", "HEAD")))
			cur := f.Bead(b.ID)
			if moved && g("rev-parse", git.CutRef("build")) != cut {
				t.Fatal("a refused claim advanced the cut and would discard the effort on reuse")
			}
			if moved {
				merged := g("rev-parse", "HEAD")
				g("switch", "-q", "main")
				wt, done, err := git.NewEffortWorktree("build", "checkpoint/cp", "")
				if err != nil {
					t.Fatal(err)
				}
				defer done()
				if g("-C", wt, "rev-parse", "HEAD") != merged {
					t.Fatal("native retry replaced the retained effort")
				}
			}
			if accepted == moved || (err != nil) != moved || cur.HasLabel(bd.VerificationRetryUsedLabel) != moved || moved && !cur.Open() {
				t.Fatalf("accepted=%v moved=%v labels=%v err=%v", accepted, moved, cur.Labels, err)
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
