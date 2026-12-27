package dispatch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/franky"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/session"
)

const (
	nativeBuildID = "ws-build"
	nativeCPID    = "ws-checkpoint"
	nativeCP      = "checkpoint/" + nativeCPID
	nativeEffort  = "effort/" + nativeBuildID
)

var nativeEffortCut = git.NewEffortWorktree // save before TestMain installs its fake

type nativeBuildWorker struct {
	stubHarness
	run    func() (contract.Result, error)
	prompt *string
}

func (w nativeBuildWorker) Run(_ contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	if w.prompt != nil {
		*w.prompt = inv.Prompt
	}
	return w.run()
}

func planNativeBuild(t *testing.T, cp bd.Bead, extra ...bd.Bead) (workspace string, f *bdtest.Fake) {
	t.Helper()
	workspace = t.TempDir()
	projecttest.Git(t, workspace, "init", "-b", "main", "--template=")
	projecttest.Git(t, workspace, "config", "user.name", "Fixture")
	projecttest.Git(t, workspace, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(workspace, "suite"), "fixture")
	projecttest.Commit(t, workspace)
	projecttest.Git(t, workspace, "branch", nativeCP)
	t.Chdir(workspace)
	prevCut, prevRun := git.NewEffortWorktree, reconcileInWorktree
	t.Cleanup(func() { git.NewEffortWorktree, reconcileInWorktree = prevCut, prevRun })
	git.NewEffortWorktree = nativeEffortCut
	hold(t, nativeBuildID)
	f = bdtest.New(t, append([]bd.Bead{cp, {ID: nativeBuildID, Kind: contract.KindBuild, Parent: cp.ID, Status: "open"}}, extra...)...)
	return workspace, f
}

func runNativeBuild(t *testing.T, f *bdtest.Fake, worker nativeBuildWorker, beforeIntentRead func()) (Outcome, error) {
	return runNativeBuildIn(t, nil, f, worker, beforeIntentRead)
}

func runNativeBuildIn(t *testing.T, ctx contract.Ctx, f *bdtest.Fake, worker nativeBuildWorker, beforeIntentRead func()) (Outcome, error) {
	t.Helper()
	workspace, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := bd.Claim(nativeBuildID); err != nil {
		t.Fatal(err)
	}
	b := f.Bead(nativeBuildID)
	reconcileInWorktree = func(wt, _, id string, _ io.Writer) error {
		if err := os.Chdir(wt); err != nil {
			return err
		}
		defer func() {
			if err := os.Chdir(workspace); err != nil {
				t.Fatal(err)
			}
		}()
		err := Reconcile(harnessCtx{&worker}, franky.Franky{}, b, intentPath(id))
		if beforeIntentRead != nil {
			beforeIntentRead()
		}
		return err
	}
	return Dispatch(ctx, franky.Franky{}, b, io.Discard, NewEffortID(), nil)
}

