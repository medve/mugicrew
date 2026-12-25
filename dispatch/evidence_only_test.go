package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
)

const evidenceOnlyBody = "Prove the current behavior.\n\nDeliverable: evidence only\n\nAcceptance: the negative test is observed."

// planEvidenceOnly is a Checkpoint with nothing ahead of mainline whose sole Build has body.
func planEvidenceOnly(t *testing.T, body string) (string, *bdtest.Fake) {
	t.Helper()
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Description = body })
	return workspace, graph
}

// A sole Build whose approved slice delivers evidence only has no sibling to cite. Its
// verified no-change result completes it with no commit, and Review still follows.
func TestNativeEvidenceOnlySoleBuildCompletesWithoutACommit(t *testing.T) {
	workspace, graph := planEvidenceOnly(t, evidenceOnlyBody)
	base := readHead(t, workspace, nativeCP)
	if _, err := runNativeBuild(t, graph, noChangeWorker(t, "all acceptance checks observed on the unchanged tree", nil, true), nil); err != nil {
		t.Fatal(err)
	}
	b := graph.Bead(nativeBuildID)
	if b.Status != "closed" || b.CloseReason != bd.BuiltReason || b.HasLabel(incompleteLabel) {
		t.Fatalf("evidence-only Build = %+v", b)
	}
	if got := string(b.Metadata["evidence_only"]); got != `"`+base+`"` {
		t.Fatalf("evidence_only = %s, want the accepted tip %s", got, base)
	}
	if !strings.Contains(string(b.Metadata["verification_checks"]), "expected rejection observed") {
		t.Fatal("the evidence was not kept for Review")
	}
	if got := readHead(t, workspace, nativeCP); got != base {
		t.Fatalf("an evidence-only Build moved the Checkpoint to %s", got)
	}
	if got := commentsWith(t, nativeBuildID, "No change: "); len(got) != 1 {
		t.Fatalf("No change comments = %q", got)
	}
	assertNativeReviewDue(t, true)
}

