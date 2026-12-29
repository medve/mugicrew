package dispatch

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func commentsWith(t *testing.T, id, prefix string) []string {
	t.Helper()
	cs, err := bd.Comments(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		if strings.HasPrefix(c.Text, prefix) {
			out = append(out, c.Text)
		}
	}
	return out
}

func countEvents(evs []eventlogtest.Event, name string) (n int) {
	for _, e := range evs {
		if e.Name == name {
			n++
		}
	}
	return n
}

// deliverSibling lands the scope on the Checkpoint as a sibling Build would: a
// squash commit with the sibling's trailer, and the sibling closed built.
func deliverSibling(t *testing.T, workspace string, graph interface{ Seed(...bd.Bead) }) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "sibling")
	projecttest.Git(t, workspace, "worktree", "add", "--detach", wt, nativeCP)
	projecttest.WriteFile(t, filepath.Join(wt, "scope.txt"), "scope delivered by the sibling")
	projecttest.Git(t, wt, "add", "-A")
	projecttest.Git(t, wt, "commit", "-q", "-m", "feat(ws-sibling): deliver the scope\n\nBuild: ws-sibling")
	sha := readHead(t, wt, "HEAD")
	projecttest.Git(t, workspace, "update-ref", "refs/heads/"+nativeCP, sha)
	projecttest.Git(t, workspace, "worktree", "remove", "--force", wt)
	graph.Seed(bd.Bead{ID: "ws-sibling", Kind: contract.KindBuild, Parent: nativeCPID, Status: "closed", CloseReason: bd.BuiltReason})
	return sha
}

func withEvidence(res contract.Result, evidence string) contract.Result {
	res.Output = strings.Replace(res.Output, `"self_review"`, `"no_change":{"evidence":`+quote(evidence)+`},"self_review"`, 1)
	return res
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

// The CLW-3437 shape: a sibling delivered the scope, this leaf adds nothing and has
// no trailer of its own. The acceptance is recorded where an operator reads it.
func TestNativeBuildNoChangeAfterSiblingDeliveredScope(t *testing.T) {
	evs := eventlogtest.Capture(t)
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status = "open" })
	tip := deliverSibling(t, workspace, graph)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		if readHead(t, ".", "HEAD") != tip {
			t.Fatal("the leaf was not cut at the sibling's delivered tip")
		}
		return withEvidence(report(tip), "ws-sibling delivered the scope; Checkpoint head "+tip), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason || b.HasLabel(incompleteLabel) {
		t.Fatalf("sibling-delivered no-change Build = %+v", b)
	}
	if got := readHead(t, workspace, nativeCP); got != tip {
		t.Fatal("a synthetic commit was published")
	}
	if got := commentsWith(t, nativeBuildID, "No change: "); len(got) != 1 || !strings.Contains(got[0], "ws-sibling") {
		t.Fatalf("No change comments = %q", got)
	}
	found := false
	for _, e := range *evs {
		if e.Name == "integrate.done" && e.Attrs["no_change"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("integrate.done lacks no_change=true: %v", eventlogtest.Names(*evs))
	}
	assertNativeReviewDue(t, true)
}

