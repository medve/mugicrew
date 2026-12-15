package testqueue

import (
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestFocusedForms(t *testing.T) {
	repo := func(name string) string {
		dir := t.TempDir()
		projecttest.Git(t, dir, "init", "-b", "main", "--template=")
		projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/"+name+".git")
		return dir
	}
	p, m, c := repo("caselaw-project"), repo("caselaw-manage"), repo("caselaw-corpus")
	check := func(dir string, want Class, argv []string) {
		t.Helper()
		saved := slices.Clone(argv)
		got, why := classify(Request{Dir: dir, Argv: argv})
		if got != want || !slices.Equal(saved, argv) {
			t.Errorf("%q: got %s (%s), want %s", saved, got, why, want)
		}
	}
	const spec = "tools/dev-helpers/test-run.sh . --files apps/caselaw-web-app/src/projects/case-details/case-details.spec.ts"
	const plans = "pnpm --filter @caselaw-manage/web test src/app/plans --maxWorkers=2"
	const lint = "pnpm exec nx run-many -t lint --projects=manage-web,manage-plan-card --parallel=1 --output-style=static"
	for _, s := range []string{spec + " --base checkpoint/amw-di6.28", spec + " --base origin/master", spec + " --base " + strings.Repeat("a", 40), "env NO_COLOR=1 " + spec, "pnpm exec nx lint widget", "pnpm nx run-many -t lint --projects=widget", "env PYTHONPATH=/tmp/amw-example/packages pnpm nx run caselaw-billing-db:lint"} {
		check(p, Light, strings.Fields(s))
	}
	for _, s := range []string{spec + " --base --full", spec + " --base ../x", spec + " --base HEAD --full", spec + " --base HEAD --background", "pnpm exec nx affected -t lint", "pnpm nx run-many -t lint --projects=widget,api", "env PYTHONPATH=/tmp/amw-example pnpm nx run app:test"} {
		check(p, Heavy, strings.Fields(s))
	}
	for _, cmd := range []string{"run widget:lint", "test alert-hygiene"} {
		a, b := strings.Fields("pnpm nx "+cmd), strings.Fields("pnpm exec nx "+cmd)
		if commandSignature(a) != commandSignature(b) || SuiteLabel(a) != SuiteLabel(b) || SuiteLabel(b) == "other" {
			t.Errorf("inconsistent Nx labels for %s", cmd)
		}
	}
	check(m, Light, strings.Fields("env SYNCKIT_TIMEOUT=60000 "+lint))
	check(m, Light, strings.Fields("env NO_COLOR=1 "+plans))
	check(m, Light, []string{"bash", "-c", plans})
	check(m, Heavy, strings.Fields(lint+" --all"))
	check(m, Heavy, strings.Fields(strings.Replace(lint, "manage-web", "manage-web-e2e", 1)))
	check(m, Heavy, strings.Fields(strings.Replace(lint, "--parallel=1", "--parallel=5", 1)))
	check(c, Light, strings.Fields("env -u HOST_PROJECT_PATH make check-lineage"))
	check(c, Heavy, strings.Fields("env -u OTHER make check-lineage"))
	check(c, Heavy, strings.Fields("make test-db"))
	if _, err := foreground(strings.Fields("env NO_COLOR=1 "+spec), p); err != nil {
		t.Error(err)
	}
	t.Setenv("COMPOSE_FILE", "override.yml")
	if isolatedCorpus(Request{Dir: c, Argv: strings.Fields("make test-db")}) {
		t.Error("inherited Compose override considered isolated")
	}
	t.Setenv("BILLING_QUOTA_GATE_INTEGRATION_DSN", "fixture")
	if !gateOverlap(strings.Fields("pnpm exec nx run-many -t test,test-race --projects=billing-quota-gate")) {
		t.Error("missed parallel Gate tests")
	}
}

func TestPlatformGuardsShareFocusedSchemaJob(t *testing.T) {
	const src = "apps/caselaw-platform-api-db-e2e/src/"
	a := []string{"tools/dev-helpers/test-run.sh", ".", "--files"}
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "18_rls_behavioral", "93_tenant_isolation_sweep"} {
		a = append(a, src+n+".sql")
	}
	if !platformFiles(a, ".") || platformFiles(append(a, src+"g.sql"), ".") || platformFiles(a[:10], ".") {
		t.Fatal("expected six files plus the standard pair only")
	}
}