// Review can ask for a missing check on a Checkpoint with no code: that evidence-only
// Critique completes the same way, beside the Build accepted before it.
func TestNativeEvidenceOnlyCritiqueCompletesBesideAnAcceptedBuild(t *testing.T) {
	workspace, graph := planEvidenceOnly(t, evidenceOnlyBody)
	base := readHead(t, workspace, nativeCP)
	graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Kind = contract.KindCritique })
	graph.Seed(bd.Bead{ID: "ws-first", Kind: contract.KindBuild, Parent: nativeCPID, Status: "closed", CloseReason: bd.BuiltReason,
		Metadata: bd.Meta{bd.EvidenceOnlyKey: []byte(`"` + base + `"`)}})
	if _, err := runNativeBuild(t, graph, noChangeWorker(t, "the missing check was observed", nil, true), nil); err != nil {
		t.Fatal(err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.CompletedReason || b.Metadata[bd.EvidenceOnlyKey] == nil || bd.Paused(b) {
		t.Fatalf("evidence-only Critique = %+v", b)
	}
	if got := readHead(t, workspace, nativeCP); got != base {
		t.Fatalf("the Checkpoint moved to %s", got)
	}
	assertNativeReviewDue(t, true)
}

// Nothing but a declared, claimed, fully passed and really unchanged result qualifies.
func TestNativeEvidenceOnlyRefusesEmptyFailedOrUndeclaredWork(t *testing.T) {
	for _, name := range []string{"not declared", "declared only in prose", "declared during the run", "declaration removed during the run",
		"unclaimed no-op", "failed check", "skipped check", "check not applicable", "suite failed", "blank evidence",
		"stale head", "dirty tree", "changed tree", "code on the Checkpoint", "code delivered by a sibling and merged by hand"} {
		t.Run(name, func(t *testing.T) {
			body := evidenceOnlyBody
			switch name {
			case "not declared", "declared during the run":
				body = "Prove the current behavior."
			case "declared only in prose":
				body = "Not the case here: Deliverable: evidence only would be wrong."
			}
			workspace, graph := planEvidenceOnly(t, body)
			switch name {
			case "code on the Checkpoint":
				deliverSibling(t, workspace, graph)
				graph.Mutate("ws-sibling", func(b *bd.Bead) { b.Status, b.CloseReason = "open", "" })
			case "code delivered by a sibling and merged by hand":
				tip := deliverSibling(t, workspace, graph)
				projecttest.Git(t, workspace, "merge", "--ff-only", tip)
			}
			base := readHead(t, workspace, nativeCP)
			var retained string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				retained = readHead(t, ".", "HEAD")
				const evidence = "all acceptance checks observed"
				hurl := func(status string) contract.Result {
					return report(retained, `"name":"hurl contract","status":"passed"`, `"name":"hurl contract","status":"`+status+`"`)
				}
				switch name {
				case "declared during the run":
					graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Description = evidenceOnlyBody })
				case "declaration removed during the run":
					graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Description = "Prove the current behavior." })
				case "unclaimed no-op":
					return report(retained), nil
				case "failed check":
					return withEvidence(hurl("failed"), evidence), nil
				case "skipped check":
					return withEvidence(hurl("skipped"), evidence), nil
				case "check not applicable":
					return withEvidence(hurl("not-applicable"), evidence), nil
				case "suite failed":
					return withEvidence(report(retained, `"full_suite":{"status":"passed"`, `"full_suite":{"status":"failed"`), evidence), nil
				case "blank evidence":
					return withEvidence(report(retained), " "), nil
				case "stale head":
					return withEvidence(report(strings.Repeat("a", 40)), evidence), nil
				case "dirty tree":
					projecttest.WriteFile(t, "stray.txt", "uncommitted")
				case "changed tree":
					retained = editBuild(t, "real work")
				}
				return withEvidence(report(retained), evidence), nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("unproven evidence-only work completed")
			}
			b := requireUnfinished(t, graph, workspace, base, retained)
			if b.Metadata["evidence_only"] != nil {
				t.Fatalf("a refused result was marked evidence-only: %s", b.Metadata["evidence_only"])
			}
			if got := commentsWith(t, nativeBuildID, "No change: "); len(got) != 0 {
				t.Fatalf("a refused result was recorded as accepted: %q", got)
			}
		})
	}
}

// The prompts that write, use and judge the declaration name exactly what Go reads.
func TestEvidenceOnlyPromptsMatchTheContract(t *testing.T) {
	for path, want := range map[string][]string{
		"../zoro/prompts/slicing.md": {"`" + bd.EvidenceOnlyLine + "`"},
		"../franky/prompts/build.md": {"`" + bd.EvidenceOnlyLine + "`", "Never add that line yourself"},
		"../usopp/prompts/review.md": {"`" + bd.EvidenceOnlyLine + "`", "`" + bd.EvidenceOnlyKey + "`"},
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(string(body), w) {
				t.Errorf("%s lacks %q", path, w)
			}
		}
	}
}

// Holds win over a valid evidence-only result.
func TestNativeEvidenceOnlyKeepsHolds(t *testing.T) {
	for _, name := range []string{"manual pause", "Checkpoint paused", "Checkpoint held by a worktree"} {
		t.Run(name, func(t *testing.T) {
			workspace, graph := planEvidenceOnly(t, evidenceOnlyBody)
			if name == "Checkpoint held by a worktree" {
				projecttest.Git(t, workspace, "worktree", "add", filepath.Join(t.TempDir(), "held"), nativeCP)
			}
			worker := noChangeWorker(t, "all acceptance checks observed", func(head string) string {
				id := map[string]string{"manual pause": nativeBuildID, "Checkpoint paused": nativeCPID}[name]
				if id != "" {
					if err := bd.Pause(id, bd.PausedManual); err != nil {
						t.Fatal(err)
					}
				}
				return head
			}, true)
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("a held Build completed")
			}
			if b := graph.Bead(nativeBuildID); b.Status != "open" || b.Metadata["evidence_only"] != nil {
				t.Fatalf("held Build = %+v", b)
			}
			assertNativeReviewDue(t, false)
		})
	}
}