func readHead(t *testing.T, dir, ref string) string {
	t.Helper()
	head, err := git.Repo(dir).Head(ref)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func editBuild(t *testing.T, value string) string {
	t.Helper()
	projecttest.WriteFile(t, "migration.sql", value)
	projecttest.Commit(t, ".")
	return readHead(t, ".", "HEAD")
}

func buildAttestation(head, check string) contract.Result {
	return contract.Result{Output: fmt.Sprintf(`{"build_result":"verified","head":%q,"checks":[{"name":"negative pgTAP","status":%q,"evidence":"expected rejection observed"}],"build_check":{"status":"not-applicable","evidence":"fixture is SQL only"},"full_suite":{"status":"passed","evidence":"fixture suite passed"},"self_review":{"status":"passed","evidence":"slice reviewed"}}`, head, check)}
}

func assertNativeReviewDue(t *testing.T, want bool) {
	t.Helper()
	got, err := bd.ReviewDue(nativeCPID, nil, git.ApprovedAtHead)
	if err != nil || got != want {
		t.Fatalf("ReviewDue = %v, %v; want %v", got, err, want)
	}
}

func TestNativeBuildRetainsFailedVerificationAndResumesSameEffort(t *testing.T) {
	// A Checkpoint's before-land Errand must still allow member work to proceed.
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true, BlockedBy: []string{"ws-land-only"}}
	workspace, graph := planNativeBuild(t, cp, bd.Bead{ID: "ws-land-only", Kind: contract.KindErrand, Status: "open"})
	base := readHead(t, workspace, nativeCP)
	var retainedHead string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		retainedHead = editBuild(t, "migration fixture")
		return contract.Result{Output: `{"build_result":"retry","cause":"migration-conflict","detail":"test setup exited 137 before negative pgTAP; use the isolated local migration runner"}`}, nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
		t.Fatal("failed verification returned success")
	}
	first := graph.Bead(nativeBuildID)
	if first.Status != "open" || bd.Paused(first) || !first.HasLabel("build:verification-retry-used") {
		t.Fatalf("first attempt = %+v, want an open effort with one continuation granted", first)
	}
	if got := readHead(t, workspace, nativeCP); got != base {
		t.Fatal("unverified fixture reached Checkpoint")
	}
	if got := readHead(t, workspace, nativeEffort); got != retainedHead {
		t.Fatal("the original effort lost its committed migration")
	}
	assertNativeReviewDue(t, false)

	worker.run = func() (contract.Result, error) {
		if got := readHead(t, ".", "HEAD"); got != retainedHead {
			t.Fatal("native continuation did not reuse the original effort commit")
		}
		return buildAttestation(retainedHead, "passed"), nil
	}
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason {
		t.Fatalf("verified Build = %+v", b)
	}
	if got := readHead(t, workspace, nativeCP+"^{tree}"); got != readHead(t, workspace, retainedHead+"^{tree}") {
		t.Fatal("published tree differs from the attested tree")
	}
	assertNativeReviewDue(t, true)
}

