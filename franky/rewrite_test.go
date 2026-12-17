package franky

import (
	"encoding/json"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestReviewBeforeRewrite(t *testing.T) {
	for _, kind := range []string{"ordinary", "pinned", "tip-only", "moved", "unexpected"} {
		t.Run(kind, func(t *testing.T) {
			ctxRepo(t, "")
			g := func(args ...string) string {
				out, e := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.org"}, args...)...).CombinedOutput()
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
			if err := os.WriteFile("worker.txt", []byte("work"), 0644); err != nil {
				t.Fatal(err)
			}
			g("add", "worker.txt")
			g("commit", "-qm", "work")
			tip := g("rev-parse", "HEAD")
			cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: "ws-spec", Container: true}
			spec := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Labels: []string{"context:caselaw-corpus"}}
			b := bd.Bead{ID: "ws-build", Kind: contract.KindCritique, Parent: cp.ID, Status: "open"}
			switch kind {
			case "pinned":
				b.Description = "Tip: " + tip + "\nBase: " + base
				g("branch", "checkpoint/ws-cp", tip)
			case "ordinary":
				g("branch", "checkpoint/ws-cp", base)
			default:
				g("branch", "checkpoint/ws-cp", old)
				if kind == "tip-only" {
					b.Description = "Tip: " + old
				}
			}
			a := bd.AdoptedPlan{Base: old, Rows: "Acceptance IDs: AC1\nVerify AC1 | local | pass SQL test", Methods: true}
			a.Digest = a.DigestFor(cp.ID, spec)
			raw, _ := json.Marshal(a)
			cp.Metadata = bd.Meta{bd.Adoption: raw}
			f := bdtest.New(t, spec, cp, bdtest.Claimed(b))
			a.Base = base
			h := &recordingHarness{text: "PLAN APPROVED " + a.DigestFor(cp.ID, spec)}
			w := buildAttempt{started: b, specID: spec.ID}
			review, err := w.currentPlan(stubCtx{h}, cp, spec)
			if err != nil {
				t.Fatal(err)
			}
			w.scope = verificationScope(b, review, spec)
			switch kind {
			case "pinned":
				if g("rev-parse", "HEAD") != tip || len(h.invs) != 1 || !strings.Contains(h.invs[0].Prompt, "git show "+base) {
					t.Fatal("expected target review before worker rebase")
				}
				g("rebase", base)
			case "moved":
				g("branch", "-f", "checkpoint/ws-cp", base)
				g("merge", "--no-edit", base)
			case "unexpected":
				g("merge", "--no-edit", base)
			}
			reported := g("rev-parse", "HEAD")
			err = w.completeBuild(stubCtx{h}, f.Bead(b.ID), strings.ReplaceAll(verifiedLine(""), verifiedHead, reported))
			if kind == "moved" || kind == "unexpected" {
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
			if kind != "tip-only" {
				g("show", "checkpoint/ws-cp:base.txt")
			}
		})
	}
}