// A sibling bead id alone is evidence too, when it is a closed member that delivered work.
func TestNativeBuildNoChangeEvidenceMustBeCheckedAndReachable(t *testing.T) {
	for _, name := range []string{"no identifier", "commit off the Checkpoint", "open sibling", "own bead id", "sibling of another Checkpoint",
		"mainline history", "sibling that committed nothing", "sibling closed without delivering"} {
		t.Run(name, func(t *testing.T) {
			evs := eventlogtest.Capture(t)
			workspace, graph := planNativeBuild(t, nativeCheckpoint())
			mainline := readHead(t, workspace, "main")
			tip := deliverSibling(t, workspace, graph)
			offTree := readHead(t, workspace, tip+"^{tree}")
			off := strings.TrimSpace(gitOut(t, workspace, "commit-tree", offTree, "-m", "unreachable"))
			graph.Seed(bd.Bead{ID: "ws-open", Kind: contract.KindBuild, Parent: nativeCPID, Status: "open"},
				bd.Bead{ID: "ws-other", Kind: contract.KindBuild, Parent: "ws-elsewhere", Status: "closed", CloseReason: bd.BuiltReason},
				bd.Bead{ID: "ws-nocommit", Kind: contract.KindBuild, Parent: nativeCPID, Status: "closed", CloseReason: bd.BuiltReason})
			if name == "sibling closed without delivering" {
				graph.Mutate("ws-sibling", func(b *bd.Bead) { b.CloseReason = bd.ObsoleteReason + " x" })
			}
			evidence := map[string]string{
				"no identifier":                     "the scope is already there",
				"commit off the Checkpoint":         "commit " + off,
				"open sibling":                      "ws-open delivered it",
				"own bead id":                       nativeBuildID + " delivered it",
				"sibling of another Checkpoint":     "ws-other delivered it",
				"mainline history":                  "already on mainline: " + mainline,
				"sibling that committed nothing":    "ws-nocommit delivered it",
				"sibling closed without delivering": "ws-sibling delivered it",
			}[name]
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				return withEvidence(report(tip), evidence), nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("unchecked no_change evidence was accepted")
			}
			b := graph.Bead(nativeBuildID)
			if b.Status != "open" || bd.Paused(b) || !b.HasLabel(retryUsedLabel) || !b.HasLabel(incompleteLabel) {
				t.Fatalf("a refused claim must be one native retry: %+v", b)
			}
			if got := commentsWith(t, nativeBuildID, "Verification retry: "); len(got) != 1 || !strings.Contains(got[0], "no_change") {
				t.Fatalf("retry text = %q, want guidance on no_change", got)
			}
			if got := commentsWith(t, nativeBuildID, "No change: "); len(got) != 0 {
				t.Fatalf("a refused claim was recorded as accepted: %q", got)
			}
			// the refusal is its own cause, never a moved Checkpoint
			cause := ""
			for _, e := range *evs {
				if e.Name == "effort.retry_scheduled" {
					cause, _ = e.Attrs["cause"].(string)
				}
			}
			if cause != "invalid-no-change-evidence" {
				t.Fatalf("retry cause = %q, want invalid-no-change-evidence", cause)
			}
			assertNativeReviewDue(t, false)
		})
	}
}

// M1: a tree that equals the tip with no claim, a HEAD that is not the attested one
// and a dirty tree are retryable once, with guidance, and then exactly one hold record.
func TestNativeBuildStaleOrUnprovenVerificationRetriesOnceThenHoldsOnce(t *testing.T) {
	for _, name := range []string{"unclaimed no-op", "changed head"} {
		t.Run(name, func(t *testing.T) {
			evs := eventlogtest.Capture(t)
			workspace, graph := planNativeBuild(t, nativeCheckpoint())
			base := readHead(t, workspace, nativeCP)
			var retained, attested string
			edited := false
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				head := readHead(t, ".", "HEAD")
				if attested == "" {
					attested = head
				}
				retained = head
				if name == "changed head" && !edited {
					edited = true
					retained = editBuild(t, "second revision")
				}
				if name == "changed head" {
					return report(attested), nil
				}
				return report(head), nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("expected a retryable refusal")
			}
			b := graph.Bead(nativeBuildID)
			if bd.Paused(b) || !b.HasLabel(retryUsedLabel) {
				t.Fatalf("first refusal must be the granted retry: %+v", b.Labels)
			}
			if got := commentsWith(t, nativeBuildID, "Verification retry: "); len(got) != 1 || !strings.Contains(got[0], "no_change") ||
				strings.Contains(got[0], "Re-sync") != (name == "changed head") ||
				(name == "unclaimed no-op" && (!strings.Contains(got[0], "Cite a closed sibling") || strings.Contains(got[0], "Checkpoint moved"))) {
				t.Fatalf("retry comment = %q", got)
			}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("second refusal reported success")
			}
			b = requireUnfinished(t, graph, workspace, base, "")
			_ = retained
			if !bd.PausedBy(b, bd.PausedNotBuilt) {
				t.Fatalf("exhaustion must pause: %+v", b.Labels)
			}
			if got := commentsWith(t, nativeBuildID, "Not built:"); len(got) != 1 {
				t.Fatalf("Not built records = %d, want exactly 1: %q", len(got), got)
			}
			if n := countEvents(*evs, "effort.paused"); n != 1 {
				t.Fatalf("effort.paused events = %d, want 1", n)
			}
		})
	}
}