func TestNativeBuildRejectsUnverifiedExits(t *testing.T) {
	for _, name := range []string{"missing report", "malformed report", "empty checks", "omitted suite", "check did not run", "changed HEAD", "wrong worktree", "integration refused", "access hold", "provider error", "plan limit", "manual pause", "concurrent sweep", "worker closed Build"} {
		t.Run(name, func(t *testing.T) {
			cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
			workspace, graph := planNativeBuild(t, cp)
			base := readHead(t, workspace, nativeCP)
			var retainedHead, retainedPath, detachedHead string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				retainedHead = editBuild(t, "pending fixture")
				verified := buildAttestation(retainedHead, "passed")
				switch name {
				case "missing report":
					return contract.Result{Output: "I implemented the migration"}, nil
				case "malformed report":
					return contract.Result{Output: `{"build_result":"verified"`}, nil
				case "empty checks":
					verified.Output = strings.Replace(verified.Output, `{"name":"negative pgTAP","status":"passed","evidence":"expected rejection observed"}`, "", 1)
					return verified, nil
				case "omitted suite":
					verified.Output = strings.Replace(verified.Output, `"full_suite":{"status":"passed","evidence":"fixture suite passed"},`, "", 1)
					return verified, nil
				case "check did not run":
					return buildAttestation(retainedHead, "not-run"), nil
				case "changed HEAD":
					retainedHead = editBuild(t, "newer untested edit")
				case "wrong worktree":
					projecttest.Git(t, ".", "checkout", "--detach", retainedHead)
					detachedHead = editBuild(t, "detached fixture")
					var err error
					retainedPath, err = os.Getwd()
					if err != nil {
						t.Fatal(err)
					}
				case "integration refused":
					projecttest.Git(t, workspace, "worktree", "add", filepath.Join(t.TempDir(), "held"), nativeCP)
				case "access hold":
					return contract.Result{Output: `{"build_result":"hold","detail":"missing permission for required deployed read"}`}, nil
				case "provider error":
					return verified, errors.New("provider failed despite output")
				case "plan limit":
					return verified, &contract.LimitError{Limit: contract.Limit{ResetsAt: time.Now().Add(time.Hour)}, Err: errors.New("limit")}
				case "manual pause":
					if err := bd.Pause(nativeBuildID, bd.PausedManual); err != nil {
						t.Fatal(err)
					}
				case "concurrent sweep":
					graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status, b.CloseReason = "closed", "obsolete: retired" })
				case "worker closed Build":
					if err := bd.Close(nativeBuildID, ""); err != nil {
						t.Fatal(err)
					}
				}
				return verified, nil
			}}
			outcome, err := runNativeBuild(t, graph, worker, nil)
			b := graph.Bead(nativeBuildID)
			if name == "concurrent sweep" {
				if err != nil || b.CloseReason != "obsolete: retired" {
					t.Fatalf("sweep replaced: %+v, %v", b, err)
				}
			} else if err == nil || b.Status != "open" {
				t.Fatalf("unverified result completed: %+v, %v", b, err)
			}
			if got := readHead(t, workspace, nativeCP); got != base {
				t.Fatal("unverified result changed the Checkpoint")
			}
			if got := readHead(t, workspace, nativeEffort); got != retainedHead {
				t.Fatal("unverified result lost the saved commit")
			}
			if (outcome.Limit != nil) != (name == "plan limit") || outcome.Aborted != (name == "manual pause") {
				t.Fatalf("dispatch outcome = %+v", outcome)
			}
			if name == "access hold" {
				if !bd.PausedBy(b, bd.PausedNotBuilt) {
					t.Fatal("access hold must stop automatic retries")
				}
				comments, err := graph.Comments(nativeBuildID)
				if err != nil || len(comments) != 1 || !strings.Contains(comments[0].Text, "Blocker: the human decision or access") {
					t.Fatalf("access hold lost the human boundary: %v, %v", comments, err)
				}
			}
			if name == "wrong worktree" {
				t.Cleanup(func() { _ = git.RemoveWorktree(retainedPath) })
				if got := readHead(t, retainedPath, "HEAD"); got != detachedHead {
					t.Fatal("additional detached work was lost")
				}
			}
		})
	}
}

func TestNativeBuildRetryExhaustionPersistsAcrossDispatcherRestart(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	_, graph := planNativeBuild(t, cp)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return contract.Result{Output: `{"build_result":"retry","cause":"test-environment","detail":"the isolated local runner failed"}`}, nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil || bd.Paused(graph.Bead(nativeBuildID)) {
		t.Fatal("first technical failure should remain eligible for a retry")
	}
	graph = bdtest.New(t, cp, graph.Bead(nativeBuildID))
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil || !bd.PausedBy(graph.Bead(nativeBuildID), bd.PausedNotBuilt) {
		t.Fatal("second technical failure must hold using persisted bead state")
	}
	assertNativeReviewDue(t, false)
}

