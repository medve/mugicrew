package dispatch

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/franky"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

const conflictID = "ws-conflict"

// planConflict is planNativeBuild with a requested-rewrite Conflict beside a
// finished Build, so the Checkpoint drains when the Conflict closes.
func planConflict(t *testing.T) (workspace string, f *bdtest.Fake, tip string) {
	t.Helper()
	workspace, f = planNativeBuild(t, nativeCheckpoint())
	f.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status, b.CloseReason = "closed", bd.BuiltReason })
	tip = readHead(t, workspace, nativeCP)
	f.Seed(bd.Bead{ID: conflictID, Kind: contract.KindConflict, Parent: nativeCPID, Status: "open",
		Description: "variant: requested\nBase: " + tip + "\nTip: " + tip})
	hold(t, conflictID)
	return workspace, f, tip
}

func runConflict(t *testing.T, f *bdtest.Fake, worker nativeBuildWorker) error {
	t.Helper()
	_, err := runConflictOutcome(t, f, worker)
	return err
}

// runConflictOutcome is runConflict returning what Dispatch tells the loop.
func runConflictOutcome(t *testing.T, f *bdtest.Fake, worker nativeBuildWorker) (Outcome, error) {
	t.Helper()
	out, _, err := runConflictCalls(t, f, worker, func() (bool, bool) { return false, true })
	return out, err
}

// backstopCalls is which backstop the effort tail ran: each plain Backstop with its
// failed flag, and each BackstopUnverified.
type backstopCalls struct {
	failed     []bool
	unverified int
	spent      []bool // the spent flag of each BackstopUnverified call
}

// runConflictCalls is runConflictOutcome with the unverified backstop scripted (what it
// reports as stranded, kept) and the calls the tail made returned.
func runConflictCalls(t *testing.T, f *bdtest.Fake, worker nativeBuildWorker, unverified func() (bool, bool)) (Outcome, *backstopCalls, error) {
	t.Helper()
	calls := &backstopCalls{}
	workspace, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := bd.Claim(conflictID); err != nil {
		t.Fatal(err)
	}
	// The real backstop deletes the effort branch once the rewrite is published
	// and the bead closed; a failed effort keeps it.
	prevUnverified := backstopUnverified
	t.Cleanup(func() { backstopUnverified = prevUnverified })
	backstopUnverified = func(_ bd.Bead, _ string, spent bool, teardown func(), _ io.Writer, _ bd.Serializer, _ ...any) (bool, bool) {
		calls.unverified++
		calls.spent = append(calls.spent, spent)
		teardown()
		return unverified()
	}
	prevBackstop := backstop
	t.Cleanup(func() { backstop = prevBackstop })
	backstop = func(_ bd.Bead, _ string, failed bool, teardown func(), _ io.Writer, _ bd.Serializer, _ ...any) (bool, bool) {
		calls.failed = append(calls.failed, failed)
		teardown()
		if !failed {
			projecttest.Git(t, workspace, "branch", "-D", "effort/"+conflictID)
		}
		return false, failed
	}
	b := f.Bead(conflictID)
	reconcileInWorktree = func(wt, _, id string, _ io.Writer) error {
		if err := os.Chdir(wt); err != nil {
			return err
		}
		defer func() {
			if err := os.Chdir(workspace); err != nil {
				t.Fatal(err)
			}
		}()
		return Reconcile(harnessCtx{&worker}, franky.Franky{}, b, intentPath(id))
	}
	out, err := Dispatch(nil, franky.Franky{}, b, io.Discard, NewEffortID(), nil)
	return out, calls, err
}

// resolve is the resolver's own work: commit the rewrite and publish it with the
// same replace integrate `mugicrew integrate` runs.
func resolve(t *testing.T, tip string) string {
	t.Helper()
	head := editBuild(t, "resolved rewrite")
	if _, _, err := git.Repo(".").IntegrateReplace(nativeCP, tip); err != nil {
		t.Fatal(err)
	}
	return head
}

