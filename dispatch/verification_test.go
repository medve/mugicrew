package dispatch

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

const (
	retryUsedLabel  = "build:verification-retry-used"
	incompleteLabel = "build:verification-incomplete"
)

func nativeCheckpoint() bd.Bead {
	return bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
}

// report builds a verified attestation for head with the named per-field overrides.
func report(head string, replace ...string) contract.Result {
	out := fmt.Sprintf(`{"build_result":"verified","head":%q,"checks":[{"name":"negative pgTAP","status":"passed","evidence":"expected rejection observed"},{"name":"hurl contract","status":"passed","evidence":"hurl exit 0"}],"build_check":{"status":"passed","evidence":"typecheck ok"},"full_suite":{"status":"passed","evidence":"suite passed"},"self_review":{"status":"passed","evidence":"reviewed"}}`, head)
	for i := 0; i+1 < len(replace); i += 2 {
		if !strings.Contains(out, replace[i]) {
			panic("fixture does not contain " + replace[i])
		}
		out = strings.Replace(out, replace[i], replace[i+1], 1)
	}
	return contract.Result{Output: out}
}

func requireUnfinished(t *testing.T, graph interface{ Bead(string) bd.Bead }, workspace, base, retained string) bd.Bead {
	t.Helper()
	b := graph.Bead(nativeBuildID)
	if b.Status != "open" {
		t.Fatalf("unverified work completed: %+v", b)
	}
	if got := readHead(t, workspace, nativeCP); got != base {
		t.Fatal("unverified work changed the Checkpoint")
	}
	if retained != "" && readHead(t, workspace, nativeEffort) != retained {
		t.Fatal("retained work was lost")
	}
	if !b.HasLabel(incompleteLabel) {
		t.Fatalf("state does not show verification incomplete: %+v", b.Labels)
	}
	assertNativeReviewDue(t, false)
	return b
}

// (a) and (b): a worker that exits 0 never completes on a failed, skipped or
// partial report, whatever the successful part says.
func TestNativeBuildExitZeroWithoutFullVerificationStaysIncomplete(t *testing.T) {
	cases := map[string][]string{
		"one required check failed":        {`"name":"hurl contract","status":"passed"`, `"name":"hurl contract","status":"failed"`},
		"one required check skipped":       {`"name":"hurl contract","status":"passed"`, `"name":"hurl contract","status":"skipped"`},
		"full suite failed":                {`"full_suite":{"status":"passed"`, `"full_suite":{"status":"failed"`},
		"full suite skipped":               {`"full_suite":{"status":"passed"`, `"full_suite":{"status":"skipped"`},
		"build check not run":              {`"build_check":{"status":"passed"`, `"build_check":{"status":"not-run"`},
		"self review not passed":           {`"self_review":{"status":"passed"`, `"self_review":{"status":"pending"`},
		"successful subset names no suite": {`"full_suite":{"status":"passed","evidence":"suite passed"},`, ``},
		"duplicate check hides a failure":  {`"name":"hurl contract"`, `"name":"negative pgTAP"`},
		"evidence is blank":                {`"evidence":"hurl exit 0"`, `"evidence":" "`},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			workspace, graph := planNativeBuild(t, nativeCheckpoint())
			base := readHead(t, workspace, nativeCP)
			var retained string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				retained = editBuild(t, "partly verified fixture")
				return report(retained, edit...), nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("exit 0 with incomplete verification returned success")
			}
			b := requireUnfinished(t, graph, workspace, base, retained)
			if !b.HasLabel(retryUsedLabel) || bd.Paused(b) {
				t.Fatalf("first failure must keep exactly one native continuation: %+v", b.Labels)
			}
		})
	}
}

// (c): verification binds to the exact revision it ran on.
func TestNativeBuildVerificationDoesNotTransferToAnotherRevision(t *testing.T) {
	for _, name := range []string{"newer effort commit", "dirty tree", "Checkpoint moved after verification", "another bead's head"} {
		t.Run(name, func(t *testing.T) {
			workspace, graph := planNativeBuild(t, nativeCheckpoint())
			base := readHead(t, workspace, nativeCP)
			moved := base
			var retained, attested string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				attested = editBuild(t, "verified revision")
				retained = attested
				switch name {
				case "newer effort commit":
					retained = editBuild(t, "unverified later revision")
				case "dirty tree":
					projecttest.WriteFile(t, "stray.txt", "uncommitted")
				case "Checkpoint moved after verification":
					tree := readHead(t, workspace, nativeCP+"^{tree}")
					out, err := exec.Command("git", "-C", workspace, "commit-tree", tree, "-p", base, "-m", "sibling").Output()
					if err != nil {
						t.Fatal(err)
					}
					moved = strings.TrimSpace(string(out))
					projecttest.Git(t, workspace, "update-ref", "refs/heads/"+nativeCP, moved)
				case "another bead's head":
					attested = base
				}
				return report(attested), nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("verification for another revision was accepted")
			}
			b := graph.Bead(nativeBuildID)
			if b.Status != "open" || readHead(t, workspace, nativeCP) != moved {
				t.Fatalf("revision Y was published on revision X evidence: %+v", b)
			}
			if readHead(t, workspace, nativeEffort) != retained {
				t.Fatal("retained work was lost")
			}
			assertNativeReviewDue(t, false)
		})
	}
}