func TestNativeBuildKeepsDirtyCheckoutAndReportsItsPath(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	_, graph := planNativeBuild(t, cp)
	var path string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		var err error
		path, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		projecttest.WriteFile(t, "retained.txt", "unsaved fixture")
		return buildAttestation(readHead(t, ".", "HEAD"), "passed"), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("dirty work result = %v, want retained checkout path %s", err, path)
	}
	t.Cleanup(func() { _ = git.RemoveWorktree(path) })
	if data, err := os.ReadFile(filepath.Join(path, "retained.txt")); err != nil || string(data) != "unsaved fixture" {
		t.Fatalf("retained checkout: %s, %v", data, err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "open" || !bd.PausedBy(b, bd.PausedNotBuilt) {
		t.Fatalf("dirty checkout must hold the same Build: %+v", b)
	}
	assertNativeReviewDue(t, false)
}

func TestNativeBuildResumesDirtyCheckoutAfterProviderLimit(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	_, graph := planNativeBuild(t, cp)
	var retained string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		var err error
		retained, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		projecttest.WriteFile(t, "migration.sql", "unfinished fixture")
		return contract.Result{}, &contract.LimitError{Limit: contract.Limit{ResetsAt: time.Now().Add(time.Minute)}, Err: errors.New("limit")}
	}}
	if outcome, err := runNativeBuild(t, graph, worker, nil); err == nil || outcome.Limit == nil || bd.Paused(graph.Bead(nativeBuildID)) {
		t.Fatalf("quota interruption = %+v, %v, bead %+v", outcome, err, graph.Bead(nativeBuildID))
	}
	t.Cleanup(func() { _ = git.RemoveWorktree(retained) })
	worker.run = func() (contract.Result, error) {
		if cwd, err := os.Getwd(); err != nil || cwd != retained {
			t.Fatalf("quota continuation cwd = %s, %v; want %s", cwd, err, retained)
		}
		if got, err := os.ReadFile("migration.sql"); err != nil || string(got) != "unfinished fixture" {
			t.Fatalf("quota continuation lost the dirty edit: %s, %v", got, err)
		}
		return buildAttestation(editBuild(t, "verified fixture"), "passed"), nil
	}
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	assertNativeReviewDue(t, true)
}

func TestNativeBuildResumesStoppedRebaseAfterProviderLimit(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	workspace, graph := planNativeBuild(t, cp)
	projecttest.WriteFile(t, filepath.Join(workspace, "suite"), "new mainline fixture")
	projecttest.Commit(t, workspace)
	var retained string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		var err error
		retained, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		projecttest.WriteFile(t, "suite", "conflicting effort fixture")
		projecttest.Commit(t, ".")
		if out, err := exec.Command("git", "rebase", "main").CombinedOutput(); err == nil || !git.Repo(".").RebaseInProgress() {
			t.Fatalf("fixture's conflicting rebase did not stop: %v, %s", err, out)
		}
		return contract.Result{}, &contract.LimitError{Limit: contract.Limit{ResetsAt: time.Now().Add(time.Minute)}, Err: errors.New("limit")}
	}}
	if outcome, err := runNativeBuild(t, graph, worker, nil); err == nil || outcome.Limit == nil || bd.Paused(graph.Bead(nativeBuildID)) {
		t.Fatalf("quota interruption = %+v, %v, bead %+v", outcome, err, graph.Bead(nativeBuildID))
	}
	t.Cleanup(func() { _ = git.RemoveWorktree(retained) })
	worker.run = func() (contract.Result, error) {
		if cwd, err := os.Getwd(); err != nil || cwd != retained || !git.Repo(".").RebaseInProgress() {
			t.Fatalf("quota continuation lost the stopped rebase in %s: cwd %s, %v", retained, cwd, err)
		}
		projecttest.Git(t, ".", "rebase", "--abort")
		return buildAttestation(readHead(t, ".", "HEAD"), "passed"), nil
	}
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	assertNativeReviewDue(t, true)
}

func TestNativeBuildFinishesAfterInterruptedPublication(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	workspace, graph := planNativeBuild(t, cp)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return buildAttestation(editBuild(t, "verified migration fixture"), "passed"), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, func() {
		graph.FailOn("Batch", "*", errors.New("Beads publication interrupted"))
	}); err == nil || graph.Bead(nativeBuildID).Status != "open" {
		t.Fatal("interrupted close must leave the original Build open")
	}
	graph.Heal("Batch", "*")
	tip := readHead(t, workspace, nativeCP)
	assertNativeReviewDue(t, false)
	worker.run = func() (contract.Result, error) {
		return buildAttestation(readHead(t, ".", "HEAD"), "passed"), nil
	}
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	if got := readHead(t, workspace, nativeCP); got != tip {
		t.Fatal("publication retry reintegrated an already published tree")
	}
	assertNativeReviewDue(t, true)
}