func TestNativeConflictUnverifiedResolutionStaysOpen(t *testing.T) {
	for _, name := range []string{"no report", "check failed", "full suite skipped", "attested another head", "dirty after integrate", "retry report"} {
		t.Run(name, func(t *testing.T) {
			workspace, graph, tip := planConflict(t)
			var head string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				head = resolve(t, tip)
				switch name {
				case "no report":
					return contract.Result{Output: "resolved"}, nil
				case "check failed":
					return report(head, `"name":"hurl contract","status":"passed"`, `"name":"hurl contract","status":"failed"`), nil
				case "full suite skipped":
					return report(head, `"full_suite":{"status":"passed"`, `"full_suite":{"status":"skipped"`), nil
				case "attested another head":
					return report(tip), nil
				case "dirty after integrate":
					projecttest.WriteFile(t, "stray.txt", "uncommitted")
				case "retry report":
					return contract.Result{Output: `{"build_result":"retry","cause":"local-check","detail":"suite not run after the rewrite"}`}, nil
				}
				return report(head), nil
			}}
			if err := runConflict(t, graph, worker); err == nil {
				t.Fatal("unverified Conflict resolution reported success")
			}
			b := graph.Bead(conflictID)
			if b.Status != "open" || !b.HasLabel(incompleteLabel) || !b.HasLabel(retryUsedLabel) || bd.Paused(b) {
				t.Fatalf("unverified Conflict = %+v", b)
			}
			if got := readHead(t, workspace, "effort/"+conflictID); got != head {
				t.Fatal("the resolver's committed work was lost")
			}
			assertNativeReviewDue(t, false)
		})
	}
}

func TestNativeConflictVerifiedResolutionClosesAndReviewIsDue(t *testing.T) {
	workspace, graph, tip := planConflict(t)
	var head string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		head = resolve(t, tip)
		return report(head), nil
	}}
	if err := runConflict(t, graph, worker); err != nil {
		t.Fatal(err)
	}
	if b := graph.Bead(conflictID); b.Status != "closed" || b.CloseReason != bd.ResolvedReason || b.HasLabel(incompleteLabel) {
		t.Fatalf("verified Conflict = %+v", b)
	}
	if got := readHead(t, workspace, nativeCP); got != head {
		t.Fatalf("Checkpoint = %s, want the verified head %s", got, head)
	}
	assertNativeReviewDue(t, true)
}

func TestNativeConflictVerificationExhaustionLeavesOneRecordAndEvent(t *testing.T) {
	evs := eventlogtest.Capture(t)
	workspace, graph, tip := planConflict(t)
	var head string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		if head == "" {
			head = resolve(t, tip)
		}
		return contract.Result{Output: `{"build_result":"retry","cause":"test-environment","detail":"full suite exited 137 after the rewrite"}`}, nil
	}}
	for i := 0; i < 2; i++ {
		if err := runConflict(t, graph, worker); err == nil {
			t.Fatalf("attempt %d reported success", i+1)
		}
	}
	b := graph.Bead(conflictID)
	if b.Status != "open" || !bd.PausedBy(b, bd.PausedNotBuilt) || !b.HasLabel(incompleteLabel) {
		t.Fatalf("exhausted Conflict = %+v", b)
	}
	if readHead(t, workspace, "effort/"+conflictID) != head {
		t.Fatal("retained rewrite was lost")
	}
	cs, err := bd.Comments(conflictID)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(commentsWith(t, conflictID, "Not built:")); n != 1 {
		t.Fatalf("Not built records = %d, want exactly 1", n)
	}
	var record string
	for _, c := range cs {
		if strings.HasPrefix(c.Text, "Not built:") {
			record += c.Text
		}
	}
	for _, field := range []string{"Cause:", "Evidence:", "Attempted:", "Outcome:", "Blocker:", "Next trigger:", "exited 137"} {
		if !strings.Contains(record, field) {
			t.Errorf("record lacks %q:\n%s", field, record)
		}
	}
	paused := 0
	for _, e := range *evs {
		if e.Name == "effort.paused" {
			paused++
		}
	}
	if paused != 1 {
		t.Fatalf("effort.paused events = %d, want 1 (%v)", paused, eventlogtest.Names(*evs))
	}
	assertNativeReviewDue(t, false)
}

