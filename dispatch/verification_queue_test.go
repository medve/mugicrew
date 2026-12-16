package dispatch

import (
	"encoding/json"
	"fmt"
	"jayulabs.org/mugicrew/internal/projecttest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/codex"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/testqueue"
)

func verifyTestSuiteRuntime(runtime string) error {
	if runtime == "fixture-runtime" {
		return nil
	}
	return codex.VerifyVerificationRuntime(runtime)
}

func TestNativeBuildKeepsDirectVerificationForUnsupportedHarness(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	workspace, graph := planNativeBuild(t, cp)
	var prompt string
	worker := nativeBuildWorker{prompt: &prompt, run: func() (contract.Result, error) {
		if strings.Contains(prompt, `"build_result":"queue-test"`) {
			t.Fatal("a harness without the named runtime offered controller execution")
		}
		return buildAttestation(editBuild(t, "ordinary verification"), "passed"), nil
	}}
	ctx := WithTestQueue(nil, filepath.Join(workspace, ".git"))
	if out, err := runNativeBuildIn(t, ctx, graph, worker, nil); err != nil || out.TestWait {
		t.Fatalf("direct verification = %+v, %v", out, err)
	}
}

func TestNativeBuildYieldsAndContinuesWithActualQueueResult(t *testing.T) {
	testNativeBuildContinuesWithQueueReceipt(t, false)
}

func TestRunNowReceivesResultWithoutNewQueuePermission(t *testing.T) {
	testNativeBuildContinuesWithQueueReceipt(t, true)
}