func TestRegressionSummary(t *testing.T) {
	path := t.TempDir() + "/result"
	const line = "test-run: pass=3 fail=0 error=0 skip=0 base-red=0 base-green=0 base-unproven=3 base-existing=0"
	for log, want := range map[string]string{"other\n" + line: line, line + " extra": "", line + "\n" + line: ""} {
		projecttest.WriteFile(t, path, log)
		if got := HelperSummary(path); got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}

func TestFailedFilesKeepBaseAndRejectUnmappedFailures(t *testing.T) {
	log := t.TempDir() + "/log"
	const helper = "tools/dev-helpers/test-run.sh . --files "
	const summary = "test-run: pass=1 fail=1 error=0 skip=0"
	args := strings.Fields(helper + "a.sql b.sql --base origin/master")
	for _, bad := range []string{"foreign.sql", "--full", "b.sql"} {
		projecttest.WriteFile(t, log, "fail  "+bad+"  12s  /tmp/fixture\n"+summary)
		got := FailedFiles(args, ".", log)
		if bad == "b.sql" {
			if !slices.Equal(got, strings.Fields(helper+"b.sql --base origin/master")) {
				t.Fatal(got)
			}
		} else if got != nil {
			t.Fatal(got)
		}
	}
}

func TestProjectBaseOrder(t *testing.T) {
	const src = "apps/caselaw-platform-api-db-e2e/src/"
	const base = "--base checkpoint/ws-1"
	const helper = "tools/dev-helpers/test-run.sh . "
	files := "--files " + src + "a.sql " + src + "b.sql"
	log := t.TempDir() + "/log"
	projecttest.WriteFile(t, log, "fail  "+src+"b.sql  1s  fixture\ntest-run: pass=1 fail=1 error=0 skip=0")
	for _, cmd := range []string{helper + base + " " + files, helper + files + " " + base, strings.Replace(helper, " . ", " /tmp/work ", 1) + base + " " + files} {
		a := strings.Fields(cmd)
		if !platformFiles(a, "/tmp/work") || !slices.Equal(FailedFiles(a, "/tmp/work", log), strings.Fields(strings.ReplaceAll(cmd, src+"a.sql ", ""))) {
			t.Fatal(cmd)
		}
	}
	for _, args := range []string{base + " " + files + " " + base, "--base ../foo " + files, base + " " + files + " --full", "--base --files x", "--base  " + files} {
		if platformFiles(strings.Fields(helper+args), ".") {
			t.Fatal(args)
		}
	}
}

func TestFullCorpusReceipt(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	r := Request{Dir: dir, Runtime: "caselaw-workspace", Argv: []string{"make", "test-db"}}
	for _, key := range []string{"MAKEFLAGS", "PGTAP_FILES", "PGTAP_TEST_PATHS", "COMPOSE_FILE"} {
		t.Setenv(key, "x")
		if fullCorpusDB(r) {
			t.Fatal(key)
		}
		t.Setenv(key, "")
	}
	if !fullCorpusDB(r) {
		t.Fatal("unfiltered gate missing")
	}
	for _, cmd := range []string{"make -n test-db", "env PGTAP_FILES=a.sql make test-db", "make test-db PGTAP_FILES=a.sql", "bash -c true"} {
		r.Argv = strings.Fields(cmd)
		if fullCorpusDB(r) {
			t.Fatal(cmd)
		}
	}
}