// A Conflict that failed once and verifies on its native retry closes resolved,
// is unpaused and drops both verification labels.
func TestNativeConflictRetryThenVerifiedClearsHoldAndLabels(t *testing.T) {
	workspace, graph, tip := planConflict(t)
	var head string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		head = resolve(t, tip)
		return contract.Result{Output: `{"build_result":"retry","cause":"local-check","detail":"suite not run after the rewrite"}`}, nil
	}}
	if err := runConflict(t, graph, worker); err == nil {
		t.Fatal("first run reported success")
	}
	if b := graph.Bead(conflictID); b.Status != "open" || !b.HasLabel(retryUsedLabel) || !b.HasLabel(incompleteLabel) {
		t.Fatalf("after the retry = %+v", b)
	}
	// An operator-visible hold from an earlier attempt must not survive a verified close.
	if err := bd.Pause(conflictID, bd.PausedNotBuilt); err != nil {
		t.Fatal(err)
	}
	worker.run = func() (contract.Result, error) {
		if readHead(t, ".", "HEAD") != head {
			t.Fatal("the retry did not resume the saved rewrite")
		}
		return report(head), nil
	}
	if err := runConflict(t, graph, worker); err != nil {
		t.Fatal(err)
	}
	b := graph.Bead(conflictID)
	if b.Status != "closed" || b.CloseReason != bd.ResolvedReason || b.HasLabel(incompleteLabel) || bd.PausedBy(b, bd.PausedNotBuilt) {
		t.Fatalf("verified retry = %+v", b)
	}
	if got := readHead(t, workspace, nativeCP); got != head {
		t.Fatalf("Checkpoint = %s, want %s", got, head)
	}
	assertNativeReviewDue(t, true)
}

// A resolver that left the pinned Base out of the Checkpoint has not resolved the
// rebase, whatever its checks say about the tree it published.
func TestNativeConflictRequiresThePinnedBaseOnTheCheckpoint(t *testing.T) {
	workspace, f := planNativeBuild(t, nativeCheckpoint())
	f.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status, b.CloseReason = "closed", bd.BuiltReason })
	tip := readHead(t, workspace, nativeCP)
	projecttest.WriteFile(t, filepath.Join(workspace, "suite"), "mainline moved")
	projecttest.Commit(t, workspace)
	mainTip := readHead(t, workspace, "main")
	f.Seed(bd.Bead{ID: conflictID, Kind: contract.KindConflict, Parent: nativeCPID, Status: "open",
		Description: "rebase conflict: the Checkpoint would not rebase onto mainline.\nBase: " + mainTip + "\nTip: " + tip})
	hold(t, conflictID)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return report(resolve(t, tip)), nil // publishes a rewrite that never rebased onto Base
	}}
	if err := runConflict(t, f, worker); err == nil {
		t.Fatal("a rewrite that omits the pinned Base was accepted")
	}
	if b := f.Bead(conflictID); b.Status != "open" || !b.HasLabel(incompleteLabel) || !b.HasLabel(retryUsedLabel) {
		t.Fatalf("Conflict = %+v", b)
	}
	if got := commentsWith(t, conflictID, "Verification retry: "); len(got) != 1 || !strings.Contains(got[0], "pinned Base") {
		t.Fatalf("retry text = %q", got)
	}
	assertNativeReviewDue(t, false)
}

func TestNativeConflictRejectsNoChangeClaim(t *testing.T) {
	_, graph, tip := planConflict(t)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return withEvidence(report(resolve(t, tip)), "commit "+tip), nil
	}}
	if err := runConflict(t, graph, worker); err == nil {
		t.Fatal("a Conflict result with no_change was accepted")
	}
	b := graph.Bead(conflictID)
	if b.Status != "open" || !b.HasLabel(incompleteLabel) || !b.HasLabel(retryUsedLabel) {
		t.Fatalf("Conflict = %+v", b)
	}
	if got := commentsWith(t, conflictID, "Verification retry: "); len(got) != 1 || !strings.Contains(got[0], "no_change") {
		t.Fatalf("retry text = %q", got)
	}
}