// L2: a no-change acceptance passes the same held refusal a squash gets.
func TestNativeBuildNoChangeRefusesAHeldCheckpoint(t *testing.T) {
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	tip := deliverSibling(t, workspace, graph) // valid evidence: the held refusal is what stops it
	projecttest.Git(t, workspace, "worktree", "add", filepath.Join(t.TempDir(), "held"), nativeCP)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return withEvidence(report(tip), "ws-sibling delivered the scope; commit "+tip), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
		t.Fatal("no-change was accepted on a Checkpoint another checkout holds")
	}
	b := graph.Bead(nativeBuildID)
	if b.Status != "open" || !bd.PausedBy(b, bd.PausedNotBuilt) {
		t.Fatalf("held Checkpoint = %+v", b)
	}
	if got := commentsWith(t, nativeBuildID, "No change: "); len(got) != 0 {
		t.Fatalf("a refused no-change was recorded: %q", got)
	}
}

// A pinned Critique rewrite cannot use the claim: its tree equals the Tip's, but
// the rewrite is the work.
func TestNativePinnedCritiqueRefusesNoChange(t *testing.T) {
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	pin := readHead(t, workspace, nativeCP)
	projecttest.WriteFile(t, filepath.Join(workspace, "mainline.txt"), "new mainline work")
	projecttest.Commit(t, workspace)
	base := readHead(t, workspace, "HEAD")
	graph.Mutate(nativeBuildID, func(b *bd.Bead) {
		b.Kind = contract.KindCritique
		b.Description = "Base: " + base + "\nTip: " + pin
	})
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		projecttest.Git(t, ".", "rebase", base)
		return withEvidence(report(readHead(t, ".", "HEAD")), "commit "+pin), nil
	}}
	out, err := runNativeBuild(t, graph, worker, nil)
	if err == nil {
		t.Fatal("a pinned Critique rewrite used no_change")
	}
	// the same outcome class as a Conflict's no_change: one native retry, never a hold
	if b := graph.Bead(nativeBuildID); b.Status != "open" || bd.Paused(b) || !b.HasLabel(retryUsedLabel) || !out.VerifyRetry {
		t.Fatalf("pinned Critique no_change must be one native retry: %+v, %+v", b, out)
	}
	if got := readHead(t, workspace, nativeCP); got != pin {
		t.Fatal("the Checkpoint moved")
	}
}

