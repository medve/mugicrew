package dispatch

import (
	"io"
	"os"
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
	workspace, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := bd.Claim(conflictID); err != nil {
		t.Fatal(err)
	}
	// The real backstop deletes the effort branch once the rewrite is published
	// and the bead closed; a failed effort keeps it.
	prevBackstop := backstop
	t.Cleanup(func() { backstop = prevBackstop })
	backstop = func(_ bd.Bead, _ string, failed bool, teardown func(), _ io.Writer, _ bd.Serializer, _ ...any) (bool, bool) {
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
	_, err = Dispatch(nil, franky.Franky{}, b, io.Discard, NewEffortID(), nil)
	return err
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
	for _, name := range []string{"no report", "check failed", "full suite skipped", "attested another head", "dirty after integrate", "never integrated", "retry report"} {
		t.Run(name, func(t *testing.T) {
			workspace, graph, tip := planConflict(t)
			var head string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				if name == "never integrated" {
					head = editBuild(t, "resolved but unpublished")
					return report(head), nil
				}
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