func noChangeWorker(t *testing.T, evidence string, mutate func(head string) string, claim bool) nativeBuildWorker {
	return nativeBuildWorker{run: func() (contract.Result, error) {
		head := readHead(t, ".", "HEAD")
		if mutate != nil {
			head = mutate(head)
		}
		if !claim {
			return report(head), nil
		}
		res := report(head)
		res.Output = strings.Replace(res.Output, `"self_review"`, noChangeJSON(evidence)+`,"self_review"`, 1)
		return res, nil
	}}
}

// (d): the incident of amw-5qi.16.2: the Checkpoint already holds the scope, the
// leaf adds nothing and carries no integration trailer.
func TestNativeBuildVerifiedNoChangeCompletesWithoutSyntheticCommit(t *testing.T) {
	workspace, graph, evidence := planDelivered(t)
	base := readHead(t, workspace, nativeCP)
	if _, err := runNativeBuild(t, graph, noChangeWorker(t, evidence, nil, true), nil); err != nil {
		t.Fatal(err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason || b.HasLabel(incompleteLabel) {
		t.Fatalf("verified no-change Build = %+v", b)
	}
	if got := readHead(t, workspace, nativeCP); got != base {
		t.Fatalf("a no-change Build moved the Checkpoint to %s", got)
	}
	// Independent review still runs at the Checkpoint.
	assertNativeReviewDue(t, true)
}

func TestNativeBuildNoChangeStillRefusesUnprovenOrUnverifiedClaims(t *testing.T) {
	for _, name := range []string{"unclaimed no-op", "stale head", "dirty tree", "failed check", "claim but effort changed the tree", "blank evidence"} {
		t.Run(name, func(t *testing.T) {
			workspace, graph, evidence := planDelivered(t)
			base := readHead(t, workspace, nativeCP)
			var retained string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				head := readHead(t, ".", "HEAD")
				retained = head
				res := report(head)
				claim := func(r contract.Result, evidence string) contract.Result {
					r.Output = strings.Replace(r.Output, `"self_review"`, `"no_change":{"evidence":"`+evidence+`"},"self_review"`, 1)
					return r
				}
				switch name {
				case "unclaimed no-op":
				case "stale head":
					res = claim(report(strings.Repeat("a", 40)), evidence)
				case "dirty tree":
					projecttest.WriteFile(t, "stray.txt", "uncommitted")
					res = claim(res, evidence)
				case "failed check":
					res = claim(report(head, `"name":"hurl contract","status":"passed"`, `"name":"hurl contract","status":"failed"`), evidence)
				case "claim but effort changed the tree":
					retained = editBuild(t, "real work")
					res = claim(report(retained), evidence)
				case "blank evidence":
					res = claim(res, " ")
				}
				return res, nil
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("unproven no-change claim completed")
			}
			requireUnfinished(t, graph, workspace, base, retained)
		})
	}
}

// A code-changing integration keeps its provenance trailer even when it carries a no_change claim
// it does not meet, and the real change is never published as a no-op.
func TestNativeBuildNoChangeClaimCannotPublishChangedTree(t *testing.T) {
	workspace, graph, evidence := planDelivered(t)
	base := readHead(t, workspace, nativeCP)
	retained := ""
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		retained = editBuild(t, "changed tree")
		res := report(retained)
		res.Output = strings.Replace(res.Output, `"self_review"`, noChangeJSON(evidence)+`,"self_review"`, 1)
		return res, nil
	}}
	if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
		t.Fatal("changed tree accepted as no-change")
	}
	if got := readHead(t, workspace, nativeCP); got != base {
		t.Fatal("changed tree reached the Checkpoint")
	}
	// The honest report publishes with the Build trailer.
	worker.run = func() (contract.Result, error) { return report(retained), nil }
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	msg, err := exec.Command("git", "-C", workspace, "log", "-1", "--format=%B", nativeCP).Output()
	if err != nil || !strings.Contains(string(msg), git.TrailerFor(string(contract.KindBuild), nativeBuildID)) {
		t.Fatalf("integration lost its provenance trailer: %q, %v", msg, err)
	}
}