// L5: a valid verdict close ends the incomplete record; a worker closing its own
// Build is a hold with one record and one event.
func TestNativeBuildCloseClearsIncompleteAndWorkerCloseIsOneHold(t *testing.T) {
	t.Run("verdict close", func(t *testing.T) {
		_, graph := planNativeBuild(t, nativeCheckpoint())
		graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Kind = contract.KindCritique })
		w := nativeBuildWorker{run: func() (contract.Result, error) {
			return contract.Result{Output: `{"build_result":"retry","cause":"local-check","detail":"suite not run"}`}, nil
		}}
		if _, err := runNativeBuild(t, graph, w, nil); err == nil || !graph.Bead(nativeBuildID).HasLabel(incompleteLabel) {
			t.Fatal("setup: the first run should leave the record incomplete")
		}
		w.run = func() (contract.Result, error) {
			if err := bd.Close(nativeBuildID, "rejected: the finding does not apply"); err != nil {
				t.Fatal(err)
			}
			return contract.Result{Output: "rejected"}, nil
		}
		if _, err := runNativeBuild(t, graph, w, nil); err != nil {
			t.Fatal(err)
		}
		if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.HasLabel(incompleteLabel) {
			t.Fatalf("a verdict close kept the incomplete record: %+v", b)
		}
	})
	// Clearing the record is bookkeeping: a failed label write never turns a valid
	// close into a failed dispatch.
	t.Run("label clear failure is not a failed close", func(t *testing.T) {
		eventlogtest.Capture(t)
		_, graph := planNativeBuild(t, nativeCheckpoint())
		graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Kind = contract.KindCritique; b.Labels = append(b.Labels, incompleteLabel) })
		graph.FailOn("RemoveLabel", nativeBuildID, errors.New("bd down"))
		w := nativeBuildWorker{run: func() (contract.Result, error) {
			if err := bd.Close(nativeBuildID, "rejected: the finding does not apply"); err != nil {
				t.Fatal(err)
			}
			return contract.Result{Output: "rejected"}, nil
		}}
		if _, err := runNativeBuild(t, graph, w, nil); err != nil {
			t.Fatalf("a failed label clear failed the close: %v", err)
		}
		if b := graph.Bead(nativeBuildID); b.Status != "closed" {
			t.Fatalf("verdict close = %+v", b)
		}
	})
	t.Run("worker closes its own Build", func(t *testing.T) {
		evs := eventlogtest.Capture(t)
		_, graph := planNativeBuild(t, nativeCheckpoint())
		w := nativeBuildWorker{run: func() (contract.Result, error) {
			editBuild(t, "pending")
			if err := bd.Close(nativeBuildID, ""); err != nil {
				t.Fatal(err)
			}
			return report(readHead(t, ".", "HEAD")), nil
		}}
		if _, err := runNativeBuild(t, graph, w, nil); err == nil {
			t.Fatal("a worker-closed Build completed")
		}
		b := graph.Bead(nativeBuildID)
		if b.Status != "open" || !bd.PausedBy(b, bd.PausedNotBuilt) || !b.HasLabel(incompleteLabel) {
			t.Fatalf("worker-closed Build = %+v", b)
		}
		if got := commentsWith(t, nativeBuildID, "Not built:"); len(got) != 1 {
			t.Fatalf("Not built records = %d, want 1", len(got))
		}
		if n := countEvents(*evs, "effort.paused"); n != 1 {
			t.Fatalf("effort.paused events = %d, want 1", n)
		}
	})
}

// Dispatch tells the loop which verification outcomes are not the bead failing.
func TestNativeVerificationOutcomesAreMarkedForTheLoop(t *testing.T) {
	retry := nativeBuildWorker{run: func() (contract.Result, error) {
		return contract.Result{Output: `{"build_result":"retry","cause":"test-environment","detail":"suite exited 137"}`}, nil
	}}
	t.Run("build", func(t *testing.T) {
		_, graph := planNativeBuild(t, nativeCheckpoint())
		first, err := runNativeBuild(t, graph, retry, nil)
		if err == nil || !first.VerifyRetry || first.Stranded {
			t.Fatalf("granted retry = %+v, %v; want VerifyRetry only", first, err)
		}
		second, err := runNativeBuild(t, graph, retry, nil)
		if err == nil || second.VerifyRetry || !second.Stranded {
			t.Fatalf("exhaustion = %+v, %v; want Stranded only", second, err)
		}
	})
	t.Run("conflict", func(t *testing.T) {
		_, graph, tip := planConflict(t)
		w := nativeBuildWorker{run: func() (contract.Result, error) {
			resolve(t, tip)
			return retry.run()
		}}
		first, err := runConflictOutcome(t, graph, w)
		if err == nil || !first.VerifyRetry || first.Stranded {
			t.Fatalf("granted retry = %+v, %v; want VerifyRetry only", first, err)
		}
		w.run = retry.run
		second, err := runConflictOutcome(t, graph, w)
		if err == nil || second.VerifyRetry || !second.Stranded {
			t.Fatalf("exhaustion = %+v, %v; want Stranded only", second, err)
		}
	})
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// The whole evidence is read, not its first words: a delivering commit named late in a
// long explanation counts.
func TestNativeBuildNoChangeEvidenceIsReadWhole(t *testing.T) {
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status = "open" })
	tip := deliverSibling(t, workspace, graph)
	evidence := strings.Repeat("the sibling Build already changed the same files so nothing remains here, ", 6) + "delivering commit " + tip
	if words := len(strings.Fields(evidence)); words < 60 || len(evidence) > 1024 {
		t.Fatalf("fixture: %d words, %d bytes", words, len(evidence))
	}
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return withEvidence(report(tip), evidence), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason {
		t.Fatalf("late-cited delivering commit was refused: %+v", b)
	}
}