func TestNativeBuildLateManualHoldPreventsPublishedClose(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	_, graph := planNativeBuild(t, cp)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return buildAttestation(editBuild(t, "verified migration fixture"), "passed"), nil
	}}
	if got, err := runNativeBuild(t, graph, worker, func() {
		if err := bd.Pause(nativeBuildID, bd.PausedManual); err != nil {
			t.Fatal(err)
		}
	}); err == nil || !got.Aborted {
		t.Fatalf("late manual pause = %+v, %v", got, err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "open" || !bd.PausedBy(b, bd.PausedManual) {
		t.Fatalf("manual pause lost before publish: %+v", b)
	}
	assertNativeReviewDue(t, false)
}

func TestNativeCritiqueUnchangedVerdictKeepsExistingContract(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", changed), func(t *testing.T) {
			cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
			_, graph := planNativeBuild(t, cp)
			graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Kind = contract.KindCritique })
			const verdict = "rejected: already addressed"
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				if changed {
					editBuild(t, "unverified Critique change")
				}
				return contract.Result{}, bd.Close(nativeBuildID, verdict)
			}}
			_, err := runNativeBuild(t, graph, worker, nil)
			b := graph.Bead(nativeBuildID)
			if changed && (err == nil || b.Status != "open" || !bd.PausedBy(b, bd.PausedNotBuilt)) {
				t.Fatalf("changed Critique used an unchanged verdict: %+v, %v", b, err)
			}
			if !changed && (err != nil || b.CloseReason != verdict) {
				t.Fatalf("unchanged Critique verdict was discarded: %+v, %v", b, err)
			}
		})
	}
}

func TestNativeCritiqueLandedDuringVerification(t *testing.T) {
	for _, result := range []string{"checkpoint-landed", "human", "verified", "worker-close"} {
		t.Run(result, func(t *testing.T) {
			cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
			workspace, graph := planNativeBuild(t, cp)
			graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Kind = contract.KindCritique })
			base := readHead(t, workspace, nativeCP)
			var tip string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				tip = editBuild(t, "retained change")
				graph.Mutate(nativeCPID, func(b *bd.Bead) { b.Status, b.CloseReason = "closed", "landed: "+base })
				switch result {
				case "verified":
					return buildAttestation(tip, "passed"), nil
				case "worker-close":
					return contract.Result{}, bd.Close(nativeBuildID, "accepted: already merged")
				case "human":
					return contract.Result{Output: `{"build_result":"hold","detail":"MR merged, a product decision remains"}`}, nil
				}
				return contract.Result{Output: fmt.Sprintf(`{"build_result":"hold","cause":"checkpoint-landed","detail":"Checkpoint landed at %s. Tested %s, receipt R123"}`, base, tip)}, nil
			}}
			_, err := runNativeBuild(t, graph, worker, nil)
			b := graph.Bead(nativeBuildID)
			if err == nil || !b.Open() || readHead(t, workspace, nativeCP) != base || readHead(t, workspace, nativeEffort) != tip {
				t.Fatalf("lost or published a committed Critique after landing: %+v, %v", b, err)
			}
			if result == "human" && session.HoldOf(b).Reason != "needs-human" {
				t.Fatal("a real decision was hidden")
			}
			if result == "checkpoint-landed" {
				comments, err := bd.Comments(b.ID)
				if err != nil || session.HoldOf(b).Reason != result || !bd.Paused(b) || len(comments) == 0 || !strings.Contains(comments[0].Text, tip+", receipt R123") {
					t.Fatalf("carry cannot find the tested revision and receipt: %v, %v", comments, err)
				}
			}
		})
	}
}