// (e): one native retry, then one actionable record and one attention event.
func TestNativeBuildRetryExhaustionLeavesOneActionableRecordAndOneEvent(t *testing.T) {
	evs := eventlogtest.Capture(t)
	workspace, graph := planNativeBuild(t, nativeCheckpoint())
	base := readHead(t, workspace, nativeCP)
	var retained string
	worker := nativeBuildWorker{run: func() (contract.Result, error) {
		if retained == "" {
			retained = editBuild(t, "retained work")
		}
		return contract.Result{Output: `{"build_result":"retry","cause":"test-environment","detail":"negative pgTAP never ran: migration runner exited 137"}`}, nil
	}}
	for i := 0; i < 2; i++ {
		if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
			t.Fatalf("attempt %d reported success", i+1)
		}
	}
	b := requireUnfinished(t, graph, workspace, base, retained)
	if !bd.PausedBy(b, bd.PausedNotBuilt) {
		t.Fatalf("exhaustion must be a visible pause, not a wait: %+v", b.Labels)
	}
	cs, err := bd.Comments(nativeBuildID)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(commentsWith(t, nativeBuildID, "Not built:")); n != 1 {
		t.Fatalf("Not built records = %d, want exactly 1", n)
	}
	var record string
	for _, c := range cs {
		if strings.HasPrefix(c.Text, "Not built:") {
			record += c.Text
		}
	}
	for _, field := range []string{"Cause:", "Evidence:", "Attempted:", "Outcome:", "Blocker:", "Next trigger:", "migration runner exited 137", "effort/" + nativeBuildID} {
		if !strings.Contains(record, field) {
			t.Errorf("record lacks %q:\n%s", field, record)
		}
	}
	paused := 0
	for _, e := range *evs {
		if e.Name == "effort.paused" {
			paused++
			if e.Attrs["cause"] != bd.PausedNotBuilt || e.Attrs["verification"] != "incomplete" || e.Attrs["next_trigger"] == "" {
				t.Errorf("attention event = %+v", e.Attrs)
			}
		}
	}
	if paused != 1 {
		t.Fatalf("effort.paused events = %d, want exactly 1 (events %v)", paused, eventlogtest.Names(*evs))
	}
	// Run-now after the operator repaired the cause still works and clears the incomplete marker.
	if err := bd.Unpause(nativeBuildID, bd.PausedNotBuilt); err != nil {
		t.Fatal(err)
	}
	worker.run = func() (contract.Result, error) { return report(retained), nil }
	if _, err := runNativeBuild(t, graph, worker, nil); err != nil {
		t.Fatal(err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.HasLabel(incompleteLabel) {
		t.Fatalf("verified retry = %+v", b)
	}
}

// (f): holds and provider allowance never consume the budget or leave an incomplete record.
func TestNativeBuildManualHoldAndProviderLimitConsumeNoRetry(t *testing.T) {
	for _, name := range []string{"manual hold during run", "provider limit", "provider error"} {
		t.Run(name, func(t *testing.T) {
			evs := eventlogtest.Capture(t)
			workspace, graph := planNativeBuild(t, nativeCheckpoint())
			base := readHead(t, workspace, nativeCP)
			var retained string
			worker := nativeBuildWorker{run: func() (contract.Result, error) {
				retained = editBuild(t, "work kept under a hold")
				bad := contract.Result{Output: "no structured report"}
				switch name {
				case "manual hold during run":
					if err := bd.Pause(nativeBuildID, bd.PausedManual); err != nil {
						t.Fatal(err)
					}
					return bad, nil
				case "provider limit":
					return bad, &contract.LimitError{Limit: contract.Limit{ResetsAt: time.Now().Add(time.Hour)}, Err: errors.New("limit")}
				}
				return bad, errors.New("provider failed")
			}}
			if _, err := runNativeBuild(t, graph, worker, nil); err == nil {
				t.Fatal("expected an error")
			}
			b := graph.Bead(nativeBuildID)
			if b.HasLabel(retryUsedLabel) || b.Status != "open" {
				t.Fatalf("budget consumed or bead closed: %+v", b)
			}
			if name == "manual hold during run" && !bd.PausedBy(b, bd.PausedManual) {
				t.Fatal("manual hold was replaced")
			}
			if readHead(t, workspace, nativeCP) != base || readHead(t, workspace, nativeEffort) != retained {
				t.Fatal("work was not preserved")
			}
			if slices.Contains(eventlogtest.Names(*evs), "effort.paused") {
				t.Fatal("a hold or limit raised a verification attention event")
			}
		})
	}
}

// noChangeJSON is a no_change claim carrying evidence.
func noChangeJSON(evidence string) string {
	return `"no_change":{"evidence":` + quote(evidence) + `}`
}

// planDelivered is a Build leaf whose scope a closed sibling already delivered on the
// Checkpoint (the CLW-3437 shape), with the evidence a worker would cite.
func planDelivered(t *testing.T) (workspace string, graph *bdtest.Fake, evidence string) {
	t.Helper()
	workspace, graph = planNativeBuild(t, nativeCheckpoint())
	tip := deliverSibling(t, workspace, graph)
	return workspace, graph, "ws-sibling delivered the scope; Checkpoint head " + tip
}
