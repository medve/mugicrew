package dispatch

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func withMarker(g interface{ Mutate(string, func(*bd.Bead)) }) {
	g.Mutate(conflictID, func(b *bd.Bead) { b.Labels = append(b.Labels, bd.ConflictUnpublishedLabel) })
}

// The marker is valid for the run that wrote it only. A stale one (a bd hiccup, a
// crash) must never send a later hold, crash, manual hold or provider limit through
// BackstopUnverified: that would publish a rewrite nobody verified.
func TestNativeConflictStaleMarkerNeverReachesTheUnverifiedBackstop(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T) (contract.Result, error)
	}{
		{"explicit hold", func(t *testing.T) (contract.Result, error) {
			editBuild(t, "unverified rewrite, never integrated")
			return contract.Result{Output: `{"build_result":"hold","detail":"needs a decision about the schema"}`}, nil
		}},
		{"crash", func(t *testing.T) (contract.Result, error) {
			editBuild(t, "unverified rewrite, never integrated")
			return contract.Result{Exit: 1}, nil
		}},
		{"manual hold during the run", func(t *testing.T) (contract.Result, error) {
			editBuild(t, "unverified rewrite, never integrated")
			if err := bd.Pause(conflictID, bd.PausedManual); err != nil {
				t.Fatal(err)
			}
			return contract.Result{Output: "no structured report"}, nil
		}},
		{"provider limit", func(t *testing.T) (contract.Result, error) {
			editBuild(t, "unverified rewrite, never integrated")
			return contract.Result{}, &contract.LimitError{Limit: contract.Limit{ResetsAt: time.Now().Add(time.Hour)}, Err: errors.New("limit")}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, graph, _ := planConflict(t)
			withMarker(graph)
			worker := nativeBuildWorker{run: func() (contract.Result, error) { return c.run(t) }}
			_, calls, _ := runConflictCalls(t, graph, worker, func() (bool, bool) { return false, true })
			if calls.unverified != 0 {
				t.Fatalf("a stale marker published an unverified rewrite through BackstopUnverified: %+v", calls)
			}
			if graph.Bead(conflictID).HasLabel(bd.ConflictUnpublishedLabel) {
				t.Fatal("the stale marker survived the run")
			}
		})
	}
}

// A marker left by a deferral whose one-shot removal failed is cleared before the next
// run spawns; when that clear fails too, nothing spawns and the effort stays failed.
func TestNativeConflictMarkerSurvivingAFailedRemovalCannotMisrouteTheNextRun(t *testing.T) {
	deferral := nativeBuildWorker{run: func() (contract.Result, error) {
		editBuild(t, "rewrite, integrate refused")
		return contract.Result{Output: "integrate exited 3: the container already landed; noted on the bead"}, nil
	}}
	crash := func(ran *bool) nativeBuildWorker {
		return nativeBuildWorker{run: func() (contract.Result, error) { *ran = true; return contract.Result{Exit: 1}, nil }}
	}
	t.Run("removal heals", func(t *testing.T) {
		eventlogtest.Capture(t)
		_, graph, _ := planConflict(t)
		graph.FailOn("RemoveLabel", conflictID, errors.New("bd down"))
		if _, calls, err := runConflictCalls(t, graph, deferral, func() (bool, bool) { return false, true }); err == nil || calls.unverified != 1 {
			t.Fatalf("setup: run 1 = %+v, %v", calls, err)
		}
		if !graph.Bead(conflictID).HasLabel(bd.ConflictUnpublishedLabel) {
			t.Fatal("setup: the marker should have survived the failed removal")
		}
		graph.Heal("RemoveLabel", conflictID)
		ran := false
		_, calls, err := runConflictCalls(t, graph, crash(&ran), func() (bool, bool) { return false, true })
		if err == nil || !ran || calls.unverified != 0 || !equalBools(calls.failed, true) {
			t.Fatalf("run 2 = ran %v, %+v, %v; want a crash through the failed Backstop only", ran, calls, err)
		}
		if graph.Bead(conflictID).HasLabel(bd.ConflictUnpublishedLabel) {
			t.Fatal("the stale marker survived run 2")
		}
	})
	t.Run("removal keeps failing", func(t *testing.T) {
		eventlogtest.Capture(t)
		_, graph, _ := planConflict(t)
		graph.FailOn("RemoveLabel", conflictID, errors.New("bd down"))
		if _, _, err := runConflictCalls(t, graph, deferral, func() (bool, bool) { return false, true }); err == nil {
			t.Fatal("setup: run 1 should defer")
		}
		ran := false
		_, calls, err := runConflictCalls(t, graph, crash(&ran), func() (bool, bool) { return false, true })
		if err == nil || ran || calls.unverified != 0 {
			t.Fatalf("run 2 = ran %v, %+v, %v; want no spawn and no unverified backstop", ran, calls, err)
		}
	})
}