// A later failure of another kind is still counted by the loop: the granted retry
// excuses the verification, not a provider or harness fault after it.
func TestNativeSecondNonVerificationFailureIsStillCounted(t *testing.T) {
	_, graph := planNativeBuild(t, nativeCheckpoint())
	retry := nativeBuildWorker{run: func() (contract.Result, error) {
		return contract.Result{Output: `{"build_result":"retry","cause":"test-environment","detail":"suite exited 137"}`}, nil
	}}
	first, err := runNativeBuild(t, graph, retry, nil)
	if err == nil || !first.VerifyRetry {
		t.Fatalf("setup: first run = %+v, %v", first, err)
	}
	crash := nativeBuildWorker{run: func() (contract.Result, error) {
		return contract.Result{Exit: 1}, nil
	}}
	second, err := runNativeBuild(t, graph, crash, nil)
	if err == nil || second.VerifyRetry {
		t.Fatalf("a provider failure after the granted retry must count toward paused:failing: %+v, %v", second, err)
	}
}

// A cited commit counts only as a member's delivery: it must be in mainline..checkpoint
// and carry the trailer of a closed member that delivered work. A hand commit on the
// Checkpoint does not, and the delivery commit alone (no bead id) does.
func TestNativeBuildNoChangeCommitMustCarryAMembersTrailer(t *testing.T) {
	t.Run("member delivery commit alone", func(t *testing.T) {
		workspace, graph := planNativeBuild(t, nativeCheckpoint())
		tip := deliverSibling(t, workspace, graph)
		worker := nativeBuildWorker{run: func() (contract.Result, error) {
			return withEvidence(report(tip), "the scope is in commit "+tip), nil
		}}
		if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
			t.Fatal(err)
		}
		if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason {
			t.Fatalf("a member's delivery commit was refused: %+v", b)
		}
	})
	t.Run("hand commit with no trailer", func(t *testing.T) {
		workspace, graph := planNativeBuild(t, nativeCheckpoint())
		wt := filepath.Join(t.TempDir(), "side")
		projecttest.Git(t, workspace, "worktree", "add", "--detach", wt, nativeCP)
		projecttest.WriteFile(t, filepath.Join(wt, "unrelated.txt"), "unrelated to the leaf's scope")
		projecttest.Git(t, wt, "add", "-A")
		projecttest.Git(t, wt, "commit", "-q", "-m", "chore: unrelated hand commit")
		sha := readHead(t, wt, "HEAD")
		projecttest.Git(t, workspace, "update-ref", "refs/heads/"+nativeCP, sha)
		projecttest.Git(t, workspace, "worktree", "remove", "--force", wt)
		worker := nativeBuildWorker{run: func() (contract.Result, error) {
			return withEvidence(report(sha), "the scope is in commit "+sha), nil
		}}
		if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
			t.Fatal("a Checkpoint-only commit with no member trailer satisfied the no_change evidence")
		}
		if b := graph.Bead(nativeBuildID); b.Status != "open" || !b.HasLabel(retryUsedLabel) {
			t.Fatalf("refusal must be one native retry: %+v", b)
		}
	})
	t.Run("trailer of a member that did not deliver", func(t *testing.T) {
		workspace, graph := planNativeBuild(t, nativeCheckpoint())
		tip := deliverSibling(t, workspace, graph)
		graph.Mutate("ws-sibling", func(b *bd.Bead) { b.CloseReason = bd.ObsoleteReason + " x" })
		worker := nativeBuildWorker{run: func() (contract.Result, error) {
			return withEvidence(report(tip), "the scope is in commit "+tip), nil
		}}
		if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
			t.Fatal("a commit carrying a non-delivering member's trailer satisfied the evidence")
		}
	})
}