func TestNativePinnedCritiquePublishesVerifiedRewrite(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	workspace, graph := planNativeBuild(t, cp)
	prior := filepath.Join(t.TempDir(), "prior")
	projecttest.Git(t, workspace, "worktree", "add", "--detach", prior, nativeCP)
	projecttest.WriteFile(t, filepath.Join(prior, "prior.txt"), "original Checkpoint work")
	projecttest.Commit(t, prior)
	pin := readHead(t, prior, "HEAD")
	projecttest.Git(t, workspace, "update-ref", "refs/heads/"+nativeCP, pin)
	projecttest.Git(t, workspace, "worktree", "remove", prior)
	projecttest.WriteFile(t, filepath.Join(workspace, "mainline.txt"), "new mainline work")
	projecttest.Commit(t, workspace)
	base := readHead(t, workspace, "HEAD")
	graph.Mutate(nativeBuildID, func(b *bd.Bead) {
		b.Kind = contract.KindCritique
		b.Description = "Base: " + base + "\nTip: " + pin
	})
	var verified string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		projecttest.Git(t, ".", "rebase", base)
		verified = editBuild(t, "verified Critique fix")
		return buildAttestation(verified, "passed"), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	if got := readHead(t, workspace, nativeCP); got != verified {
		t.Fatalf("pinned Critique Checkpoint = %s; want exact verified rewrite %s", got, verified)
	}
}

func TestNativePinnedCritiqueCannotClaimAnotherRewrite(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	workspace, graph := planNativeBuild(t, cp)
	pin := readHead(t, workspace, nativeCP)
	projecttest.WriteFile(t, filepath.Join(workspace, "mainline.txt"), "different Checkpoint work")
	projecttest.Commit(t, workspace)
	base := readHead(t, workspace, "HEAD")
	projecttest.Git(t, workspace, "checkout", "--detach", pin)
	projecttest.WriteFile(t, filepath.Join(workspace, "prior.txt"), "original Checkpoint work")
	projecttest.Commit(t, workspace)
	pin = readHead(t, workspace, "HEAD")
	projecttest.Git(t, workspace, "checkout", "main")
	projecttest.Git(t, workspace, "update-ref", "refs/heads/"+nativeCP, base)
	graph.Mutate(nativeBuildID, func(b *bd.Bead) {
		b.Kind = contract.KindCritique
		b.Description = "Base: " + base + "\nTip: " + pin
	})
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return buildAttestation(readHead(t, ".", "HEAD"), "passed"), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil || graph.Bead(nativeBuildID).Status != "open" {
		t.Fatal("a Critique cannot close as verified using a Checkpoint rewritten by another effort")
	}
}

func TestNativeNestedBuildHoldsWhenWorkspaceHasUnverifiedChanges(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true, Labels: []string{"context:child"}}
	workspace, graph := planNativeBuild(t, cp)
	projecttest.WriteFile(t, filepath.Join(workspace, ".gitignore"), "/child\n")
	projecttest.WriteFile(t, filepath.Join(workspace, ".mugicrew/config.toml"), "[context.child]\nrepo = \"child\"\n")
	projecttest.Commit(t, workspace)
	child := filepath.Join(workspace, "child")
	projecttest.Git(t, workspace, "init", "-b", "main", "--template=", child)
	projecttest.Git(t, child, "config", "user.name", "Fixture")
	projecttest.Git(t, child, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(child, "suite"), "child fixture")
	projecttest.Commit(t, child)
	projecttest.Git(t, child, "branch", nativeCP)
	base := readHead(t, child, nativeCP)
	var host string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		var err error
		host, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		projecttest.WriteFile(t, "suite", "unverified host change")
		tree := filepath.Join(host, "child")
		projecttest.WriteFile(t, filepath.Join(tree, "migration.sql"), "verified child change")
		projecttest.Commit(t, tree)
		return buildAttestation(readHead(t, tree, "HEAD"), "passed"), nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil || !strings.Contains(err.Error(), host) {
		t.Fatalf("dirty nested Build result = %v; want held checkout %s", err, host)
	}
	t.Cleanup(func() {
		_ = git.Repo(child).RemoveWorktree(filepath.Join(host, "child"))
		_ = git.RemoveWorktree(host)
	})
	if got := readHead(t, child, nativeCP); got != base {
		t.Fatal("a dirty host allowed the child Checkpoint to advance")
	}
	if got, err := os.ReadFile(filepath.Join(host, "suite")); err != nil || string(got) != "unverified host change" {
		t.Fatalf("dirty host was lost: %s, %v", got, err)
	}
}