func equalBools(got []bool, want ...bool) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// A resolver that commits every run but never integrates cannot loop: the first return
// is deferred to the backstop, the second is one hold record and one event, and the
// held Conflict reaches no backstop integrate.
func TestNativeConflictDeferralIsBoundedToOne(t *testing.T) {
	evs := eventlogtest.Capture(t)
	workspace, graph, _ := planConflict(t)
	n := 0
	forgetful := nativeBuildWorker{run: func() (contract.Result, error) {
		n++
		editBuild(t, fmt.Sprintf("unpublished rewrite %d", n))
		return contract.Result{Output: "I rewrote the Checkpoint; did not run integrate"}, nil
	}}
	publish := func() (bool, bool) { // the backstop's clean arm: the effort HEAD becomes the Checkpoint
		projecttest.Git(t, workspace, "update-ref", "refs/heads/"+nativeCP, readHead(t, workspace, "effort/"+conflictID))
		return false, true
	}
	out, calls, err := runConflictCalls(t, graph, forgetful, publish)
	if err == nil || calls.unverified != 1 || !out.VerifyRetry {
		t.Fatalf("run 1 = %+v, %+v, %v; want one deferral", out, calls, err)
	}
	b := graph.Bead(conflictID)
	if b.Status != "open" || bd.Paused(b) || !b.HasLabel(bd.ConflictDeferredLabel) || !b.HasLabel(incompleteLabel) {
		t.Fatalf("after the deferral: %+v", b)
	}
	out, calls, err = runConflictCalls(t, graph, forgetful, publish)
	if err == nil || calls.unverified != 0 || !equalBools(calls.failed, true) {
		t.Fatalf("run 2 = %+v, %+v, %v; want a hold that skips the integrate", out, calls, err)
	}
	b = graph.Bead(conflictID)
	if !bd.PausedBy(b, bd.PausedNotBuilt) || b.Status != "open" || !out.Stranded || out.VerifyRetry {
		t.Fatalf("after the second return: %+v, %+v", b, out)
	}
	if got := commentsWith(t, conflictID, "Not built: "); len(got) != 1 || !strings.Contains(got[0], "conflict-unpublished") {
		t.Fatalf("hold records = %q, want one naming conflict-unpublished", got)
	}
	if n := countEvents(*evs, "effort.paused"); n != 1 {
		t.Fatalf("effort.paused events = %d, want 1", n)
	}
	if b.HasLabel(retryUsedLabel) {
		t.Fatal("a deferral must not spend the verification retry")
	}
}

// A deferral records the incomplete verification and consumes its one-shot marker.
func TestNativeConflictDeferralLeavesIncompleteAndConsumesTheMarker(t *testing.T) {
	_, graph, _ := planConflict(t)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		editBuild(t, "rewrite, integrate refused")
		return contract.Result{Output: "integrate exited 3: the container already landed"}, nil
	}}
	_, calls, err := runConflictCalls(t, graph, worker, func() (bool, bool) { return false, true })
	b := graph.Bead(conflictID)
	if err == nil || calls.unverified != 1 {
		t.Fatalf("not deferred: err=%v calls=%+v", err, calls)
	}
	if !b.HasLabel(incompleteLabel) {
		t.Fatalf("deferred Conflict does not show verification incomplete: %v", b.Labels)
	}
	if b.HasLabel(bd.ConflictUnpublishedLabel) {
		t.Fatalf("marker was not consumed: %v", b.Labels)
	}
}

// The landed and off-pin moot arms close a deferred Conflict. A close ends the
// verification record, so no incomplete or deferral label stays on the closed bead.
func TestNativeConflictClosedByTheBackstopClearsItsVerificationRecord(t *testing.T) {
	_, graph, _ := planConflict(t)
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		editBuild(t, "rewrite, integrate refused")
		return contract.Result{Output: "integrate exited 3: the container already landed"}, nil
	}}
	_, calls, err := runConflictCalls(t, graph, worker, func() (bool, bool) {
		if err := bd.Close(conflictID, "obsolete: container already landed"); err != nil {
			t.Fatal(err)
		}
		return false, true
	})
	if err == nil || calls.unverified != 1 {
		t.Fatalf("not deferred: err=%v calls=%+v", err, calls)
	}
	b := graph.Bead(conflictID)
	if b.Status != "closed" || b.HasLabel(incompleteLabel) || b.HasLabel(bd.ConflictDeferredLabel) || b.HasLabel(bd.ConflictUnpublishedLabel) {
		t.Fatalf("closed deferred Conflict kept its record: %+v", b)
	}
}

// A stale marker, then a verified published run: the Conflict closes and keeps none of it.
func TestNativeConflictVerifiedRunClearsAStaleMarker(t *testing.T) {
	_, graph, tip := planConflict(t)
	withMarker(graph)
	worker := nativeBuildWorker{run: func() (contract.Result, error) { return report(resolve(t, tip)), nil }}
	if err := runConflict(t, graph, worker); err != nil {
		t.Fatal(err)
	}
	b := graph.Bead(conflictID)
	if b.Status != "closed" || b.CloseReason != bd.ResolvedReason {
		t.Fatalf("Conflict = %+v", b)
	}
	if b.HasLabel(bd.ConflictUnpublishedLabel) || b.HasLabel(bd.ConflictDeferredLabel) {
		t.Fatalf("a closed Conflict keeps stale labels: %v", b.Labels)
	}
}

// A pinned Critique rewrite is the work: no_change is refused even with valid evidence,
// as one native retry, never a close and never an immediate hold.
func TestNativePinnedCritiqueNoChangeWithValidEvidenceTakesTheRetry(t *testing.T) {
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Status = "open" })
	tip := deliverSibling(t, workspace, graph)
	projecttest.WriteFile(t, workspace+"/mainline.txt", "new mainline work")
	projecttest.Commit(t, workspace)
	base := readHead(t, workspace, "HEAD")
	graph.Mutate(nativeBuildID, func(b *bd.Bead) {
		b.Kind = contract.KindCritique
		b.Description = "Base: " + base + "\nTip: " + tip
	})
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		return withEvidence(report(readHead(t, ".", "HEAD")), "ws-sibling delivered it; commit "+tip), nil
	}}
	out, err := runNativeBuild(t, graph, worker, nil)
	b := graph.Bead(nativeBuildID)
	if err == nil || b.Status != "open" || bd.Paused(b) || !b.HasLabel(retryUsedLabel) || !out.VerifyRetry {
		t.Fatalf("a pinned Critique no_change must be one native retry: err=%v %+v, %+v", err, b, out)
	}
}