// The evidence is matched in memory against the Checkpoint's members and the trailers
// ahead of mainline, so how many identifier-like words come first never refuses valid
// evidence, and no word costs a bd read.
func TestNativeBuildNoChangeValidEvidenceSurvivesManyOtherIdentifiers(t *testing.T) {
	kebab := "apps/case-search/src/search-results.component.ts, search-results.component.html, search-results.component.scss, filter-panel.component.ts, filter-panel.component.html, filter-panel.component.scss, result-card.component.ts, result-card.component.html, result-card.component.scss"
	for name, evidence := range map[string]string{
		"sibling first":                    "ws-sibling delivered the scope in search-results.component.ts and filter-panel.component.ts",
		"after nine kebab-case file names": "The change is already in " + kebab + ", delivered by ws-sibling",
		"after Jira keys":                  "CLW-1201, CLW-1202, CLW-1203, CLW-1204, CLW-1205, CLW-1206, CLW-1207, CLW-1208, CLW-1209 are related; ws-sibling delivered the scope",
		"after nine numeric tokens":        "builds 1000001 1000002 1000003 1000004 1000005 1000006 1000007 1000008 1000009 predate the delivering commit %TIP%",
	} {
		t.Run(name, func(t *testing.T) {
			workspace, graph := planNativeBuild(t, nativeCheckpoint())
			graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status = "open" })
			tip := deliverSibling(t, workspace, graph)
			evidence := strings.ReplaceAll(evidence, "%TIP%", tip)
			before := len(graph.Calls())
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				return withEvidence(report(readHead(t, ".", "HEAD")), evidence), nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
				t.Fatalf("valid evidence refused: %v", err)
			}
			if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason {
				t.Fatalf("valid no_change evidence did not complete the Build: %+v", b)
			}
			for _, c := range graph.Calls()[before:] {
				if strings.HasPrefix(c, "Show ws-0") || strings.HasPrefix(c, "Show CLW-") {
					t.Fatalf("an evidence word cost a bd read: %q", c)
				}
			}
		})
	}
}

// "A closed sibling member of the same Checkpoint": a member re-parented elsewhere is
// refused even though its trailer is on this Checkpoint.
func TestNativeBuildNoChangeEvidenceNamingAMemberOfAnotherCheckpointIsRefused(t *testing.T) {
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status = "open" })
	tip := deliverSibling(t, workspace, graph)
	graph.Mutate("ws-sibling", func(b *bd.Bead) { b.Parent = "ws-another-checkpoint" })
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return withEvidence(report(tip), "ws-sibling delivered the scope; commit "+tip), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
		t.Fatal("evidence naming a member of another Checkpoint was accepted")
	}
	if b := graph.Bead(nativeBuildID); b.Status != "open" || !b.HasLabel(retryUsedLabel) {
		t.Fatalf("refusal must be one native retry: %+v", b)
	}
}

