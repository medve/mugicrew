package testqueue

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestLightDefaultAndExpensiveOperations(t *testing.T) {
	for want, cases := range map[Class][]string{
		Light: {
			"cd apps/widget && env CGO_ENABLED=0 go test -mod=vendor ./...", "go test -race ./small", "pnpm nx run service:test", "custom-check --new-flag", "env UNKNOWN=1 bash scripts/test-corpus-go.sh connect", "go test ./pkg", "make check-search", "pnpm nx run billing-provisioner:test", "env GOFLAGS=-json pnpm nx run service:test --outputStyle=static --skip-nx-cache",
			"tools/dev-helpers/test-run.sh . --files a.spec.ts b.spec.ts --base origin/master",
			"tools/dev-helpers/test-run.sh . --files apps/db/src/V12__new.sql",
			"tools/dev-helpers/test-run.sh . --files apps/caselaw-platform-api-db-e2e/src/guard.sql",
			"env PGTAP_TEST_PATHS=/tests/a.sql pnpm nx run caselaw-platform-api-db-e2e:test-current-schema",
			"pnpm nx run-many -t lint -p one,two", "env -C app bash local-test.sh",
		},
		Heavy: {
			"pnpm nx run caselaw-web-app-e2e:e2e-bdd", "pnpm nx run scripts:search-completeness", "go test -race ./...", "go test ./... && cd apps/widget",
			"bash scripts/validate.sh", "pnpm nx test clusters", "pnpm nx run-many -t test -p service,clusters", "make all", "make test-db", "make test-api", "env PGTAP_FILES=a.sql make test-db", "make check build-go", "go test ./...", "pnpm nx affected -t test", "pnpm nx run-many -t test", "pnpm nx run web:build", "pnpm playwright test", "npx cypress run", "docker compose up", "docker buildx bake", "flyway migrate",
			"tools/dev-helpers/test-run.sh . --files a.spec.ts --full",
			"pnpm nx run caselaw-platform-api-db-e2e:test-current-schema", "env -C app bash ../../scripts/local/e2e-compose-test.sh --up api-db --run hurl",
		},
	} {
		for _, line := range cases {
			for _, argv := range [][]string{strings.Fields(line), {"bash", "-ec", "cd app && " + line + "; true"}} {
				got, why := classify(Request{Argv: argv})
				if got != want {
					t.Errorf("%q got %s (%s), want %s", argv, got, why, want)
				}
			}
		}
	}
}

func TestSharedStackIndependentOfClass(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	claim := func(line string, class Class) byte {
		return fixtureClaim(Entry{Class: class, Request: Request{Dir: dir, Argv: strings.Fields(line)}})
	}
	for _, class := range []Class{Light, Heavy} {
		for _, line := range []string{"pnpm nx run-many -t test --skip-nx-cache", "nx affected -t test", "nx run-many -t test --projects=*", "docker compose up", "env COMPOSE_FILE=other make test-db", "bash -c docker compose run x", "tools/dev-helpers/test-run.sh . --files x.sql", "scripts/ci/bin/test-shell a.bats", "env BILLING_QUOTA_GATE_INTEGRATION_DSN=fixture go test ."} {
			if got := claim(line, class); got != sharedFixture || !fixtureConflict(got, sharedFixture) || !fixtureConflict(got, broadSuite) || !fixtureConflict(0, got) {
				t.Errorf("missing exclusion for %s", line)
			}
		}
		for _, line := range []string{"nx run-many -t lint", "nx run-many -p widget -t test", "make test-db", "env -C apps/caselaw-corpus-api-e2e bash ../../scripts/local/e2e-compose-test.sh --up api-db --run hurl", "bash scripts/test-corpus-go.sh connect", "go test ./pkg"} {
			if claim(line, class) != independent {
				t.Errorf("unexpected conflict for %s", line)
			}
		}
	}
	t.Setenv("COMPOSE_FILE", "override.yml")
	if claim("make test-db", Heavy) != sharedFixture {
		t.Fatal("inherited override escaped")
	}
}

