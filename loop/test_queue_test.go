package loop

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/selfexe"
	"jayulabs.org/mugicrew/testqueue"
)

func TestTestQueueReadsIndependentLimitsOnEachPoll(t *testing.T) {
	root := t.TempDir()
	projecttest.Git(t, root, "init", "-b", "main", "--template=")
	if limits := testLimits(root); limits != (testqueue.Limits{Heavy: 1, Light: 2}) {
		t.Fatalf("default limits = %+v", limits)
	}
	projecttest.WriteFile(t, filepath.Join(root, ".mugicrew", "config.toml"), "[test_queue]\nlight=3\n")
	local := filepath.Join(root, ".git", "mugicrew", "config.toml")
	projecttest.WriteFile(t, local, "[test_queue]\nheavy=0\n")
	if limits := testLimits(root); limits != (testqueue.Limits{Heavy: 0, Light: 3}) {
		t.Fatalf("layered limits = %+v", limits)
	}
	if err := os.WriteFile(local, []byte("[test_queue]\nheavy=2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if limits := testLimits(root); limits != (testqueue.Limits{Heavy: 2, Light: 3}) {
		t.Fatalf("edited limits = %+v", limits)
	}
}

func TestTestQueueWithdrawsLandedCritiqueWithoutTouchingRunningCheck(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	common := filepath.Join(root, "common")
	q := testqueue.AtCommon(common)
	l := Loop{CommonDir: common}
	t.Cleanup(selfexe.Stub(filepath.Join(root, "no-test-supervisor")))
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open"}
	pending := child(cp, "ws-pending", contract.KindCritique, "open")
	running := child(cp, "ws-running", contract.KindCritique, "open")
	landing := child(cp, "ws-land", contract.KindLanding, "open")
	open := []bd.Bead{cp, pending, running, landing}
	stubLoopReads(t, open...)
	landed, probes := false, 0
	landedBase = func(trailer string) (string, error) {
		probes++
		if trailer != "Checkpoint: ws-cp" {
			t.Fatalf("unexpected land probe for %q", trailer)
		}
		if landed {
			return "merged-sha", nil
		}
		return "", git.ErrNotLanded
	}
	submit := func(owner string) (requestID, checkout string) {
		t.Helper()
		checkout = filepath.Join(root, owner)
		projecttest.WriteFile(t, filepath.Join(checkout, "retained"), "unpublished work")
		id, err := q.Submit(testqueue.Request{
			Owner: owner, Head: strings.Repeat("a", 40), Root: checkout, Dir: checkout,
			Argv: []string{"make", "test-api"}, Attempt: 1, Runtime: "fixture-runtime",
		})
		if err != nil {
			t.Fatal(err)
		}
		return id, checkout
	}
	runningID, runningCheckout := submit(running.ID)
	lock, err := os.OpenFile(filepath.Join(q.Dir, runningID, "run.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	_, pendingCheckout := submit(pending.ID)
	states, err := l.pollTests(open, nil)
	if err != nil || states[pending.ID] != testqueue.Queued || states[running.ID] != testqueue.Running {
		t.Fatalf("before landing: %v, %v", states, err)
	}

	landed = true
	pausedParent := slices.Clone(open)
	pausedParent[0].Labels = []string{"paused:manual"}
	for _, graph := range [][]bd.Bead{pausedParent, open[1:]} {
		states, err = l.pollTests(graph, nil)
		if err != nil || states[pending.ID] != testqueue.Queued || states[running.ID] != testqueue.Running || probes != 1 {
			t.Fatalf("paused or missing parent changed the queue: %v, %v (%d land probes)", states, err, probes)
		}
	}
	const retired = "ws-just-carried"
	_, retiredCheckout := submit(retired)
	states, err = l.pollTests(open, map[string]bool{retired: true})
	if err != nil || len(states) != 1 || states[running.ID] != testqueue.Running || probes != 2 {
		t.Fatalf("after landing: %v, %v (%d land probes)", states, err, probes)
	}
	active, err := q.Latest(running.ID)
	if err != nil || active.Result != nil || active.Status != testqueue.Running {
		t.Fatalf("running receipt changed: %+v, %v", active, err)
	}
	for _, owner := range []string{pending.ID, retired} {
		entry, err := q.Latest(owner)
		if err != nil || entry.Status != testqueue.Done || entry.Result == nil || entry.Result.Exit != -1 ||
			!strings.Contains(entry.Result.Error, "No test ran") {
			t.Fatalf("obsolete %s request lacks a negative receipt: %+v, %v", owner, entry, err)
		}
	}
	for _, path := range []string{pendingCheckout, runningCheckout, retiredCheckout} {
		got, err := os.ReadFile(filepath.Join(path, "retained"))
		if err != nil || string(got) != "unpublished work" {
			t.Fatalf("retained checkout changed: %q, %v", got, err)
		}
	}
}

func TestTestQueueDefersManualHoldAndShowsStages(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	common := filepath.Join(root, "common")
	q := testqueue.AtCommon(common)
	bead := bd.Bead{ID: "ws-held", Status: "open", Labels: []string{"paused:manual"}}
	_, err := q.Submit(testqueue.Request{Owner: bead.ID, Head: strings.Repeat("0", 40), Root: root, Dir: root, Argv: []string{"make", "test-api"}, Attempt: 1, Runtime: "fixture-runtime"})
	if err != nil {
		t.Fatal(err)
	}
	l := Loop{CommonDir: common}
	pending, err := l.pollTests([]bd.Bead{bead}, nil)
	if err != nil || pending[bead.ID] != testqueue.Queued {
		t.Fatalf("manual hold admitted test: %v, %v", pending, err)
	}
	activity := map[string]testqueue.Activity{
		bead.ID:      {Status: testqueue.Queued},
		"ws-queued":  {Status: testqueue.Queued, Wait: "fixture-conflict", Holders: []string{"ws-running"}},
		"ws-running": {Status: testqueue.Running, Command: "make test-api"},
	}
	rows := withTestStages([]StageRow{
		{ID: bead.ID, Stage: Stage{Status: StatusManualHold}},
		{ID: "ws-queued"},
		{ID: "ws-running"},
	}, activity)
	if rows[0].Status != StatusManualHold || rows[0].LocalTest != nil ||
		rows[1].Cause != "local-test-queued" || !slices.Equal(rows[1].Holders, []string{"ws-running"}) ||
		rows[2].Cause != "local-test-running" || rows[2].LocalTest.Command != "make test-api" {
		t.Fatalf("status rows = %+v", rows)
	}
}

func TestHeavyTestQueueReturnsStaleBuildToItsCheckout(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	projecttest.Git(t, root, "init", "-b", "checkpoint/ws-cp", "--template=")
	projecttest.Git(t, root, "config", "user.name", "Fixture")
	projecttest.Git(t, root, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(root, "original"), "base\n")
	projecttest.Commit(t, root)
	effort := filepath.Join(t.TempDir(), "effort")
	projecttest.Git(t, root, "worktree", "add", "-b", "effort/ws-build", effort)
	projecttest.WriteFile(t, filepath.Join(effort, "work"), "unpublished work\n")
	projecttest.Commit(t, effort)
	head, err := git.Repo(effort).Head("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open"}
	build := child(cp, "ws-build", contract.KindBuild, "open")
	r := testqueue.Request{Owner: build.ID, Head: head, Root: effort, Dir: effort, Argv: []string{"make", "test-api"}, Attempt: 1, Runtime: "fixture-runtime"}
	e := testqueue.Entry{Request: r, Class: testqueue.Heavy}
	if got := staleTestCheckout(e, build); got.Cause != "" {
		t.Fatalf("expected valid queued revision: %+v", got)
	}
	projecttest.Git(t, root, "branch", "unrelated")
	projecttest.Git(t, root, "switch", "unrelated")
	projecttest.Git(t, root, "commit", "--allow-empty", "-m", "unrelated edit")
	projecttest.Git(t, root, "switch", "checkpoint/ws-cp")
	if got := staleTestCheckout(e, build); got.Cause != "" {
		t.Fatalf("unrelated branch invalidated queued revision: %+v", got)
	}
	common := filepath.Join(root, ".git")
	q := testqueue.AtCommon(common)
	id, err := q.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, filepath.Join(root, "sibling"), "updated Checkpoint\n")
	projecttest.Commit(t, root)
	tip, err := git.Repo(root).Head("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(selfexe.Stub(filepath.Join(root, "no-test-supervisor")))
	if pending, err := (&Loop{CommonDir: common}).pollTests([]bd.Bead{cp, build}, nil); err != nil || len(pending) != 0 {
		t.Fatalf("stale heavy request occupied a slot: %v, %v", pending, err)
	}
	latest, err := q.Latest(build.ID)
	if err != nil || latest.ID != id || latest.Status != testqueue.Done || latest.Result.Exit != -1 ||
		!strings.Contains(latest.Result.Error, tip) || !strings.Contains(latest.Result.Error, "No test ran") {
		t.Fatalf("stale request failed to return actionable receipt: %+v, %v", latest, err)
	}
	if got, err := git.Repo(effort).Head("HEAD"); err != nil || got != head {
		t.Fatalf("changed retained effort: %s, %v", got, err)
	}
	projecttest.Git(t, effort, "rebase", "checkpoint/ws-cp")
	if got := staleTestCheckout(e, build); got.Cause != "stale_head" {
		t.Fatalf("moved effort did not invalidate the queued revision: %+v", got)
	}
	current, err := git.Repo(effort).Head("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	e.Head = current
	if got := staleTestCheckout(e, build); got.Cause != "" {
		t.Fatalf("updated effort remained blocked: %+v", got)
	}
}