func TestNativeBehindMainlineReusesRewriteAndLiftsStaleHold(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	conflict := bd.Bead{ID: "ws-rewrite", Kind: contract.KindConflict, Parent: cp.ID, Status: "open", Description: "variant: requested"}
	workspace, graph := planNativeBuild(t, cp, conflict)
	projecttest.WriteFile(t, filepath.Join(workspace, "mainline.txt"), "new mainline code")
	projecttest.Commit(t, workspace)
	graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Labels = append(b.Labels, "paused:not-built") })
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return contract.Result{Output: `{"build_result":"behind-mainline","detail":"required mainline migration"}`}, nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
		t.Fatal("Build closed before the Checkpoint rewrite")
	}
	b := graph.Bead(nativeBuildID)
	if b.Status != "open" || bd.Paused(b) || len(b.BlockedBy) != 1 || b.BlockedBy[0] != conflict.ID {
		t.Fatalf("rewrite handoff failed: %+v", b)
	}
}

func TestReviewedBuildDirect(t *testing.T) {
	for _, change := range []string{"none", "spec", "base"} {
		t.Run(change, func(t *testing.T) {
			spec := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: "Acceptance IDs: A B\nVerify A B | project-files | observed"}
			cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true, CausedBy: spec.ID}
			dir, graph := planNativeBuild(t, cp, spec)
			projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
			base := readHead(t, dir, "HEAD")
			graph.Mutate(spec.ID, func(s *bd.Bead) {
				s.Metadata = bd.Meta{bd.ReviewedPlan: []byte(fmt.Sprintf("%q", base+"/"+bd.PlanDigest(*s, base)+"/methods"))}
			})
			var prompt string
			calls := 0
			worker := nativeBuildWorker{prompt: &prompt, run: func() (contract.Result, error) {
				calls++
				if change == "base" {
					projecttest.Git(t, dir, "commit", "--allow-empty", "-m", "advance main")
					projecttest.Git(t, ".", "rebase", "main")
				}
				if change == "spec" {
					graph.Mutate(spec.ID, func(s *bd.Bead) { s.Description += "\nnew scope" })
				}
				return buildAttestation(editBuild(t, "focused"), "passed"), nil
			}}
			_, err := runNativeBuild(t, graph, worker, nil)
			if calls != 1 || !strings.Contains(prompt, "A project-files") || !strings.Contains(prompt, "B project-files") || strings.Contains(prompt, "queue-test") {
				t.Fatalf("sessions=%d err=%v missing direct plan", calls, err)
			}
			if _, e := os.Stat(filepath.Join(dir, ".git", "mugicrew", "test-queue")); !os.IsNotExist(e) {
				t.Fatal("unexpected test queue", e)
			}
			b := graph.Bead(nativeBuildID)
			if change != "none" {
				if err == nil || !b.Open() || readHead(t, dir, nativeCP) != base {
					t.Fatalf("published stale scope: %v", err)
				}
			} else if err != nil || b.Open() || !strings.Contains(string(b.Metadata["verification_checks"]), "fixture suite passed") || !strings.Contains(string(b.Metadata["verification_checks"]), "fixture is SQL only") || readHead(t, dir, nativeCP) == base || graph.Bead(nativeCPID).HasLabel(bd.DeferredSuite) {
				t.Fatalf("direct build: %v %+v", err, b)
			}
		})
	}
}