func TestUpgradeOnlyQueuedRequests(t *testing.T) {
	q := Queue{Dir: t.TempDir()}
	var old []Entry
	for _, id := range []string{"waiting", "running", "done"} {
		r := Request{Owner: id, Dir: q.Dir, Root: q.Dir, Runtime: "fixture", Head: strings.Repeat("f", 40), Attempt: 1, Argv: []string{"bash", "scripts/test-corpus-go.sh", "connect"}}
		if _, err := q.Submit(r); err != nil {
			t.Fatal(err)
		}
		entry := Entry{Request: r, ID: r.id(), Class: Heavy, ClassifierVersion: 7}
		old = append(old, entry)
		file := q.path(entry.ID, "request.json")
		if err := writeJSON(file, entry); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, time.Unix(100, 0), time.Unix(100, 0)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSON(filepath.Join(q.Dir, "queue.json"), old); err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(q.path(old[1].ID, "run.lock"), syscall.LOCK_EX, true)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := writeJSON(q.path(old[2].ID, "result.json"), Result{}); err != nil {
		t.Fatal(err)
	}
	if err := q.Poll(Limits{}, func(Entry) (int, bool) { return 0, true }, ""); err != nil {
		t.Fatal(err)
	}
	got, err := q.Entries()
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range got {
		file := q.path(e.ID, "request.json")
		var saved Entry
		if err := readJSON(file, &saved); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil || info.ModTime().Unix() != 100 || e.ID != old[i].ID || saved.Class != e.Class || (e.Class == Light) != (i == 0) || (e.ClassifierVersion == classifierVersion) != (i == 0) {
			t.Fatal(e)
		}
	}
}

func TestLightVerificationRequestPersistsOriginalCommand(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "git@gitlab.com:caselaw-group/caselaw-project.git")
	r := Request{Owner: "stage", Root: dir, Dir: dir, Head: strings.Repeat("a", 40), Runtime: "fixture-runtime", Attempt: 1,
		Argv: []string{"env", "NX_DAEMON=false", "bash", "-ec", "./node_modules/.bin/nx test billing-quota-gate --skip-nx-cache"}}
	q := Queue{Dir: t.TempDir()}
	id, err := q.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved Entry
	if err := readJSON(q.path(id, "request.json"), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ClassificationReason != "default" || saved.CommandSignature != "shell" {
		t.Fatalf("missing classification evidence: %+v", saved)
	}
	if saved.Class != Light || !slices.Equal(saved.Argv, r.Argv) || saved.Request.id() != r.id() {
		t.Fatalf("saved request differs from original: %+v", saved)
	}
}

func TestCommandSignatureDoesNotExposeArguments(t *testing.T) {
	for _, cmd := range []string{"env TOKEN=private make test-db", "pnpm nx run private:private", "bash -ec private", "/tmp/private --secret=private"} {
		if sig := commandSignature(strings.Fields(cmd)); sig == "" || strings.Contains(sig, "private") {
			t.Fatal(sig)
		}
	}
}

func TestGateOverlapOnlyWithSharedIntegration(t *testing.T) {
	cmd := "pnpm nx run-many -t compile,lint,test,test-race -p billing-quota-gate"
	t.Setenv("BILLING_QUOTA_GATE_INTEGRATION_DSN", "")
	if gateOverlap(strings.Fields(cmd)) {
		t.Fatal("standalone unit tests blocked")
	}
	t.Setenv("BILLING_QUOTA_GATE_INTEGRATION_DSN", "fixture")
	if fixtureClaim(Entry{Request: Request{Argv: []string{"bash", "-c", "cd apps/billing-quota-gate && go test ./..."}}}) != sharedFixture {
		t.Fatal("scoped Go still needs its integration DB lock")
	}
	for _, line := range []string{"nx run-many -t test,test-race", "nx affected --targets=test,test-race"} {
		if !gateOverlap(strings.Fields(line)) || gateOverlap(strings.Fields(line+" --parallel=1")) {
			t.Fatal(line)
		}
	}
	if !gateOverlap(strings.Fields(strings.Replace(cmd, "nx run-many", "nx --verbose run-many", 1))) {
		t.Fatal("leading output flag hid shared targets")
	}
	if !gateOverlap(strings.Fields(cmd)) || !gateOverlap([]string{"bash", "-ec", cmd + " --parallel=2"}) || gateOverlap(strings.Fields(cmd+" --parallel=1")) || gateOverlap(strings.Fields(strings.Replace(cmd, ",test-race", "", 1))) {
		t.Fatal("incorrect overlap detection")
	}
}

func TestRejectUnsupportedHelperBeforeAdmission(t *testing.T) {
	q := Queue{Dir: t.TempDir()}
	r := Request{Dir: q.Dir, Root: q.Dir, Owner: "a", Attempt: 1, Runtime: "local", Head: strings.Repeat("1", 40), Argv: strings.Fields("env UNKNOWN=x tools/dev-helpers/test-run.sh . --files a.ts")}
	if _, err := q.Submit(r); err != nil {
		t.Fatal(err)
	}
	entries, err := q.Entries()
	if err != nil || len(entries) != 1 || entries[0].Status != Done || entries[0].Result.Exit != -1 {
		t.Fatal(entries, err)
	}
}

func TestProjectShellSharesOnlyItsOwnFixture(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	file := "scripts/ci/example.bats"
	projecttest.WriteFile(t, filepath.Join(dir, file), "@test 'stub' { true; }")
	if err := os.Symlink("example.bats", filepath.Join(dir, "scripts/ci/link.bats")); err != nil {
		t.Fatal(err)
	}
	projecttest.Commit(t, dir)
	e := Entry{Request: Request{Dir: dir, Head: "HEAD", Argv: []string{"scripts/ci/bin/test-shell", file}}}
	claim := fixtureClaim(e)
	if claim != ciShell || fixtureConflict(claim, sharedFixture) || !fixtureConflict(claim, claim) || !fixtureConflict(claim, 0) {
		t.Fatal(claim)
	}
	group := e
	group.fixture = claim
	disjoint := group
	disjoint.Argv = []string{"scripts/ci/bin/test-shell", "scripts/ci/different.bats"}
	if group.conflicts(disjoint) || !group.conflicts(group) {
		t.Fatal("only overlapping files must wait")
	}
	e.fixture = sharedFixture
	for _, bad := range []string{"scripts/ci/link.bats", "scripts/ci/missing.bats", "../../outside.bats", "apps/db/test.bats", "--jobs"} {
		e.Argv = []string{"scripts/ci/bin/test-shell", file, bad}
		if fixtureClaim(e) != sharedFixture || !group.conflicts(e) || !e.conflicts(group) {
			t.Fatal(bad)
		}
	}
}
