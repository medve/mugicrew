package testqueue

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestProjectSelectionBeforeAdmission(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "effort/build", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	helper := filepath.Join(dir, projectHelper)
	projecttest.WriteFile(t, helper, `#!/bin/sh
case "$*" in
 *--dry-run) printf '%s' "$PREVIEW";;
 *) touch started; exit 1;;
esac
`)
	if err := os.Chmod(helper, 0755); err != nil {
		t.Fatal(err)
	}
	projecttest.Commit(t, dir)
	const name = "docker-compose.overlay.yml"
	for _, tc := range []struct {
		preview, option string
		class           Class
		fixture         byte
		alternate       bool
	}{
		{"dry-run: skip " + name + "  # no runner for this file type", "", "", 0, true},
		{"dry-run: skip " + name + "  # no runner for this file type", "--base main", "", 0, false},
		{"", "--full", "", 0, false},
		{"", "", "", 0, false}, // The native preview omits skip_all jobs.
		{"dry-run: skip " + name + "  # no project.json above the file", "", "", 0, false},
		{"dry-run:   test orphan", "", "", 0, false},
		{"dry-run: pnpm nx run app:test -- docker-compose.overlay.yml\ndry-run:   test build.spec.ts", "", Light, independent, false},
		{"dry-run: env PGTAP_TEST_PATHS=/tests/x.sql pnpm nx run app:test-current-schema\ndry-run:   test x.sql", "", Light, sharedFixture, false},
		{"dry-run: env 'PGTAP_TEST_PATHS=/tests/a.sql /tests/b.sql' pnpm nx run app:test-current-schema\ndry-run:   test a\ndry-run:   test b", "", Light, sharedFixture, false},
		{"dry-run: env 'ACTIVITY_SMOKE_TESTS=a.sql b.sql' bash apps/caselaw-activity-api-db/scripts/smoke.sh\ndry-run:   test a\ndry-run:   test b", "", Heavy, sharedFixture, false},
		{"dry-run: env PGTAP_TEST_PATHS= pnpm nx run app:test-current-schema\ndry-run: node --test b\ndry-run:   test b", "", "", 0, false},
		{"dry-run: pnpm nx run app:test\ndry-run:   test module:app", "--full", Heavy, independent, false},
	} {
		t.Run(tc.option+tc.preview, func(t *testing.T) {
			t.Setenv("PREVIEW", tc.preview)
			r := Request{Owner: "build", Root: dir, Dir: dir, Head: strings.Repeat("a", 40), Runtime: "fixture", Attempt: 1, Argv: append([]string{projectHelper, ".", "--files", name}, strings.Fields(tc.option)...)}
			q := AtCommon(t.TempDir())
			if _, err := q.SubmitLocal(r, func(string) error { return nil }); err != nil {
				t.Fatal(err)
			}
			e, err := q.Latest(r.Owner)
			if err != nil {
				t.Fatal(err)
			}
			if tc.class != "" {
				if e.Plan.Nx != strings.Contains(tc.preview, "pnpm nx run ") {
					t.Fatal("wrong Nx requirement", e.Plan)
				}
				if e.Status != Queued || e.Class != tc.class || fixtureClaim(e) != tc.fixture {
					t.Fatal(e)
				}
				return
			}
			c := q.CheckResults([]Entry{e}, r)[contract.CommandKey(r.Argv)]
			if e.Status != Done || e.Result.Exit == 0 || c.Passed || c.Alternate != tc.alternate {
				t.Fatal(e, c)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); !os.IsNotExist(err) {
		t.Fatal("actual command started")
	}
}

func TestProjectRepairPreservesCompletedAndUnmapped(t *testing.T) {
	q := AtCommon(t.TempDir())
	root := q.Dir
	entry := func(files, tests, log string, exit int) Entry {
		r := Request{Owner: "stage", Root: root, Dir: root, Head: strings.Repeat("a", 40), Runtime: "fixture", Attempt: 1, Argv: append([]string{projectHelper, ".", "--files"}, strings.Fields(files)...)}
		path := q.path(r.id(), "output.log")
		projecttest.WriteFile(t, path, log)
		return Entry{Request: r, ID: r.id(), Status: Done, Plan: &ProjectPlan{Tests: strings.Fields(tests)}, Result: &Result{Log: path, Exit: exit}}
	}
	first := entry("a b .gitignore", "a b", "pass  a  1s  log\nerror  b  1s  log\nskip  .gitignore  0s  -  # no runner for this file type\ntest-run: pass=1 fail=0 error=1 skip=1", 1)
	first.Plan.Unmapped = []string{".gitignore"}
	key := contract.CommandKey(first.Argv)
	result := func(entries ...Entry) contract.CheckReceipt {
		return q.CheckResults(append([]Entry{first}, entries...), first.Request)[key]
	}
	c := result()
	// The narrower repair runs after the effort worktree was recreated.
	root = t.TempDir()
	fixed := entry("b", "b", "pass  b  1s  log\ntest-run: pass=1 fail=0 error=0 skip=0", 0)
	if !slices.Equal(c.Remaining, fixed.Argv) || !slices.Equal(c.Completed, []string{"a"}) || c.Alternate || c.Passed {
		t.Fatal(c)
	}
	if c = result(fixed); !c.Alternate || c.Passed || len(c.Completed) != 2 || len(c.Remaining) != 0 || !slices.Equal(c.Unmapped, first.Plan.Unmapped) {
		t.Fatal(c)
	}
	earlier := q.CheckResults([]Entry{fixed, first}, first.Request)[key]
	if earlier.Alternate || earlier.Passed {
		t.Fatal("a later failure lost to an earlier pass")
	}
	all := entry("source b c", "a b c", "pass  a  1s  log\nfail  b  1s  log\nfail  c  1s  log\ntest-run: pass=1 fail=2 error=0 skip=0", 1)
	part := entry("b c", "b c", "fail  b  1s  log\npass  c  1s  log\ntest-run: pass=1 fail=1 error=0 skip=0", 1)
	joined := q.CheckResults([]Entry{all, part, fixed}, first.Request)[contract.CommandKey(all.Argv)]
	if !joined.Passed || !sameTests(joined.Completed, all.Plan.Tests) {
		t.Fatal(joined)
	}
	for _, bad := range []Entry{entry("b", "b", "pass  other  1s  log\ntest-run: pass=1 fail=0 error=0 skip=0", 0), entry("b", "b", "skip  b  0s  -  # no runner for this file type\ntest-run: pass=0 fail=0 error=0 skip=1", 0)} {
		if c = result(bad); c.Passed || c.Alternate {
			t.Fatal(c)
		}
	}
}

func TestExternalCorpusSlot(t *testing.T) {
	t.Setenv("GITLAB_CI", "")
	dir := t.TempDir()
	old := corpusLockDir
	corpusLockDir = t.TempDir()
	t.Cleanup(func() { corpusLockDir = old })
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	q := AtCommon(t.TempDir())
	r := Request{Owner: "schema", Root: dir, Dir: dir, Head: strings.Repeat("a", 40), Attempt: 1, Runtime: "fixture"}
	r.Argv = []string{"bash", "-ec", SchemaBatch, "schema", "-", r.Head, "--run", "pgtap"}
	if _, err := q.Submit(r); err != nil {
		t.Fatal(err)
	}
	r.Owner, r.Argv = "other", []string{"make", "check"}
	if _, err := q.Submit(r); err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(filepath.Join(corpusLockDir, "local-harness"), syscall.LOCK_EX|syscall.LOCK_NB, true)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	limits := Limits{Heavy: 1}
	status, err := q.Activities(limits)
	if a := status["schema"]; err != nil || a.Wait != "corpus-local-slot" || len(a.Holders) != 0 || status["other"].Class != Heavy {
		t.Fatal(status, err)
	}
	var seen []string
	poll := func() {
		err := q.PollWithAdmission(limits, func(Entry) (int, bool) { return 0, true }, "", func(e Entry) Rejection {
			seen = append(seen, e.Owner)
			return Rejection{"fixture", "stop at admission"}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	poll()
	if !slices.Equal(seen, []string{"other"}) {
		t.Fatal(seen)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	poll()
	poll()
	if !slices.Equal(seen, []string{"other", "schema"}) {
		t.Fatal(seen)
	}
}

func TestManagedSchemaFixture(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	head := strings.Repeat("a", 40)
	cmd := []string{"bash", "-ec", SchemaBatch, "schema", "-", head, "--run", "pacerprep"}
	claim := func(argv []string) byte {
		e := Entry{Request: Request{Dir: dir, Head: head, Argv: argv}}
		e.classify()
		if e.Class != Heavy {
			t.Fatal(e.Class)
		}
		return fixtureClaim(e)
	}
	if claim(cmd) != independent {
		t.Fatal("isolated batch blocked")
	}
	for i, s := range map[int]string{2: SchemaBatch + "\ntrue", 4: "other", 5: "stale", 7: "custom"} {
		changed := slices.Clone(cmd)
		changed[i] = s
		if claim(changed) != sharedFixture {
			t.Fatal(i)
		}
	}
	t.Setenv("COMPOSE_PROJECT_NAME", "override")
	if claim(cmd) != sharedFixture {
		t.Fatal("shared override escaped")
	}
}

func TestFreshCheckoutCannotSilentlyReplaySameRevision(t *testing.T) {
	q := AtCommon(t.TempDir())
	r := Request{Owner: "build", Dir: q.Dir, Root: q.Dir, Runtime: "fixture", Head: strings.Repeat("a", 40), Argv: []string{"make", "test-db"}, Attempt: 1}
	id, err := q.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	if err = writeJSON(q.path(id, "result.json"), Result{Log: q.path(id, "output.log"), CorpusDB: true}); err != nil {
		t.Fatal(err)
	}
	r.Root = t.TempDir()
	r.Dir = r.Root
	rejected, err := q.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	e, err := q.Latest(r.Owner)
	if err != nil || e.Status != Done || e.Result.Exit != -1 || !strings.Contains(e.Result.Error, id) {
		t.Fatal(e, err)
	}
	r.Attempt++
	r.RetryReason = rejected + ": original checkout no longer exists"
	if _, err = q.Submit(r); err != nil {
		t.Fatal(err)
	}
	if e, err = q.Latest(r.Owner); err != nil || e.Status != Queued {
		t.Fatal(e, err)
	}
}

func TestRelocatedEvidence(t *testing.T) {
	q := AtCommon(t.TempDir())
	old := Request{Owner: "build", Head: strings.Repeat("b", 40), Runtime: "fixture", Root: "/old", Dir: "/old/project", Attempt: 3, Argv: []string{"scripts/ci/bin/test-shell", "proof.bats"}}
	current := old
	current.Root, current.Dir, current.Attempt = "/new", "/new/project", 1
	record := func(r Request, exit int) Entry {
		log := q.path(r.id(), "output.log")
		projecttest.WriteFile(t, log, "1..1\nok 1 sample\n")
		return Entry{ID: r.id(), Request: r, Status: Done, Result: &Result{Log: log, Exit: exit}}
	}
	pass := record(old, 0)
	key := contract.CommandKey(old.Argv)
	read := func(scope Request, entries ...Entry) contract.CheckReceipt {
		return q.CheckResults(entries, scope)[key]
	}
	if got := read(current, pass); !got.Passed || got.ID != pass.ID {
		t.Fatal(got)
	}
	for _, change := range []func(*Request){
		func(r *Request) { r.Owner = "sibling" },
		func(r *Request) { r.Head = strings.Repeat("c", 40) },
		func(r *Request) { r.Runtime = "different" },
		func(r *Request) { r.Dir = r.Root + "/different" },
	} {
		other := current
		change(&other)
		if read(other, pass).ID != "" {
			t.Fatal(other)
		}
	}
	duplicate := record(current, -1)
	duplicate.Result.Log = q.path(duplicate.ID, "rejected.log")
	duplicate.Result.Error = "No test ran. Request " + pass.ID + " already ran on this revision in another checkout."
	if got := read(current, pass, duplicate); !got.Passed || got.ID != pass.ID {
		t.Fatal(got)
	}
	failed := record(current, 1)
	if got := read(current, pass, failed); got.Passed || got.ID != failed.ID {
		t.Fatal(got)
	}
	if err := os.Remove(pass.Result.Log); err != nil {
		t.Fatal(err)
	}
	if read(current, pass).Passed {
		t.Fatal("restored missing proof")
	}
	for _, argv := range [][]string{ProjectSetup(), {"bash", "-c", "true"}, {"scripts/ci/bin/test-shell", "/old/project/test.bats"}} {
		old.Argv = argv
		if len(q.CheckResults([]Entry{record(old, 0)}, current)) != 0 {
			t.Fatalf("carried over %q", argv)
		}
	}
}

func TestFreshCheckoutCanRepairOrInstallWithoutDuplicateRejection(t *testing.T) {
	for _, argv := range [][]string{ProjectSetup(), {"make", "test-api"}} {
		q := AtCommon(t.TempDir())
		r := Request{Owner: "build", Dir: q.Dir, Root: q.Dir, Runtime: "fixture", Head: strings.Repeat("b", 40), Argv: argv, Attempt: 1}
		id, err := q.Submit(r)
		if err != nil {
			t.Fatal(err)
		}
		exit := 0
		if argv[0] == "make" {
			exit = 1
			r.Attempt++
			r.RetryReason = id + ": restored missing runtime dependencies"
		}
		if err := writeJSON(q.path(id, "result.json"), Result{Exit: exit, Log: q.path(id, "output.log")}); err != nil {
			t.Fatal(err)
		}
		r.Root = t.TempDir()
		r.Dir = r.Root
		if _, err := q.Submit(r); err != nil {
			t.Fatal(err)
		}
		if e, err := q.Latest(r.Owner); err != nil || e.Status != Queued {
			t.Fatal(e, err)
		}
	}
}

func TestRelocatedLegacyBaselineKeepsOnlyConclusiveProof(t *testing.T) {
	q := AtCommon(t.TempDir())
	r := Request{Owner: "build", Head: strings.Repeat("b", 40), Runtime: "fixture", Argv: []string{projectHelper, ".", "--files", "a", "--base", strings.Repeat("a", 40)}}
	entry := func(root string, attempt, exit int, summary string) Entry {
		r.Root, r.Dir, r.Attempt = root, root, attempt
		log := q.path(r.id(), "output.log")
		projecttest.WriteFile(t, log, "pass  a  1s  log\ntest-run: pass=1 fail=0 error=0 skip=0 "+summary+" base-existing=0")
		return Entry{Request: r, ID: r.id(), Status: Done, Result: &Result{Log: log, Exit: exit}}
	}
	red := entry("/old", 3, 0, "base-red=1 base-green=0 base-unproven=0")
	unknown := entry("/next", 1, 3, "base-red=0 base-green=0 base-unproven=1")
	green := entry("/next", 2, 3, "base-red=0 base-green=1 base-unproven=0")
	r.Root, r.Dir = "/fresh", "/fresh"
	key := contract.CommandKey(r.Argv)
	if got := q.CheckResults([]Entry{red, unknown}, r)[key]; !got.Passed || got.ID != red.ID {
		t.Fatal(got)
	}
	if got := q.CheckResults([]Entry{red, unknown, green}, r)[key]; got.Passed || !got.NeedsChange || got.ID != green.ID {
		t.Fatal(got)
	}
}

func TestRetryDependsOnFailure(t *testing.T) {
	for _, tc := range []struct {
		exit    int
		summary string
		green   bool
	}{
		{1, "fail  a  1s  log  # no result line for the file\ntest-run: pass=0 fail=1 error=0 skip=0", false},
		{3, "pass  a  1s  log\ntest-run: pass=1 fail=0 error=0 skip=0 base-red=0 base-green=1 base-unproven=0 base-existing=0", true},
		{1, "pass  a  1s  log\nerror  b  1s  log\ntest-run: pass=1 fail=0 error=1 skip=0 base-red=0 base-green=1 base-unproven=0 base-existing=0", true},
	} {
		q := AtCommon(t.TempDir())
		r := Request{Owner: "build", Head: strings.Repeat("b", 40), Runtime: "fixture", Root: q.Dir, Dir: q.Dir, Argv: []string{projectHelper, ".", "--files", "a"}, Attempt: 1}
		tests := []string{"a"}
		if tc.green && tc.exit == 1 {
			tests = append(tests, "b")
			r.Argv = append(r.Argv, "b")
		}
		if tc.green {
			r.Argv = append(r.Argv, "--base", strings.Repeat("a", 40))
		}
		id, err := q.submit(r, Rejection{}, &ProjectPlan{Tests: tests})
		if err != nil {
			t.Fatal(err)
		}
		log := q.path(id, "output.log")
		projecttest.WriteFile(t, log, tc.summary)
		if err := writeJSON(q.path(id, "result.json"), Result{Exit: tc.exit, Log: log}); err != nil {
			t.Fatal(err)
		}
		r.Attempt++
		r.RetryReason = id + ": restored missing runtime dependencies"
		r.Root = t.TempDir()
		r.Dir = r.Root
		if _, err = q.Submit(r); (err != nil) != tc.green {
			t.Fatal(tc, err)
		}
	}
}

func TestProjectDependencies(t *testing.T) {
	bin := t.TempDir()
	pnpm := filepath.Join(bin, "pnpm")
	projecttest.WriteFile(t, pnpm, "#!/bin/sh\ntest \"$*\" = 'exec true' && test ! -e stale\n")
	if err := os.Chmod(pnpm, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	main := t.TempDir()
	t.Setenv("CASELAW_WORKTREE_DEPENDENCIES_FROM", "")
	projecttest.Git(t, main, "init", "-b", "main", "--template=")
	projecttest.WriteFile(t, filepath.Join(main, "pnpm-lock.yaml"), "same")
	projecttest.WriteFile(t, filepath.Join(main, "scripts/worktree-refresh.sh"), "exit 0")
	projecttest.Commit(t, main)
	wt := filepath.Join(t.TempDir(), "wt")
	projecttest.Git(t, main, "worktree", "add", "--detach", wt, "HEAD")
	if prepareNx(wt, os.Stderr, false) == nil {
		t.Fatal("accepted unprepared source")
	}
	nx := filepath.Join(main, "node_modules/.bin/nx")
	projecttest.WriteFile(t, nx, "#!/bin/sh\nexit 0")
	if err := os.Chmod(nx, 0755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := prepareNx(wt, os.Stderr, false); err != nil {
			t.Fatal(err)
		}
	}
	if target, err := os.Readlink(filepath.Join(wt, "node_modules")); err != nil || target != filepath.Join(main, "node_modules") {
		t.Fatal(target, err)
	}
	if prepareNx(wt, os.Stderr, true) == nil {
		t.Fatal("CI Bats missing container metadata")
	}
	projecttest.WriteFile(t, filepath.Join(main, "node_modules/.pnpm/@nx-tools+container-metadata@7/node_modules/@nx-tools/container-metadata/dist/lib/meta.js"), "fixture")
	if err := prepareNx(wt, os.Stderr, true); err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, filepath.Join(wt, "stale"), "")
	if prepareNx(wt, os.Stderr, false) == nil {
		t.Fatal("accepted stale installed dependencies")
	}
	if err := os.Remove(filepath.Join(wt, "stale")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(wt, "node_modules")); err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, filepath.Join(wt, "pnpm-lock.yaml"), "changed")
	if prepareNx(wt, os.Stderr, false) == nil {
		t.Fatal("zero-exit refresh without Nx")
	}
	projecttest.WriteFile(t, filepath.Join(wt, "scripts/worktree-refresh.sh"), "mkdir -p node_modules/.bin; touch node_modules/.bin/nx; chmod +x node_modules/.bin/nx")
	t.Setenv("CASELAW_WORKTREE_DEPENDENCIES_FROM", t.TempDir())
	if prepareNx(wt, os.Stderr, false) == nil {
		t.Fatal("foreign dependency source")
	}
	t.Setenv("CASELAW_WORKTREE_DEPENDENCIES_FROM", "")
	if err := prepareNx(wt, os.Stderr, false); err != nil {
		t.Fatal(err)
	}
}
