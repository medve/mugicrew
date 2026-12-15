package testqueue

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "fixture-poll" {
		corpusLockDir = os.Args[2]
		exe, err := os.Executable()
		if err == nil {
			err = (Queue{Dir: os.Args[2]}).Poll(Limits{Heavy: 1, Light: 2}, func(e Entry) (int, bool) {
				return 1, e.Owner != "ws-fail"
			}, exe)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == WorkerVerb {
		if err := RunWorker(os.Args[2], verifyFixtureRuntime); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// A developer's local Compose run must not affect disposable queues.
	dir, err := os.MkdirTemp("", "mugi-test-locks-*")
	if err != nil {
		panic(err)
	}
	corpusLockDir = dir
	code := m.Run()
	os.Remove(dir)
	os.Exit(code)
}

func TestQueueRunsIndependentClassesAndAdoptsActiveSupervisor(t *testing.T) {
	root := t.TempDir()
	projecttest.Git(t, root, "init", "-b", "main", "--template=")
	projecttest.Git(t, root, "config", "user.name", "Fixture")
	projecttest.Git(t, root, "config", "user.email", "fixture@example.invalid")
	projecttest.Git(t, root, "remote", "add", "origin", "git@gitlab.com:caselaw-group/caselaw-corpus.git")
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
		r := Request{Owner: id, Head: strings.TrimSpace(string(out)), Root: path, Dir: path, Argv: []string{"make", target}, Attempt: 1, Runtime: "fixture-runtime"}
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
	// The process admitting the first tests exits while the heavy child is
	// active. A replacement process must account for the inherited run lock.
	if out, err := exec.Command(exe, "fixture-poll", queue.Dir).CombinedOutput(); err != nil {
		t.Fatalf("first poll: %s %v", out, err)
	}
	waitStatus(t, queue, "ws-first", Running)
	waitStatus(t, queue, "ws-second", Queued)
	waitStatus(t, queue, "ws-light", Done)
	for _, owner := range []string{"ws-first", "ws-light"} {
		if err := queue.Withdraw(owner, requests[owner].id()); err == nil {
			t.Fatal("withdrew running or completed test", owner)
		}
	}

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

func waitStatus(t *testing.T, q Queue, owner string, want Status, request ...string) Entry {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		entries, err := q.Entries()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Owner == owner && e.Status == want && (len(request) == 0 || e.ID == request[0]) {
				return e
			}
		}
	}
	t.Fatalf("%s did not reach %s", owner, want)
	return Entry{}
}

func TestRepeatedRequestResumesWithItsOwnReceipt(t *testing.T) {
	dir := t.TempDir()
	q := AtCommon(dir)
	a := Request{Owner: "stage", Root: dir, Dir: dir, Head: strings.Repeat("a", 40), Runtime: "fixture-runtime", Attempt: 1, Argv: []string{"make", "first"}}
	b := a
	b.Argv = []string{"make", "second"}
	for _, r := range []Request{a, b} {
		id, err := q.Submit(r)
		if err != nil {
			t.Fatal(err)
		}
		if id == b.id() {
			if _, err := q.Submit(a); err == nil {
				t.Fatal("old receipt displaced a pending test")
			}
		}
		if err := writeJSON(q.path(id, "result.json"), Result{Log: r.Argv[1]}); err != nil {
			t.Fatal(err)
		}
	}
	if id, err := q.Submit(a); err != nil || id != a.id() {
		t.Fatalf("repeat = %q, %v", id, err)
	}
	latest, err := AtCommon(dir).Latest(a.Owner)
	if err != nil || latest.ID != a.id() || latest.Status != Done || latest.Result.Log != "first" {
		t.Fatalf("resumed with %+v, %v", latest, err)
	}
}

func TestForegroundHelper(t *testing.T) {
	dir := t.TempDir()
	for _, prefix := range [][]string{
		{"bash"},
		{"env", "TEST_RUN_BASE_SERIAL=1"},
		{"/usr/bin/env", "TEST_RUN_BASE_SERIAL=1", "bash", "-o", "pipefail"},
	} {
		argv := append(slices.Clone(prefix), "tools/dev-helpers/test-run.sh", ".", "--files", "a.ts", "--full")
		want := append(slices.Clone(argv), "--worker")
		want[len(prefix)+1] = dir
		if got, err := foreground(argv, dir); err != nil || !slices.Equal(got, want) || argv[len(prefix)+1] != "." {
			t.Errorf("foreground(%q) = %q, %v, want %q", argv, got, err, want)
		}
	}
	for _, command := range [][]string{
		{"bash", "-c", "tools/dev-helpers/test-run.sh . --full"},
		{"bash", "-n", "tools/dev-helpers/test-run.sh", ".", "--full"},
		{"bash", "-o", "noexec", "tools/dev-helpers/test-run.sh", ".", "--full"},
		{"bash", "--version", "tools/dev-helpers/test-run.sh", ".", "--full"},
		{"env", "-S", "tools/dev-helpers/test-run.sh . --full"},
		{"env", "NX_DAEMON=false", "tools/dev-helpers/test-run.sh", ".", "--full"},
		{"env", "TEST_RUN_BASE_SERIAL=0", "tools/dev-helpers/test-run.sh", ".", "--full"},
		{"env", "TEST_RUN_BASE_SERIAL=1", "TEST_RUN_BASE_SERIAL=1", "tools/dev-helpers/test-run.sh", ".", "--full"},
		{"env", "TEST_RUN_BASE_SERIAL=1", "bash", "-c", "tools/dev-helpers/test-run.sh . --full"},
		{"env", "TEST_RUN_BASE_SERIAL=1", "tools/dev-helpers/test-run.sh", t.TempDir(), "--full"},
	} {
		if _, err := foreground(command, dir); err == nil {
			t.Errorf("accepted unsupported helper invocation %q", command)
		}
	}
	other := []string{"env", "NX_DAEMON=false", "pnpm", "nx", "run-many", "-t", "lint", "-p", "api", "--parallel=1"}
	if got, err := foreground(other, dir); err != nil || !slices.Equal(got, other) {
		t.Errorf("foreground changed unrelated command: %q, %v", got, err)
	}
}

func TestPreserveProjectBaselineArchiveModes(t *testing.T) {
	project := t.TempDir()
	projecttest.Git(t, project, "init", "--template=")
	projecttest.Git(t, project, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	t.Setenv("TAR_OPTIONS", "")
	if err := os.Unsetenv("TAR_OPTIONS"); err != nil {
		t.Fatal(err)
	}

	const helper = "tools/dev-helpers/test-run.sh"
	const pgtap = "apps/caselaw-platform-api-db-e2e/src/03_tables.sql"
	const migration = "apps/caselaw-billing-db/src/V163__pacer_per_page_markup.sql"
	baseline := []string{helper, ".", "--files", pgtap, "--base", "origin/master"}
	for _, tt := range []struct {
		name string
		argv []string
		dir  string
		want bool
	}{
		{"baseline", baseline, project, true},
		{"base first", []string{helper, ".", "--base", "checkpoint/ws", "--files", pgtap}, project, true},
		{"with Compose name", append([]string{"env", "-u", "HOST_PROJECT_PATH", "E2E_COMPOSE_PROJECT_NAME=amw-stage-pgtap"}, baseline...), project, true},
		{"billing migration and platform test", []string{helper, ".", "--files", migration, pgtap, "--base", "HEAD"}, project, true},
		{"TypeScript and platform test", []string{helper, ".", "--files", "apps/caselaw-web-app/src/app.spec.ts", pgtap, "--base", "HEAD"}, project, true},
		{"checkout-relative path and large file group", []string{"./" + helper, ".", "--files",
			pgtap, pgtap, pgtap, pgtap, pgtap, pgtap, pgtap, "--base", "HEAD"}, project, true},
		{"head only", baseline[:4], project, false},
		{"another repository", baseline, t.TempDir(), false},
		{"another suite", []string{helper, ".", "--files", "apps/caselaw-web-app/src/app.spec.ts", "--base", "origin/master"}, project, false},
		{"mixed test runners", []string{helper, ".", "--files", pgtap, "tools/serve_test.py", "--base", "HEAD"}, project, false},
		{"billing-only migration", []string{helper, ".", "--files", migration, "--base", "HEAD"}, project, false},
		{"full run", append(slices.Clone(baseline), "--full"), project, false},
		{"through shell", append([]string{"bash"}, baseline...), project, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			argv, err := foreground(tt.argv, tt.dir)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = tt.dir
			preserveBaselineArchiveModes(cmd, argv)
			if got := slices.Contains(cmd.Environ(), "TAR_OPTIONS=--same-permissions"); got != tt.want {
				t.Fatalf("child archive mode flag = %v, want %v", got, tt.want)
			}
		})
	}

	for _, inherited := range []string{"", "--no-same-permissions"} {
		t.Setenv("TAR_OPTIONS", inherited)
		cmd := exec.Command(helper)
		cmd.Dir = project
		preserveBaselineArchiveModes(cmd, baseline)
		if cmd.Env != nil || !slices.Contains(cmd.Environ(), "TAR_OPTIONS="+inherited) {
			t.Fatal("the worker overrode caller tar options")
		}
	}
}

func TestQueueWaitsForProjectHelperExit(t *testing.T) {
	path := t.TempDir()
	projecttest.Git(t, path, "init", "-b", "effort/ws-helper", "--template=")
	projecttest.Git(t, path, "config", "user.name", "Fixture")
	projecttest.Git(t, path, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(path, "test-run.sh"), `for arg do
  if [ "$arg" = --worker ]; then
    echo "serial=${TEST_RUN_BASE_SERIAL:-unset}, checkout=$1"
    echo 'actual suite failed'
    echo 'done: exit=7'
    exit 7
  fi
done
(sleep 0.1; exit 7) >/dev/null 2>&1 &
echo 'background launch accepted'
exit 0
`)
	projecttest.Commit(t, path)
	head, err := exec.Command("git", "-C", path, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	q := AtCommon(filepath.Join(path, ".git"))
	argv := []string{"env", "TEST_RUN_BASE_SERIAL=1", "bash", "-o", "pipefail", "./test-run.sh", ".", "--files", "a.spec.ts", "--base", "origin/master", "--background"}
	_, err = q.Submit(Request{Owner: "ws-helper", Head: strings.TrimSpace(string(head)), Root: path, Dir: path, Argv: argv, Attempt: 1, Runtime: "fixture-runtime"})
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Poll(Limits{Heavy: 1, Light: 1}, func(Entry) (int, bool) { return 0, true }, exe); err != nil {
		t.Fatal(err)
	}
	result := waitStatus(t, q, "ws-helper", Done).Result
	log, err := os.ReadFile(result.Log)
	if err != nil || result.Exit != 7 || !strings.Contains(string(log), "serial=1, checkout="+path) ||
		!strings.Contains(string(log), "done: exit=7") || strings.Contains(string(log), "background launch accepted") {
		t.Fatalf("helper result = %+v, log %q, read error %v", result, log, err)
	}
}

func verifyFixtureRuntime(runtime string) error {
	if runtime != "fixture-runtime" {
		return fmt.Errorf("fixture rejected runtime %q", runtime)
	}
	return nil
}

func TestQueueWorkerRejectsInvalidIdentityRuntimeAndHelperCheckout(t *testing.T) {
	path := t.TempDir()
	foreign := filepath.Join(t.TempDir(), "other-checkout")
	marker := filepath.Join(t.TempDir(), "ran")
	projecttest.Git(t, path, "init", "-b", "effort/ws-guard", "--template=")
	projecttest.Git(t, path, "config", "user.name", "Fixture")
	projecttest.Git(t, path, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(path, "test-run.sh"), "touch "+marker+"\n")
	projecttest.Commit(t, path)
	projecttest.Git(t, path, "worktree", "add", "--detach", foreign, "HEAD")
	head, err := exec.Command("git", "-C", path, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	q := AtCommon(filepath.Join(path, ".git"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		change func(*Entry)
		want   string
	}{
		{"different command", func(e *Entry) { e.Argv = []string{"touch", marker} }, "does not match its queue identity"},
		{"renamed identity", func(e *Entry) { e.ID = strings.Repeat("b", 64) }, "does not match its queue identity"},
		{"missing runtime", func(e *Entry) { e.Runtime = "" }, "needs an approved runtime"},
		{"unapproved runtime", nil, "fixture rejected runtime"},
		{"different helper checkout", nil, "checkout does not match the retained checkout"},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			owner := "ws-guard"
			r := Request{Owner: owner, Head: strings.TrimSpace(string(head)), Root: path, Dir: path,
				Argv:    []string{"/bin/bash", "-o", "pipefail", "./test-run.sh", ".", "--files", "a.spec.ts", "--full"},
				Attempt: i + 1, Runtime: "fixture-runtime"}
			switch tc.name {
			case "unapproved runtime":
				r.Runtime = "other-runtime"
			case "different helper checkout":
				r.Argv[4] = foreign
			}
			if last, _ := q.Latest(owner); last.ID != "" {
				r.RetryReason = last.ID + ": repaired the fixture runtime"
			}
			id, err := q.Submit(r)
			if err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				entry := Entry{ID: id, Request: r, Class: Heavy}
				tc.change(&entry)
				if err := writeJSON(q.path(id, "request.json"), entry); err != nil {
					t.Fatal(err)
				}
			}
			if err := q.Poll(Limits{Heavy: 1, Light: 1}, func(e Entry) (int, bool) { return 0, e.ID == id }, exe); err != nil {
				t.Fatal(err)
			}
			result := waitStatus(t, q, owner, Done, id).Result
			log, err := os.ReadFile(result.Log)
			if err != nil || result.Exit != -1 || !strings.Contains(result.Error, tc.want) || !strings.Contains(string(log), tc.want) {
				t.Fatalf("result = %+v, log %q, read error %v", result, log, err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("rejected command changed the marker: %v", err)
			}
		})
	}
}

func TestQueueAgesEligibleRequestsAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	q := AtCommon(dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The fixture worker rejects this runtime before trying to run a command.
	for _, owner := range []string{"paused", "waiting", "newer", "urgent"} {
		r := Request{Owner: owner, Root: dir, Dir: dir, Head: strings.Repeat("a", 40), Runtime: "rejected", Attempt: 1, Argv: []string{"make", "check"}}
		id, err := q.Submit(r)
		if err != nil {
			t.Fatal(err)
		}
		age := map[string]time.Duration{"paused": 10 * time.Hour, "waiting": 150 * time.Minute, "newer": 90 * time.Minute}[owner]
		then := time.Now().Add(-age)
		if err := os.Chtimes(q.path(id, "request.json"), then, then); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"waiting", "urgent", "newer"} {
		err := AtCommon(dir).Poll(Limits{Heavy: 1}, func(e Entry) (int, bool) {
			if e.Owner == "urgent" {
				return 0, true
			}
			return 2, e.Owner != "paused"
		}, exe)
		if err != nil {
			t.Fatal(err)
		}
		waitStatus(t, q, want, Done)
		waitStatus(t, q, "paused", Queued)
	}
}

func TestWithdrawQueued(t *testing.T) {
	q := Queue{Dir: t.TempDir()}
	req := Request{Owner: "ws-1", Runtime: "fixture-runtime", Root: q.Dir, Dir: q.Dir, Head: strings.Repeat("a", 40), Argv: []string{"bash", "scripts/validate.sh"}, Attempt: 1}
	if q.Withdraw(req.Owner, req.id()) == nil {
		t.Fatal("absent request")
	}
	id, err := q.Submit(req)
	if err != nil {
		t.Fatal(err)
	}
	if q.Withdraw("other", id) == nil || q.Withdraw(req.Owner, "stale") == nil {
		t.Fatal("wrong request withdrawn")
	}
	if err := q.Withdraw(req.Owner, id); err != nil {
		t.Fatal(err)
	}
	e, err := q.Latest(req.Owner)
	if err != nil || e.Status != Done || e.Result.Exit != -1 || e.Result.Error == "" || e.Root != req.Root || e.Head != req.Head {
		t.Fatal(e, err)
	}
	if _, err := os.Stat(e.Result.Log); err != nil {
		t.Fatal(err)
	}
	if q.Withdraw(req.Owner, id) == nil {
		t.Fatal("overwrote completed result")
	}
	req.Attempt++
	if _, err := q.Submit(req); err == nil {
		t.Fatal("unexplained retry")
	}
	req.RetryReason = id + ": restored missing runner dependency"
	if _, err := q.Submit(req); err != nil {
		t.Fatal(err)
	}
}

func TestQueueOverlapsCorpusWithOnePlatformFixture(t *testing.T) {
	t.Setenv("E2E_COMPOSE_PROJECT_NAME", "")
	t.Setenv("CASELAW_API_DB_E2E_IMAGE_PREFIX", "")
	q := Queue{Dir: t.TempDir()}
	dirs := map[string]string{}
	for _, owner := range []string{"corpus", "sql1", "sql2"} {
		dir := t.TempDir()
		dirs[owner] = dir
		projecttest.Git(t, dir, "init", "-b", "effort/"+owner, "--template=")
		projecttest.Git(t, dir, "config", "user.name", "Fixture")
		projecttest.Git(t, dir, "config", "user.email", "fixture@example.invalid")
		projecttest.WriteFile(t, filepath.Join(dir, ".gitignore"), "release\n")
		repo := "caselaw-project"
		argv := strings.Fields("tools/dev-helpers/test-run.sh . --files apps/caselaw-platform-api-db-e2e/src/guard.sql")
		wait := "while [ ! -e release ]; do sleep 0.02; done\n"
		if owner == "corpus" {
			repo = "caselaw-corpus"
			projecttest.WriteFile(t, filepath.Join(dir, "apps/caselaw-corpus-api-db-e2e/.keep"), "")
			projecttest.WriteFile(t, filepath.Join(dir, "scripts/local/e2e-compose-test.sh"), "cd ../..\n"+wait)
		} else {
			script := filepath.Join(dir, argv[0])
			projecttest.WriteFile(t, script, "#!/bin/sh\n"+wait)
			if err := os.Chmod(script, 0755); err != nil {
				t.Fatal(err)
			}
		}
		projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/"+repo+".git")
		projecttest.Commit(t, dir)
		head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "release"), nil, 0600) })
		if owner == "corpus" {
			argv = []string{"bash", "-ec", SchemaBatch, "schema", "-", strings.TrimSpace(string(head)), "--run", "pacerprep"}
		}
		if _, err = q.Submit(Request{Owner: owner, Dir: dir, Root: dir, Head: strings.TrimSpace(string(head)), Argv: argv, Runtime: "fixture-runtime", Attempt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	poll := func() {
		if err := q.Poll(Limits{Heavy: 1, Light: 2}, func(Entry) (int, bool) { return 0, true }, exe); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	poll()
	t.Setenv("E2E_COMPOSE_PROJECT_NAME", "new-poller")
	if waitStatus(t, q, "corpus", Running).fixture != independent {
		t.Fatal("lost original isolation decision")
	}
	waitStatus(t, q, "sql1", Running)
	waitStatus(t, q, "sql2", Queued)
	t.Setenv("E2E_COMPOSE_PROJECT_NAME", "")
	for _, id := range []string{"sql1", "sql2", "corpus"} {
		if err := os.WriteFile(filepath.Join(dirs[id], "release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if result := waitStatus(t, q, id, Done).Result; result.Exit != 0 {
			t.Fatal(result)
		}
		poll()
	}
}

func TestCheckResultsRejectIncompleteAndSuperseded(t *testing.T) {
	q := AtCommon(t.TempDir())
	r := Request{Owner: "job", Root: "/fixture", Dir: "/fixture", Head: strings.Repeat("a", 40), Argv: []string{"tools/dev-helpers/test-run.sh", ".", "--files", "a.ts"}, Runtime: "fixture-runtime", Attempt: 1}
	entry := func(r Request, log string) Entry {
		file := q.path(r.id(), "output.log")
		projecttest.WriteFile(t, file, log)
		return Entry{Request: r, ID: r.id(), Status: Done, Result: &Result{Log: file}}
	}
	check := func(want bool, entries ...Entry) {
		t.Helper()
		for _, result := range q.CheckResults(entries, r) {
			if result.Passed != want {
				t.Fatal(result)
			}
			return
		}
		if want {
			t.Fatal("no valid receipt")
		}
	}
	shell := r
	shell.Argv = []string{"scripts/ci/bin/test-shell", "x.bats"}
	for _, log := range []string{"", "1..0", "1..2\nok 1 x", "1..1\nok 1 x # skip"} {
		check(false, entry(shell, log))
	}
	check(true, entry(shell, "1..1\nok 1 x\n1..1\nok 1 y"))
	goRun := r
	goRun.Argv = []string{"env", "GOFLAGS=-json", "pnpm", "nx", "run", "service:test"}
	check(false, entry(goRun, "? no test files"))
	const success = "test-run: pass=1 fail=0 error=0 skip=0"
	for _, bad := range []string{"", "test-run: pass=0 fail=0 error=0 skip=0", "test-run: pass=1 fail=0 error=0 skip=1", success + "\n" + success} {
		check(false, entry(r, bad))
	}
	for path, reason := range map[string]string{"FooTest.java": "no pom.xml for the extension", "x.spec.ts": "no project.json above the file", "suite.bats": "no runner for this file type", "x_test.go": "no runner for this file type"} {
		other := r
		other.Argv = []string{"tools/dev-helpers/test-run.sh", ".", "--files", path}
		check(false, entry(other, "skip  "+path+"  0s  -  # "+reason+"\ntest-run: pass=1 fail=0 error=0 skip=1"))
	}
	const mixed = "  0s  -  # no spec file found for this source file\ntest-run: pass=1 fail=0 error=0 skip=1"
	check(false, entry(r, "skip  other.ts"+mixed))
	check(false, entry(r, "skip  a.ts  0s  -  # integration test requires PostgreSQL\ntest-run: pass=1 fail=0 error=0 skip=1"))
	for _, result := range q.CheckResults([]Entry{entry(r, "skip  a.ts"+mixed)}, r) {
		if result.Passed || !result.Alternate || len(result.Unmapped) != 1 || result.Unmapped[0] != "a.ts" {
			t.Fatal(result)
		}
	}
	goFile := r
	goFile.Argv = []string{"tools/dev-helpers/test-run.sh", ".", "--files", "fix.go"}
	for _, c := range q.CheckResults([]Entry{entry(goFile, "skip  fix.go  0s  -  # no runner for this file type\ntest-run: pass=0 fail=0 error=0 skip=1")}, goFile) {
		if c.Passed || !c.Alternate || len(c.Unmapped) != 1 {
			t.Fatal(c)
		}
	}
	mixedFiles := r
	const acl = ".caselaw/read-surface/platform.allowlist"
	const hurl = "apps/caselaw-platform-api-e2e/src/wallet.hurl"
	mixedFiles.Argv = []string{"tools/dev-helpers/test-run.sh", ".", "--files", acl, hurl, "wallet.sql"}
	const skips = "skip  " + acl + "  0s  -  # no runner for this file type\nskip  " + hurl + "  0s  -  # no runner for this file type\n"
	for _, c := range q.CheckResults([]Entry{entry(mixedFiles, skips+"test-run: pass=1 fail=0 error=0 skip=2")}, mixedFiles) {
		if c.Passed || !c.Alternate || len(c.Unmapped) != 2 || c.Unmapped[0] != acl || c.Unmapped[1] != hurl {
			t.Fatal(c)
		}
	}
	wire := r
	const runner = "apps/billing-delivery-worker/test-integration.sh"
	wire.Argv = []string{"tools/dev-helpers/test-run.sh", ".", "--files", runner, "wallet.sql"}
	for _, c := range q.CheckResults([]Entry{entry(wire, "skip  "+runner+"  0s  -  # no runner for this file type\ntest-run: pass=1 fail=0 error=0 skip=1")}, wire) {
		if c.Passed || !c.Alternate || len(c.Unmapped) != 1 || c.Unmapped[0] != runner {
			t.Fatal(c)
		}
	}
	const paired = "apps/caselaw-platform-api-e2e/pacer-paired/"
	fixture := r
	fixture.Argv = []string{"tools/dev-helpers/test-run.sh", ".", "--files"}
	var fixtureLog strings.Builder
	for _, path := range []string{"manifest.sha256", "run-http.sh", "cases/absence.hurl", "sql/seed-common.sql", "upgrade/post-checks.sql"} {
		fixture.Argv = append(fixture.Argv, paired+path)
		fmt.Fprintf(&fixtureLog, "skip  %s  0s  -  # no runner for this file type\n", paired+path)
	}
	fixtureLog.WriteString("test-run: pass=0 fail=0 error=0 skip=5")
	for _, c := range q.CheckResults([]Entry{entry(fixture, fixtureLog.String())}, fixture) {
		if c.Passed || !c.Alternate || !slices.Equal(c.Unmapped, fixture.Argv[3:]) {
			t.Fatal(c)
		}
	}
	for _, file := range []string{"unrelated.hurl", "elsewhere.allowlist", "other/test-integration.sh", paired + "other.sh", paired + "sql/../../other.sql"} {
		unsupported := r
		unsupported.Argv = []string{"tools/dev-helpers/test-run.sh", ".", "--files", file}
		for _, c := range q.CheckResults([]Entry{entry(unsupported, "skip  "+file+"  0s  -  # no runner for this file type\ntest-run: pass=0 fail=0 error=0 skip=1")}, unsupported) {
			if c.Passed || c.Alternate != (filepath.Clean(file) == file) {
				t.Fatal(c)
			}
		}
	}
	passed := entry(r, success)
	check(true, passed)
	other := r
	other.Runtime = "other"
	check(false, entry(other, success))
	other = r
	other.Attempt++
	failed := entry(other, success)
	failed.Result.Exit = 1
	check(false, failed, passed)
	check(false, passed, failed)
}