func TestNativeBuildReceivesBoundedHistoricalQueueReceipts(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	workspace, graph := planNativeBuild(t, cp,
		bd.Bead{ID: "ws-prior-critique", Kind: contract.KindCritique, Parent: cp.ID, Status: "closed"},
		bd.Bead{ID: "ws-future-build", Kind: contract.KindBuild, Parent: cp.ID, Status: "open"},
		bd.Bead{ID: "ws-other-build", Kind: contract.KindBuild, Parent: "ws-other-checkpoint", Status: "closed"},
	)
	q := testqueue.AtCommon(filepath.Join(workspace, ".git"))
	oldHead := strings.Repeat("a", 40)
	record := func(owner string, attempt int) string {
		t.Helper()
		id, err := q.SubmitRejected(testqueue.Request{
			Owner: owner, Head: oldHead, Root: workspace, Dir: workspace, Attempt: attempt,
			Runtime: "fixture-runtime", Argv: []string{"env", "SECRET=history-argument", "make", "test-api"},
		}, testqueue.Rejection{Cause: "fixture", Message: "private runner output"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	stale := record(nativeBuildID, 1)
	record(nativeBuildID, 2)
	record(nativeBuildID, 3)
	latest := record(nativeBuildID, 4)
	sibling := record("ws-prior-critique", 1)
	future := record("ws-future-build", 1)
	foreign := record("ws-other-build", 1)

	var prompt string
	worker := nativeBuildWorker{prompt: &prompt, run: func() (contract.Result, error) {
		for _, want := range []string{"Earlier local test receipts", oldHead, latest, sibling, "make test-api", "exit -1", "rejected.log", "exact command, scope, base, runtime and current revision"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("history prompt omitted %q", want)
			}
		}
		for _, absent := range []string{stale, future, foreign, "history-argument", "private runner output", "original stage is continuing"} {
			if strings.Contains(prompt, absent) {
				t.Errorf("history prompt included %q", absent)
			}
		}
		return buildAttestation(editBuild(t, "ordinary verification"), "passed"), nil
	}}
	if out, err := runNativeBuildIn(t, nil, graph, worker, nil); err != nil || out.TestWait {
		t.Fatalf("direct verification = %+v, %v", out, err)
	}
}

func testNativeBuildContinuesWithQueueReceipt(t *testing.T, runNow bool) {
	t.Helper()
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	draft := bdtest.Draft(nativeBuildID, bd.Bead{ID: "ws-draft", Kind: contract.KindCritique, Parent: nativeCPID})
	workspace, graph := planNativeBuild(t, cp, draft)
	base := readHead(t, workspace, nativeCP)
	testRelease := filepath.Join(t.TempDir(), "release")
	t.Cleanup(func() { _ = os.WriteFile(testRelease, nil, 0600) })
	common := filepath.Join(workspace, ".git")
	ctx := WithTestQueue(nil, common)
	q := testqueue.AtCommon(common)
	var prompt, head, wt string
	runtime := os.Getenv("MUGICREW_TEST_QUEUE_LIVE_RUNTIME")
	if runtime == "" {
		runtime = "fixture-runtime"
	}
	worker := nativeBuildWorker{prompt: &prompt, runtime: runtime, run: func() (contract.Result, error) {
		if !strings.Contains(prompt, `"build_result":"queue-test"`) || strings.Contains(prompt, "wait for the slot") {
			t.Fatal("worker did not get the native queue handoff")
		}
		data := []byte("test-api:\n\t@until test -e \"$(RELEASE)\"; do sleep 0.02; done\n\t@echo Corpus API fixture passed\n")
		if err := os.WriteFile("Makefile", data, 0600); err != nil {
			t.Fatal(err)
		}
		head = editBuild(t, "migration fixture")
		wt, _ = os.Getwd()
		result, err := json.Marshal(map[string]any{
			"build_result": "queue-test", "head": head, "attempt": 1,
			"command": []string{"make", "test-api", "RELEASE=" + testRelease},
		})
		return contract.Result{Output: string(result)}, err
	}}
	out, err := runNativeBuildIn(t, ctx, graph, worker, nil)
	if err != nil || !out.TestWait {
		t.Fatalf("yield = %+v, %v", out, err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "open" || bd.Paused(b) || b.HasLabel(bd.VerificationRetryUsedLabel) {
		t.Fatalf("yield used a claim or retry: %+v", b)
	}
	if got := graph.Bead(draft.ID); got.Status != "deferred" {
		t.Fatalf("yield applied Draft cleanup or publication: %+v", got)
	}
	if got := readHead(t, workspace, nativeCP); got != base {
		t.Fatalf("yield published unverified %s", got)
	}
	if e, err := q.Latest(nativeBuildID); err != nil || e.Status != testqueue.Queued || e.Root != wt || e.Head != head {
		t.Fatalf("saved request = %+v, %v", e, err)
	}
	// Even a direct run-now attempt cannot touch the waiting checkout or
	// start a second model turn.
	worker.run = func() (contract.Result, error) { t.Fatal("waiting stage resumed early"); return contract.Result{}, nil }
	if out, err := runNativeBuild(t, graph, worker, nil); err != nil || !out.TestWait {
		t.Fatalf("waiting stage = %+v, %v", out, err)
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Poll(testqueue.Limits{Heavy: 1, Light: 2}, func(testqueue.Entry) (int, bool) { return 0, true }, executable); err != nil {
		t.Fatal(err)
	}
	if e, err := q.Latest(nativeBuildID); err != nil || e.Status != testqueue.Running {
		t.Fatalf("detached test not running: %+v, %v", e, err)
	}
	if err := bd.Pause(nativeBuildID, bd.PausedManual); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(testRelease, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var result *testqueue.Result
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		e, err := q.Latest(nativeBuildID)
		if err != nil {
			t.Fatal(err)
		}
		if e.Result != nil {
			result = e.Result
			break
		}
	}
	if result == nil || result.Exit != 0 {
		t.Fatalf("actual test result = %+v", result)
	}
	if b := graph.Bead(nativeBuildID); !bd.PausedBy(b, bd.PausedManual) || b.Status != "open" {
		t.Fatalf("completed test changed manual hold: %+v", b)
	}
	if err := bd.Unpause(nativeBuildID, bd.PausedManual); err != nil {
		t.Fatal(err)
	}
	worker.run = func() (contract.Result, error) {
		cwd, _ := os.Getwd()
		if cwd != wt || readHead(t, ".", "HEAD") != head || !strings.Contains(prompt, result.Log) || !strings.Contains(prompt, "Exit: 0") {
			t.Fatalf("continuation did not receive saved checkout or actual result: %s", cwd)
		}
		if strings.Count(prompt, result.Log) != 1 {
			t.Fatal("the resumed test receipt was repeated in history")
		}
		if enabled := strings.Contains(prompt, `"build_result":"queue-test"`); enabled == runNow {
			t.Fatalf("queue submission enabled = %v during direct run-now = %v", enabled, runNow)
		}
		return buildAttestation(head, "passed"), nil
	}
	if runNow {
		// The resume receipt is read-only. Even a direct call cannot discover a
		// queue from cwd and orphan a new test while there is no loop.
		ctx = nil
		saved, err := q.Latest(nativeBuildID)
		if err != nil {
			t.Fatal(err)
		}
		saved.Attempt++
		if err := submitVerification(graph.Bead(nativeBuildID), wt, testqueue.Queue{}, saved.Request); err == nil {
			t.Fatal("run-now accepted a request without a servicing loop")
		}
	}
	if out, err := runNativeBuildIn(t, ctx, graph, worker, nil); err != nil || out.TestWait {
		t.Fatalf("verified continuation = %+v, %v", out, err)
	}
	if b := graph.Bead(nativeBuildID); b.Status != "closed" || b.CloseReason != bd.BuiltReason || b.HasLabel(bd.VerificationRetryUsedLabel) {
		t.Fatalf("continued Build = %+v", b)
	}
	if got := graph.Bead(draft.ID); got.Status != "open" {
		t.Fatalf("Draft did not reach ordinary publication: %+v", got)
	}
	if entries, err := q.Entries(); err != nil || len(entries) != 1 {
		t.Fatalf("continuation submitted unexpected requests: %+v, %v", entries, err)
	}
}

func projectNxFixture(t *testing.T, dir string) {
	bin := t.TempDir()
	pnpm := filepath.Join(bin, "pnpm")
	projecttest.WriteFile(t, pnpm, "#!/bin/sh\ntest \"$*\" = 'exec true' && test ! -e stale\n")
	if err := os.Chmod(pnpm, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Helper()
	t.Setenv("CASELAW_WORKTREE_DEPENDENCIES_FROM", "")
	projecttest.WriteFile(t, filepath.Join(dir, ".gitignore"), "node_modules\n")
	projecttest.WriteFile(t, filepath.Join(dir, "pnpm-lock.yaml"), "fixture")
	nx := filepath.Join(dir, "node_modules/.bin/nx")
	projecttest.WriteFile(t, nx, "#!/bin/sh\nexit 0")
	if err := os.Chmod(nx, 0755); err != nil {
		t.Fatal(err)
	}
}

func readyReport(head, repair string) contract.Result {
	return contract.Result{Output: fmt.Sprintf(`{"build_result":"ready","head":%q,"checks":[{"name":"focused","status":"passed","evidence":"observed expected rejection"}],"build_check":{"status":"not-applicable","evidence":"fixture"},"self_review":{"status":"passed","evidence":"reviewed diff"},"detail":%q}`, head, repair)}
}

func TestPlannedCheckUsesQueueAndReturnsFocusedFailure(t *testing.T) {
	spec := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: "Acceptance IDs: AC1 AC2\nVerify AC1 | project-files | rejection on invalid input\nVerify AC2 | deployed | pending rollout"}

	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true, CausedBy: spec.ID}
	dir, graph := planNativeBuild(t, cp, spec)
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	projectNxFixture(t, dir)
	const helper = "tools/dev-helpers/test-run.sh"
	projecttest.WriteFile(t, helper, `#!/bin/sh
case "$*" in
*--dry-run) echo 'dry-run: pnpm nx run app:test'; for file do case "$file" in *.ts) echo "dry-run:   test $file";; esac; done; exit 0;;
esac
test -x node_modules/.bin/nx && test -n "$TEST_RUN_LOG_DIR" || exit 9
if [ $# -gt 3 ]; then
 echo 'pass  good.spec.ts  1s  /tmp/fixture'
 echo 'fail  bad.spec.ts  1s  /tmp/fixture'
 echo 'test-run: pass=1 fail=1 error=0 skip=0'
 exit 1
fi
echo 'pass  bad.spec.ts  1s  /tmp/fixture'
echo 'test-run: pass=1 fail=0 error=0 skip=0'
`)
	if err := os.Chmod(helper, 0755); err != nil {
		t.Fatal(err)
	}
	projecttest.Commit(t, dir)
	base := readHead(t, dir, "HEAD")
	graph.Mutate(spec.ID, func(s *bd.Bead) {
		s.Metadata = bd.Meta{bd.ReviewedPlan: []byte(fmt.Sprintf("%q", base+"/"+bd.PlanDigest(*s, base)))}
	})
	projecttest.Git(t, dir, "branch", "-f", nativeCP, "HEAD")
	common := filepath.Join(dir, ".git")
	ctx := WithTestQueue(nil, common)
	q := testqueue.AtCommon(common)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var prompt, head string
	worker := nativeBuildWorker{prompt: &prompt, runtime: "fixture-runtime"}
	for step := 0; step < 2; step++ {
		worker.run = func() (contract.Result, error) {
			if !strings.Contains(prompt, "AC1 project-files") {
				t.Fatalf("missing plan: %s", prompt)
			}
			if step == 0 {
				projecttest.WriteFile(t, "good.spec.ts", "fixture")
				projecttest.WriteFile(t, "bad.spec.ts", "fixture")
				projecttest.Commit(t, ".")
				head = readHead(t, ".", "HEAD")
				return readyReport(head, ""), nil
			}
			if !strings.Contains(prompt, "test-run: pass=1 fail=1") || !strings.Contains(prompt, "Exit: 1") {
				t.Fatalf("missing failure receipt: %s", prompt)
			}
			projecttest.WriteFile(t, "bad.spec.ts", "repaired")
			projecttest.Commit(t, ".")
			head = readHead(t, ".", "HEAD")
			return readyReport(head, ""), nil
		}
		out, err := runNativeBuildIn(t, ctx, graph, worker, nil)
		if err != nil || !out.TestWait {
			t.Fatalf("step %d: %+v %v", step, out, err)
		}
		want := []string{helper, ".", "--files", "bad.spec.ts"}
		if step == 0 {
			want = append(want, "good.spec.ts")
		}
		if e, err := q.Latest(nativeBuildID); err != nil || e.Head != head || !slices.Equal(e.Argv, want) {
			t.Fatalf("expected %v, got %v: %v", want, e.Argv, err)
		}
		if err := q.Poll(testqueue.Limits{Heavy: 1, Light: 1}, func(testqueue.Entry) (int, bool) { return 0, true }, exe); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			e, err := q.Latest(nativeBuildID)
			if err != nil || time.Now().After(end) {
				t.Fatalf("queue failed: %v", err)
			}
			if e.Result != nil {
				if e.Result.Exit != 1-step {
					t.Fatalf("step %d result %+v", step, e.Result)
				}
				break
			}
		}
	}
	if graph.Bead(nativeBuildID).Status != "open" {
		t.Fatal("focused check published as final verification")
	}
}

func TestReviewedPlanControlsQueueAndIntegration(t *testing.T) {
	for _, mode := range []string{"chain", "repaired-critique", "retained", "recreated", "changed-runtime", "changed-scope", "legacy", "hold", "malformed", "invalid-delivery", "during-worker", "during-plan", "deferred-during-repair", "deferred-after-submit"} {
		t.Run(mode, func(t *testing.T) { testReviewedPlanResume(t, mode) })
	}
}

func testReviewedPlanResume(t *testing.T, mode string) {
	spec := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: "Acceptance IDs: A B\nVerify A B | project-files | passed"}
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true, CausedBy: spec.ID}
	dir, graph := planNativeBuild(t, cp, spec)
	repaired := mode == "repaired-critique"
	chain := mode == "chain" || repaired
	if repaired || mode == "invalid-delivery" {
		graph.Mutate(nativeBuildID, func(b *bd.Bead) {
			b.Kind = contract.KindCritique
			if mode == "invalid-delivery" {
				b.Metadata = bd.Meta{"combined_verification": []byte("true")}
			}
		})
	}
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	projectNxFixture(t, dir)
	const helper = "tools/dev-helpers/test-run.sh"
	projecttest.WriteFile(t, helper, `#!/bin/sh
case "$*" in *--dry-run) echo 'dry-run: pnpm nx run app:test'; echo 'dry-run:   test new.spec.ts'; exit 0;; esac
echo 'pass  new.spec.ts  1s  /tmp/fixture'
echo 'test-run: pass=1 fail=0 error=0 skip=0'
`)
	if err := os.Chmod(helper, 0755); err != nil {
		t.Fatal(err)
	}
	const bats = "scripts/ci/bin/test-shell"
	if chain {
		script := "#!/bin/sh\necho 1..1\necho ok 1 demo\n"
		if repaired {
			script = fmt.Sprintf("#!/bin/sh\ntest -e %q || exit 1\n", filepath.Join(dir, "fixture-ready")) + script
		}
		projecttest.WriteFile(t, bats, script)
		if err := os.Chmod(bats, 0755); err != nil {
			t.Fatal(err)
		}
	}
	projecttest.Commit(t, dir)
	base := readHead(t, dir, "HEAD")
	graph.Mutate(spec.ID, func(s *bd.Bead) {
		s.Metadata = bd.Meta{bd.ReviewedPlan: []byte(fmt.Sprintf("%q", base+"/"+bd.PlanDigest(*s, base)+"/methods"))}
	})
	projecttest.Git(t, dir, "branch", "-f", nativeCP, "HEAD")
	common := filepath.Join(dir, ".git")
	ctx := WithTestQueue(nil, common)
	q := testqueue.AtCommon(common)
	var head, prompt string
	var repairID string
	calls := 0
	worker := nativeBuildWorker{prompt: &prompt, runtime: "fixture-runtime", run: func() (contract.Result, error) {
		calls++
		if !strings.Contains(prompt, `"build_result":"ready"`) || strings.Contains(prompt, "@plan") || strings.Contains(prompt, "queue-test") {
			t.Fatal("expected a single evidence handoff")
		}
		if head == "" {
			if chain {
				projecttest.WriteFile(t, "scripts/ci/demo.bats", "fixture")
			}
			projecttest.WriteFile(t, "new.spec.ts", "fixture")
			projecttest.Commit(t, ".")
			head = readHead(t, ".", "HEAD")
			switch mode {
			case "invalid-delivery":
				res := readyReport(head, "")
				res.Output = strings.Replace(res.Output, "{", `{"no_change":{"evidence":"invented delivery"},`, 1)
				return res, nil
			case "deferred-during-repair":
				graph.Mutate(nativeCPID, func(b *bd.Bead) { b.Labels = []string{bd.DeferredSuite} })
			case "during-worker":
				graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Description = "Additional criterion" })
			case "during-plan":
				graph.Mutate(spec.ID, func(b *bd.Bead) { b.Description += "\nUpdated plan" })
			case "malformed":
				return contract.Result{Output: "incomplete report"}, nil
			}
		}
		detail := ""
		if repairID != "" {
			detail = repairID + ": restored missing fixture file"
			repairID = ""
		}
		if calls > 1 && mode == "invalid-delivery" {
			if !strings.Contains(prompt, "no_change") || graph.Bead(nativeBuildID).HasLabel(bd.VerificationRetryUsedLabel) {
				t.Fatal("replayed invalid claim without repair opportunity")
			}
			return readyReport(head, ""), nil
		}
		if calls > 1 && !repaired && mode != "malformed" {
			return contract.Result{Output: "incomplete report"}, nil
		}
		return readyReport(head, detail), nil
	}}
	out, err := runNativeBuildIn(t, ctx, graph, worker, nil)
	if mode == "during-worker" || mode == "during-plan" {
		entries, readErr := q.Entries()
		if err == nil || readErr != nil || len(entries) != 0 || !graph.Bead(nativeBuildID).Open() || !strings.Contains(err.Error(), "scope") {
			t.Fatal("accepted scope drift", out, err, readErr)
		}
		return
	}
	if mode == "malformed" {
		if err == nil || !graph.Bead(nativeBuildID).HasLabel(bd.VerificationRetryUsedLabel) {
			t.Fatal("expected a bounded result retry", err)
		}
		out, err = runNativeBuildIn(t, ctx, graph, worker, nil)
	}
	if err != nil || !out.TestWait {
		t.Fatal(out, err)
	}
	e, err := q.Latest(nativeBuildID)
	runQueued := func() {
		exe, _ := os.Executable()
		if err := q.Poll(testqueue.Limits{Heavy: 1, Light: 1}, func(testqueue.Entry) (int, bool) { return 1, true }, exe); err != nil {
			t.Fatal(err)
		}
		for until := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond * 20) {
			e, err = q.Latest(nativeBuildID)
			if err != nil || time.Now().After(until) {
				t.Fatal(e, err)
			}
			if e.Result != nil {
				break
			}
		}

	}
	want := 1
	if chain {
		want++
		if err != nil || !slices.Equal(e.Argv, []string{bats, "scripts/ci/demo.bats"}) || e.Continuation == "" {
			t.Fatal("expected plan handoff", e, err)
		}
		runQueued()
		if repaired {
			if e.Result.Exit == 0 {
				t.Fatal("expected initial failure")
			}
			want++
			repairID = e.ID
			projecttest.WriteFile(t, filepath.Join(dir, "fixture-ready"), "ready")
			out, err = runNativeBuildIn(t, ctx, graph, worker, nil)
			if err != nil || !out.TestWait || repairID != "" {
				t.Fatal("expected explicit repair", out, err)
			}
			runQueued()
			if e.Result.Exit != 0 || e.Attempt != 2 || e.Continuation == "" {
				t.Fatal("expected passing repair", e)
			}
		}
		out, err = runNativeBuildIn(t, ctx, graph, worker, nil)
		if calls != want-1 || err != nil || !out.TestWait {
			t.Fatal("expected next check without worker", out, err, calls)
		}
		e, err = q.Latest(nativeBuildID)
	}
	if err != nil || !slices.Equal(e.Argv, []string{helper, ".", "--files", "new.spec.ts"}) {
		t.Fatal(e, err)
	}
	runQueued()
	switch mode {
	case "recreated":
		if err := git.RemoveWorktree(e.Root); err != nil {
			t.Fatal(err)
		}
	case "changed-runtime":
		worker.runtime = "other-runtime"
	case "deferred-after-submit":
		graph.Mutate(nativeCPID, func(b *bd.Bead) { b.Labels = []string{bd.DeferredSuite} })
	case "changed-scope":
		graph.Mutate(nativeBuildID, func(b *bd.Bead) { b.Description = "Additional acceptance requirement" })
	case "legacy":
		if err := os.Remove(filepath.Join(q.Dir, e.ID, "request.json")); err != nil {
			t.Fatal(err)
		}
	case "hold":
		graph.Mutate(nativeCPID, func(b *bd.Bead) { b.Labels = []string{"paused:manual"} })
	}
	out, err = runNativeBuildIn(t, ctx, graph, worker, nil)
	switch mode {
	case "changed-runtime", "changed-scope", "legacy", "hold", "deferred-after-submit":
		if !graph.Bead(nativeBuildID).Open() || mode != "hold" && calls != 2 {
			t.Fatal("published stale result or failed to ask for fresh evidence", calls, err)
		}
		return
	}
	expected := 1
	if repaired || mode == "malformed" || mode == "invalid-delivery" {
		expected++
	}
	if calls != expected {
		t.Fatalf("worker calls %d, want %d, err=%v", calls, expected, err)
	}
	if err != nil || out.TestWait || graph.Bead(nativeBuildID).Open() {
		t.Fatal(out, err)
	}
	entries, _ := q.Entries()
	if len(entries) != want {
		t.Fatal("duplicated shared check")
	}
	if err := bd.CheckCombinedTree(graph.Bead(cp.ID), git.Repo(dir), nativeCP); err != nil {
		t.Fatal(err)
	}
}
