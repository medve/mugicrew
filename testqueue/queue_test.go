package testqueue

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == WorkerVerb {
		if err := RunWorker(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestQueueRunsIndependentClassesAndAdoptsActiveSupervisor(t *testing.T) {
	root := t.TempDir()
	projecttest.Git(t, root, "init", "-b", "main", "--template=")
	projecttest.Git(t, root, "config", "user.name", "Fixture")
	projecttest.Git(t, root, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(root, ".gitignore"), "release\n")
	projecttest.WriteFile(t, filepath.Join(root, "Makefile"), `test-api:
	@echo "running $$PWD"
	@while [ ! -e release ]; do sleep 0.02; done
	@echo "finished $$PWD"
	@test "$$(basename "$$PWD")" != ws-fail
check-search:
	@echo "light $$PWD"
`)
	projecttest.Commit(t, root)
	queue := AtCommon(filepath.Join(root, ".git"))
	priority := map[string]int{"ws-first": 1, "ws-second": 1, "ws-fail": 0, "ws-light": 2}
	requests := make(map[string]Request)
	for _, id := range []string{"ws-first", "ws-second", "ws-fail", "ws-light"} {
		path := filepath.Join(t.TempDir(), id)
		projecttest.Git(t, root, "worktree", "add", "-b", "effort/"+id, path)
		out, err := exec.Command("git", "-C", path, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		target := "test-api"
		if id == "ws-light" {
			target = "check-search"
		} else {
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(path, "release"), nil, 0600) })
		}
		r := Request{Owner: id, Head: strings.TrimSpace(string(out)), Root: path, Dir: path, Argv: []string{"make", target}, Attempt: 1}
		requests[id] = r
		qid, err := queue.Submit(r)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := queue.Submit(r); err != nil || again != qid {
			t.Fatalf("duplicate submit = %q, %v, first = %q", again, err, qid)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	poll := func(q Queue, heavy int, admitFail bool) {
		t.Helper()
		if err := q.Poll(Limits{Heavy: heavy, Light: 2}, func(e Entry) (int, bool) {
			return priority[e.Owner], admitFail || e.Owner != "ws-fail"
		}, exe); err != nil {
			t.Fatal(err)
		}
	}
	poll(queue, 1, false)
	waitStatus(t, queue, "ws-first", Running)
	waitStatus(t, queue, "ws-second", Queued)
	waitStatus(t, queue, "ws-light", Done)

	// A new observer/dispatcher can see the inherited run lock. Opening a
	// second heavy slot admits the higher-priority newcomer ahead of ws-second.
	reopened := Queue{Dir: queue.Dir}
	poll(reopened, 1, true)
	waitStatus(t, reopened, "ws-first", Running)
	waitStatus(t, reopened, "ws-fail", Queued)
	poll(reopened, 2, true)
	waitStatus(t, reopened, "ws-fail", Running)
	waitStatus(t, reopened, "ws-second", Queued)
	poll(reopened, 0, true)
	waitStatus(t, reopened, "ws-first", Running)
	for _, id := range []string{"ws-first", "ws-fail"} {
		if err := os.WriteFile(filepath.Join(requests[id].Dir, "release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]int{"ws-first": 0, "ws-fail": 2, "ws-light": 0} {
		e := waitStatus(t, reopened, id, Done)
		log, err := os.ReadFile(e.Result.Log)
		if err != nil || e.Result.Exit != want || !strings.Contains(string(log), requests[id].Dir) {
			t.Fatalf("%s: result %+v, log %q, read error %v", id, e.Result, log, err)
		}
	}
	poll(reopened, 0, true)
	waitStatus(t, reopened, "ws-second", Queued)
	poll(reopened, 1, true)
	waitStatus(t, reopened, "ws-second", Running)
	if err := os.WriteFile(filepath.Join(requests["ws-second"].Dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if result := waitStatus(t, reopened, "ws-second", Done).Result; result.Exit != 0 {
		t.Fatalf("second heavy: %+v", result)
	}
}

func waitStatus(t *testing.T, q Queue, owner string, want Status) Entry {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		entries, err := q.Entries()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Owner == owner && e.Status == want {
				return e
			}
		}
	}
	t.Fatalf("%s did not reach %s", owner, want)
	return Entry{}
}

func TestCommandClassificationAndForegroundHelper(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want Class
	}{
		{[]string{"make", "test-api"}, Heavy},
		{[]string{"make", "test-db"}, Heavy},
		{[]string{"make", "check-search"}, Light},
		{[]string{"go", "test", "./loop", "-run", "TestPool"}, Light},
		{[]string{"go", "test", "./..."}, Heavy},
		{[]string{"pnpm", "nx", "run", "caselaw-web-app:test", "--include=widget.spec.ts"}, Light},
		{[]string{"pnpm", "nx", "run", "caselaw-web-app:test"}, Heavy},
		{[]string{"pnpm", "nx", "run", "caselaw-api:test", "--", "server.spec.ts"}, Heavy},
		{[]string{"custom-test-runner"}, Heavy},
	} {
		if got := classify(tc.argv); got != tc.want {
			t.Errorf("%q classified as %s, want %s", tc.argv, got, tc.want)
		}
	}
	argv := []string{"bash", "tools/dev-helpers/test-run.sh", ".", "--files", "a.ts", "--full"}
	if got := foreground(argv); got[len(got)-1] != "--worker" {
		t.Errorf("suite remains detached: %q", got)
	}
}