// The retry text states the evidence rule once: the error and the advice no longer join
// into a doubled sentence.
func TestNativeBuildNoChangeRetryTextStatesTheRuleOnce(t *testing.T) {
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	tip := deliverSibling(t, workspace, graph)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return withEvidence(report(tip), "the scope is already there"), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
		t.Fatal("unproven evidence accepted")
	}
	got := commentsWith(t, nativeBuildID, "Verification retry: ")
	if len(got) != 1 {
		t.Fatalf("retry comments = %q", got)
	}
	if n := strings.Count(strings.ToLower(got[0]), "name a "); n > 1 || strings.Contains(got[0], "checkpoint tip that") {
		t.Fatalf("retry text repeats or garbles the rule: %q", got[0])
	}
	if !strings.Contains(got[0], "Omit no_change only if this effort delivers changes of its own") {
		t.Fatalf("retry text must preserve the evidence-only claim: %q", got[0])
	}
}

// Live diagnosis: workers wrapped the result in a ```json fence, or wrote a field the
// schema does not have, and the Build paused with no usable message.
func TestNativeBuildReadsAFencedResultAndNamesABadField(t *testing.T) {
	fenced := func(res contract.Result, prose string) contract.Result {
		res.Output = prose + "```json\n" + res.Output + "\n```"
		return res
	}
	for name, wrap := range map[string]func(contract.Result) contract.Result{
		"fenced":                  func(r contract.Result) contract.Result { return fenced(r, "") },
		"prose then a fence":      func(r contract.Result) contract.Result { return fenced(r, "All required checks passed.\n\n") },
		"valid plain line":        func(r contract.Result) contract.Result { return r },
		"prose then a plain line": func(r contract.Result) contract.Result { r.Output = "Verified.\n" + r.Output; return r },
	} {
		t.Run(name, func(t *testing.T) {
			_, graph := planNativeBuild(t, nativeCheckpoint())
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				return wrap(report(editBuild(t, "verified revision"))), nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
				t.Fatal(err)
			}
			if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason {
				t.Fatalf("a readable result did not complete the Build: %+v", b)
			}
		})
	}
	t.Run("unknown field", func(t *testing.T) {
		_, graph := planNativeBuild(t, nativeCheckpoint())
		worker := nativeBuildWorker{run: func() (contract.Result, error) {
			res := report(editBuild(t, "verified revision"))
			res.Output = strings.Replace(res.Output, `"build_check":{"status":"passed","evidence":"typecheck ok"}`, `"build_check":{"status":"passed","reason":"typecheck ok"}`, 1)
			return res, nil
		}}
		out, err := runNativeBuild(t, graph, worker, nil)
		if err == nil || !out.VerifyRetry {
			t.Fatalf("unknown field = %+v, %v; want one native retry", out, err)
		}
		got := commentsWith(t, nativeBuildID, "Verification retry: ")
		if len(got) != 1 || !strings.Contains(got[0], `build_check has unknown field "reason"`) || !strings.Contains(got[0], "status, evidence") {
			t.Fatalf("retry text = %q, want the field named", got)
		}
	})
}

// An abbreviated sha of the delivering commit is evidence from 7 characters up, never below.
func TestNativeBuildNoChangeAbbreviatedShaBounds(t *testing.T) {
	for _, tc := range []struct {
		n  int
		ok bool
	}{{40, true}, {12, true}, {8, true}, {7, true}, {6, false}, {4, false}} {
		t.Run(fmt.Sprintf("%d-chars", tc.n), func(t *testing.T) {
			workspace, graph := planNativeBuild(t, nativeCheckpoint())
			graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status = "open" })
			tip := deliverSibling(t, workspace, graph)
			evidence := "the scope was delivered in commit " + tip[:tc.n]
			worker := nativeBuildWorker{run: func() (contract.Result, error) { return withEvidence(report(tip), evidence), nil }}
			if _, err := runNativeBuild(t, graph, worker, nil); (err == nil) != tc.ok {
				t.Fatalf("evidence %q: accepted=%v, want %v", evidence, err == nil, tc.ok)
			}
		})
	}
}