// A resolver whose integrate stopped at a refusal exit (held, landed, off-pin, no cut
// point) returns with its rewrite off the Checkpoint. That is not a failed
// verification: the effort backstop must still settle the refusal as it did before
// the verified-result gate (ADR 0468), so the bead takes no retry and no hold, and
// the loop does not count it.
func TestNativeConflictStoppedAtAnIntegrateRefusalReachesTheBackstopArms(t *testing.T) {
	for _, name := range []string{"verified report, rewrite unpublished", "plain note, rewrite unpublished"} {
		for _, c := range []struct {
			arm      string
			stranded bool
			kept     bool
		}{{"settled by a refusal arm", true, true}, {"clean integrate", false, true}} {
			t.Run(name+"/"+c.arm, func(t *testing.T) {
				workspace, graph, _ := planConflict(t)
				var head string
				worker := nativeBuildWorker{run: func() (contract.Result, error) {
					head = editBuild(t, "resolved, integrate refused")
					if name == "plain note, rewrite unpublished" {
						return contract.Result{Output: "integrate exited 3: the container already landed; noted on the bead"}, nil
					}
					return report(head), nil
				}}
				out, calls, err := runConflictCalls(t, graph, worker, func() (bool, bool) { return c.stranded, c.kept })
				if err == nil {
					t.Fatal("an unpublished Conflict rewrite reported success")
				}
				if calls.unverified != 1 || len(calls.failed) != 0 {
					t.Fatalf("backstop calls = %+v, want exactly one BackstopUnverified and no failed Backstop", calls)
				}
				b := graph.Bead(conflictID)
				if b.Status != "open" || bd.Paused(b) || b.HasLabel(retryUsedLabel) || b.HasLabel(bd.ConflictUnpublishedLabel) {
					t.Fatalf("a refusal must take no retry, no hold and leave no marker: %+v", b)
				}
				if got := commentsWith(t, conflictID, "Not built: "); len(got) != 0 {
					t.Fatalf("a refusal was recorded as a hold: %q", got)
				}
				if out.Stranded != c.stranded || out.VerifyRetry == c.stranded {
					t.Fatalf("outcome = %+v, want Stranded=%v and VerifyRetry=%v", out, c.stranded, !c.stranded)
				}
				if got := readHead(t, workspace, "effort/"+conflictID); got != head {
					t.Fatal("the resolver's committed work was lost")
				}
				assertNativeReviewDue(t, false)
			})
		}
	}
}

// Skipping the integrate stays the rule for a failed effort: a resolver that crashed,
// or reported a retry, never gets its unpublished work squashed by the backstop.
func TestNativeConflictFailureStillSkipsTheBackstopIntegrate(t *testing.T) {
	for _, name := range []string{"crash", "retry report"} {
		t.Run(name, func(t *testing.T) {
			_, graph, _ := planConflict(t)
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				editBuild(t, "unpublished work")
				if name == "crash" {
					return contract.Result{Exit: 1}, nil
				}
				return contract.Result{Output: `{"build_result":"retry","cause":"local-check","detail":"suite not run after the rewrite"}`}, nil
			}}
			_, calls, err := runConflictCalls(t, graph, worker, func() (bool, bool) { return false, true })
			if err == nil {
				t.Fatal("a failed resolver reported success")
			}
			if calls.unverified != 0 || !slices.Equal(calls.failed, []bool{true}) {
				t.Fatalf("backstop calls = %+v, want one failed Backstop and no BackstopUnverified", calls)
			}
			if graph.Bead(conflictID).HasLabel(bd.ConflictUnpublishedLabel) {
				t.Fatal("a failure left the unpublished marker")
			}
		})
	}
}
