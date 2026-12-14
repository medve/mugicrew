package testqueue

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestCommandClassification(t *testing.T) {
	repo := func(name, remote string) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		projecttest.Git(t, dir, "init", "-b", "main", "--template=")
		projecttest.Git(t, dir, "remote", "add", "origin", remote)
		return dir
	}
	project := repo("effort-worktree", "git@gitlab.com:caselaw-group/caselaw-project.git")
	corpus := repo("caselaw-corpus", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	other := repo("caselaw-project", "git@gitlab.com:other-group/caselaw-project.git")
	if err := os.Mkdir(filepath.Join(project, "apps"), 0700); err != nil {
		t.Fatal(err)
	}
	paths := slices.DeleteFunc(filepath.SplitList(os.Getenv("PATH")), func(path string) bool {
		return !filepath.IsAbs(path) || filepath.Clean(path) != path
	})
	if len(paths) == 0 {
		t.Fatal("fixture needs an absolute PATH entry")
	}
	path := "PATH=" + paths[0]
	pathEnv := []string{"env", path}
	for _, tc := range []struct {
		name, dir string
		argv      []string
		want      Class
	}{
		{"corpus make rule", corpus, []string{"make", "check-pacer-hardening-tests"}, Light},
		{"corpus make rule with runtime PATH", corpus, append(slices.Clone(pathEnv), "make", "check-pacer-hardening-tests"), Light},
		{"existing corpus make rule", corpus, []string{"make", "check-search"}, Light},
		{"corpus documentation checks", corpus, []string{"make", "check-uksc-coverage", "check-opinion-text-links", "check-courtlistener-contract", "check-pacer-hardening-tests"}, Light},
		{"corpus documentation and database", corpus, []string{"make", "check-opinion-text-links", "test-db"}, Heavy},
		{"corpus documentation and broad check", corpus, []string{"make", "check-opinion-text-links", "check"}, Heavy},
		{"corpus documentation check in wrong repository", project, []string{"make", "check-opinion-text-links"}, Heavy},
		{"corpus documentation with make override", corpus, []string{"make", "-f", "local.mk", "check-opinion-text-links"}, Heavy},
		{"make wrong repository", project, []string{"make", "check-pacer-hardening-tests"}, Heavy},
		{"multiple make targets", corpus, []string{"make", "check-pacer-hardening-tests", "test-api"}, Heavy},
		{"make override", corpus, []string{"make", "check-pacer-hardening-tests", "GOFLAGS=-tags=integration"}, Heavy},
		{"make API", corpus, []string{"make", "test-api"}, Heavy},
		{"make database", corpus, []string{"make", "test-db"}, Heavy},
		{"make tool override", corpus, []string{"env", "MAKEFLAGS=-fIntegration.mk", "make", "check-pacer-hardening-tests"}, Heavy},
		{"pnpm Nx alias", project, []string{"pnpm", "nx", "test", "billing-quota-gate", "--outputStyle=stream"}, Light},
		{"local Nx alias with safe environment", project, append(slices.Clone(pathEnv), "NX_DAEMON=false", "./node_modules/.bin/nx", "test", "billing-quota-gate", "--outputStyle=stream", "--skip-nx-cache"), Light},
		{"named Nx test target", project, []string{"nx", "run", "alert-hygiene:test", "--skip-nx-cache"}, Light},
		{"alert hygiene shorthand", project, []string{"pnpm", "nx", "test", "alert-hygiene", "--outputStyle=stream", "--skip-nx-cache"}, Light},
		{"single-project serial targets", project, append(slices.Clone(pathEnv), "pnpm", "nx", "run-many", "-t", "compile", "lint", "test", "-p", "billing-quota-gate", "--parallel=1", "--outputStyle=stream", "--skip-nx-cache"), Light},
		{"single-project serial targets with race", project, append(slices.Clone(pathEnv), "pnpm_config_verify_deps_before_run=false", "pnpm", "nx", "run-many", "-t", "compile,lint,test,test-race", "-p", "billing-quota-gate", "--outputStyle=stream", "--skip-nx-cache", "--parallel=1"), Light},
		{"Nx wrong repository", corpus, []string{"pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"same directory name wrong owner", other, []string{"pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"project subdirectory", filepath.Join(project, "apps"), []string{"pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"unrecognized executable with Nx name", project, []string{"./scripts/nx", "test", "billing-quota-gate"}, Heavy},
		{"extra Nx projects flag", project, []string{"pnpm", "nx", "test", "billing-quota-gate", "--projects=all"}, Heavy},
		{"tag override", project, []string{"env", "GOFLAGS=-tags=integration", "pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"nonpilot PATH", project, []string{"env", "PATH=" + other, "pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"relative PATH", project, []string{"env", "PATH=.", "pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"PATH with implicit working directory", project, []string{"env", path + string(os.PathListSeparator), "pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"duplicate environment override", project, append(slices.Clone(pathEnv), path, "pnpm", "nx", "test", "billing-quota-gate"), Heavy},
		{"unknown environment value", project, []string{"env", "NX_DAEMON=true", "pnpm", "nx", "test", "billing-quota-gate"}, Heavy},
		{"opaque environment wrapper", project, []string{"env", "-S", "pnpm nx test billing-quota-gate"}, Heavy},
		{"literal shell command", project, []string{"bash", "-c", "pnpm nx test billing-quota-gate"}, Light},
		{"shell checkout and serial checks", corpus, []string{"bash", "-ec", "cd '" + corpus + "' && make check-search;\nmake check-lineage"}, Light},
		{"env and shell wrappers", project, []string{"/usr/bin/env", "--", "NX_DAEMON=false", "bash", "-euo", "pipefail", "-c", `pnpm_config_verify_deps_before_run="false" pnpm nx test billing-quota-gate`}, Light},
		{"shell and env wrappers", project, []string{"bash", "-c", "env NX_DAEMON=false pnpm nx test billing-quota-gate && nx run alert-hygiene:test"}, Light},
		{"shell mixed with database", corpus, []string{"bash", "-ec", "make check-search && make test-db"}, Heavy},
		{"shell mixed with Compose", corpus, []string{"bash", "-ec", "make check-search && docker compose run tests"}, Heavy},
		{"shell mixed with unknown command", project, []string{"bash", "-ec", "pnpm nx test alert-hygiene && custom-runner"}, Heavy},
		{"shell with unsafe environment", project, []string{"bash", "-c", "GOFLAGS=-tags=integration pnpm nx test billing-quota-gate"}, Heavy},
		{"shell with an unknown assignment-like executable", project, []string{"bash", "-c", "./custom=script pnpm nx test billing-quota-gate"}, Heavy},
		{"shell with assignment-like executable quoted", project, []string{"bash", "-c", `"NX_DAEMON=false" pnpm nx test billing-quota-gate`}, Heavy},
		{"shell with concatenated words", corpus, []string{"bash", "-c", `make "check-search""check-lineage"`}, Heavy},
		{"shell with substitution", corpus, []string{"bash", "-c", `make check-search $(docker compose run tests)`}, Heavy},
		{"shell with expansion", corpus, []string{"bash", "-c", `make "$TARGET"`}, Heavy},
		{"shell with piping", corpus, []string{"bash", "-c", "make check-search | tee output"}, Heavy},
		{"shell with background command", corpus, []string{"bash", "-c", "make check-search & make check-lineage"}, Heavy},
		{"shell with incomplete list", corpus, []string{"bash", "-c", "make check-search &&\n"}, Heavy},
		{"shell with redirection", corpus, []string{"bash", "-c", "make check-search >output"}, Heavy},
		{"shell with positional argument", corpus, []string{"bash", "-c", "make check-search", "ignored"}, Heavy},
		{"login shell", corpus, []string{"bash", "-lc", "make check-search"}, Heavy},
		{"shell changes checkout", corpus, []string{"bash", "-c", "cd /tmp && make check-search"}, Heavy},
		{"shell wrapper around helper", project, []string{"bash", "-c", "bash tools/dev-helpers/test-run.sh . --files apps/caselaw-web-app/src/button.spec.ts"}, Heavy},
		{"bounded targets with two workers", project, []string{"pnpm", "nx", "run-many", "-t", "compile,lint,test", "-p", "billing-quota-gate", "--parallel=2"}, Light},
		{"bounded targets with repository default", project, []string{"pnpm", "nx", "run-many", "-t", "compile,lint,test", "-p", "billing-quota-gate"}, Light},
		{"multiple projects", project, []string{"pnpm", "nx", "run-many", "-t", "compile,lint,test", "-p", "billing-quota-gate,alert-hygiene", "--parallel=1"}, Heavy},
		{"container target", project, []string{"pnpm", "nx", "run-many", "-t", "build,compile,lint,test", "-p", "billing-quota-gate", "--parallel=1"}, Heavy},
		{"affected projects", project, []string{"pnpm", "nx", "affected", "-t", "test", "--parallel=1"}, Heavy},
		{"unknown go command with named case", "", []string{"go", "test", "./loop", "-run", "TestPool"}, Heavy},
		{"go all packages", "", []string{"go", "test", "./...", "-run=TestPool"}, Heavy},
		{"go named PACER test uses PostgreSQL", corpus, []string{"go", "test", "./cmd/pacerfilingtie", "-run=^TestFilingTiePostgres$"}, Heavy},
		{"focused web unit test", project, []string{"pnpm", "nx", "run", "caselaw-web-app:test", "--skip-nx-cache", "--", "src/widget.spec.ts"}, Light},
		{"full web suite", project, []string{"pnpm", "nx", "run", "caselaw-web-app:test"}, Heavy},
		{"incorrect Vitest selector", project, []string{"pnpm", "nx", "run", "caselaw-web-app:test", "--include=src/widget.spec.ts"}, Heavy},
		{"web test glob", project, []string{"pnpm", "nx", "run", "caselaw-web-app:test", "--", "src/**/*.spec.ts"}, Heavy},
		{"API test", project, []string{"pnpm", "nx", "run", "caselaw-api:test", "--", "src/server.spec.ts"}, Heavy},
		{"project helper with exact spec", project, []string{"bash", "-euo", "pipefail", "tools/dev-helpers/test-run.sh", ".", "--files", "apps/caselaw-web-app/src/button.spec.ts"}, Light},
		{"project helper full run", project, []string{"bash", "tools/dev-helpers/test-run.sh", ".", "--files", "apps/caselaw-web-app/src/button.spec.ts", "--full"}, Heavy},
		{"project helper detached run", project, append(slices.Clone(pathEnv), "bash", "tools/dev-helpers/test-run.sh", ".", "--files", "apps/caselaw-web-app/src/button.spec.ts", "--background"), Heavy},
		{"project helper starting a service", project, []string{"bash", "tools/dev-helpers/test-run.sh", ".", "--files", "apps/caselaw-api-db-e2e/src/test.sql"}, Heavy},
		{"unrecognized command", project, []string{"custom-test-runner"}, Heavy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv := slices.Clone(tc.argv)
			if got, _ := classify(Request{Dir: tc.dir, Argv: tc.argv}); got != tc.want {
				t.Errorf("%q classified as %s, want %s", tc.argv, got, tc.want)
			}
			if !slices.Equal(argv, tc.argv) {
				t.Fatal("classification changed the original argv")
			}
		})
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
	if saved.ClassificationReason != "focused_shell" || saved.CommandSignature != "nx test billing-quota-gate --skip-nx-cache" {
		t.Fatalf("missing classification evidence: %+v", saved)
	}
	if saved.Class != Light || !slices.Equal(saved.Argv, r.Argv) || saved.Request.id() != r.id() {
		t.Fatalf("saved request differs from original: %+v", saved)
	}
}

func TestClassificationEvidence(t *testing.T) {
	for _, tc := range []struct {
		argv              []string
		signature, reason string
	}{
		{[]string{"env", "SECRET=private", "make", "test-db"}, "make test-db", "unsupported_env"},
		{[]string{"env", "-u", "private", "PGTAP_TEST_PATHS=/tmp/private.sql", "make", "test-db"}, "pgtap-filter make test-db", "unsupported_env"},
		{[]string{"make", "PGTAP_FILES=/private", "test-db"}, "make pgtap-filter test-db", "make_not_focused"},
		{[]string{"make", "check", "build-go", "build-sql"}, "make check build-go build-sql", "make_not_focused"},
		{[]string{"make", "check-search"}, "make check-search", "repository_unverified"},
		{[]string{"pnpm", "nx", "run", "private:private", "--auth=private"}, "nx run <other>", "nx_not_focused"},
		{[]string{"nx", "run-many", "-t", "compile,lint,test,test-race", "-p", "billing-quota-gate", "--parallel=1"}, "nx run-many compile lint test test-race billing-quota-gate --parallel=1", "repository_unverified"},
		{[]string{"bash", "-ec", "echo private"}, "shell", "shell_not_focused"},
		{[]string{"bash", "-ec", "cd /tmp/private && make check-opinion-text-links && make PGTAP_FILES=/tmp/private.sql test-db"}, "make check-opinion-text-links + make pgtap-filter test-db", "shell_not_focused"},
		{[]string{"env", "SECRET=private", "bash", "-ec", "make test-api && docker compose run private"}, "make test-api + docker compose", "unsupported_env"},
		{[]string{"bash", "-ec", "env PGTAP_FILES=/tmp/private.sql make test-db; private-tool private"}, "pgtap-filter make test-db + <other>", "shell_not_focused"},
		{[]string{"bash", "-c", "cd \"$private\"\ngo test -race ./private -run \"$private\"\nPGTAP_FILES=private make test-db >private"}, "shell: go test -race <other> -run + pgtap-filter make test-db", "opaque_shell"},
		{[]string{"bash", "-lc", "make check-search"}, "shell: make check-search", "opaque_shell"},
		{[]string{"bash", "-ec", "pg_prove \"$private\""}, "shell: pgtap", "opaque_shell"},
		{[]string{"bash", "-ec", "echo \"private; make test-db\""}, "shell", "opaque_shell"},
		{[]string{"bash", "/tmp/private/test-run.sh", "/tmp/private", "--files", "private.spec.ts"}, "test-run.sh <other> --files <spec>", "default"},
		{[]string{"/tmp/private", "private"}, "other", "default"},
	} {
		r := Request{Dir: t.TempDir(), Argv: tc.argv}
		class, reason := classify(r)
		if sig := commandSignature(tc.argv); class != Heavy || sig != tc.signature || reason != tc.reason {
			t.Errorf("got %q %s %s, want %q heavy %s", sig, class, reason, tc.signature, tc.reason)
		}
	}
}

func TestPlatformFixtureScheduling(t *testing.T) {
	t.Setenv("BILLING_QUOTA_GATE_INTEGRATION_DSN", "")
	t.Setenv("E2E_COMPOSE_PROJECT_NAME", "")
	t.Setenv("CASELAW_API_DB_E2E_IMAGE_PREFIX", "")
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	sql := "tools/dev-helpers/test-run.sh . --files apps/caselaw-platform-api-db-e2e/src/18_rls_behavioral.sql"
	gate := "go -C " + filepath.Join(dir, "apps/billing-quota-gate") + " test -mod=vendor -race -timeout=120s -count=1 -v ./..."
	integration := "env GOTOOLCHAIN=local CGO_ENABLED=1 BILLING_QUOTA_GATE_INTEGRATION_DSN=postgres://127.0.0.1:32790/platform_test?sslmode=disable " + gate
	check := func(cmd string, want Class) Entry {
		t.Helper()
		r := Request{Dir: dir, Argv: strings.Fields(cmd)}
		class, reason := classify(r)
		if class != want {
			t.Fatalf("%s: %s %s, want %s", cmd, class, reason, want)
		}
		return Entry{Request: r, Class: class, ClassificationReason: reason}
	}
	pg := check("env TEST_RUN_BASE_SERIAL=1 "+sql+" --base "+strings.Repeat("a", 40), Light)
	db := check(integration, Light)
	unit := check(gate, Light)
	full := check(sql+" --full", Heavy)
	for _, bad := range []string{sql + " --base HEAD", sql + " ../other.sql", sql + " --background", sql + strings.Repeat(" apps/caselaw-platform-api-db-e2e/src/test.sql", 6), strings.Replace(integration, "127.0.0.1", "other", 1), strings.Replace(integration, "disable", "disable&host=other", 1), strings.Replace(gate, "-v", "-tags=e2e", 1), strings.Replace(gate, "billing-quota-gate", "other", 1)} {
		check(bad, Heavy)
	}
	for _, a := range []Entry{pg, db} {
		for _, b := range []Entry{pg, db, full, {Class: Heavy}} {
			if !fixtureConflict(fixtureClaim(a), fixtureClaim(b)) || !fixtureConflict(fixtureClaim(b), fixtureClaim(a)) {
				t.Error("shared fixture overlap")
			}
		}
		if fixtureConflict(fixtureClaim(a), fixtureClaim(unit)) || fixtureConflict(fixtureClaim(unit), fixtureClaim(a)) {
			t.Error("independent requests blocked")
		}
	}
}

func TestCorpusOverlapRequiresIsolatedRunner(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	for _, cmd := range []string{"bash -c other", "env E2E_COMPOSE_PROJECT_NAME=shared make test-db", "make -C ../other test-db", "make test-db custom"} {
		if isolatedCorpus(Request{Dir: dir, Argv: strings.Fields(cmd)}) {
			t.Error(cmd)
		}
	}
	if !isolatedCorpus(Request{Dir: dir, Argv: strings.Fields("env -u HOST_PROJECT_PATH make test-db")}) {
		t.Error("known direct suite")
	}
	pg := Entry{Class: Light, ClassificationReason: platformSQL}
	for _, key := range []string{"E2E_COMPOSE_PROJECT_NAME", "CASELAW_API_DB_E2E_IMAGE_PREFIX"} {
		t.Setenv(key, "shared")
		if !fixtureConflict(fixtureClaim(pg), fixtureClaim(Entry{Class: Heavy, Request: Request{Dir: dir, Argv: strings.Fields("make test-api")}})) {
			t.Error(key)
		}
		t.Setenv(key, "")
	}
	t.Setenv("BILLING_QUOTA_GATE_INTEGRATION_DSN", "fixture")
	if !fixtureConflict(fixtureClaim(pg), fixtureClaim(Entry{Class: Light, Request: Request{Argv: strings.Fields("nx test billing-quota-gate")}})) {
		t.Error("inherited integration fixture")
	}
}

func TestScopeAndResourceExclusions(t *testing.T) {
	repo := func(name string) string {
		dir := t.TempDir()
		projecttest.Git(t, dir, "init", "-b", "main", "--template=")
		projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/"+name+".git")
		return dir
	}
	project, platform, corpus := repo("caselaw-project"), repo("caselaw-platform"), repo("caselaw-corpus")
	for _, tc := range []struct {
		dir, cmd string
		want     Class
	}{
		{project, "env CI=true NO_COLOR=1 PATH=/opt/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin pnpm nx run-many -t test-race,compile,lint,test --output-style=static -p billing-quota-gate --parallel=2", Light},
		{project, "nx run billing-new:lint --verbose", Light},
		{project, "nx run-many --targets compile lint --projects billing-new", Light},
		{project, "nx run-many -t lint -p billing-new --all", Heavy},
		{project, "nx run-many -t lint -p billing-new --parallel=8", Heavy},
		{project, "nx run-many -t lint -p billing-new,billing-quota-gate", Heavy},
		{project, "nx lint caddy", Heavy},
		{project, "nx run caddy:lint", Heavy},
		{project, "nx run-many -t lint -p caddy", Heavy},
		{project, "nx lint app-e2e", Heavy},
		{project, "nx run billing-new:test", Heavy},
		{project, "scripts/ci/bin/test-shell scripts/ci/ci-runtime.bats", Light},
		{project, "scripts/ci/bin/test-shell scripts/ci/../other.bats", Heavy},
		{project, "scripts/ci/bin/test-shell scripts/ci/a.bats scripts/ci/b.bats scripts/ci/c.bats scripts/ci/d.bats", Heavy},
		{platform, "bash scripts/check-service-sources.sh", Light},
		{project, "bash scripts/check-service-sources.sh", Heavy},
		{platform, "bash scripts/service-admission-tests/test.sh", Heavy},
		{corpus, "make check-sql-loops check-migration-order", Light},
		{corpus, "make check-postgrest-ro", Heavy},
		{corpus, "make check-sql-loops test-db", Heavy},
		{corpus, "make check-docker-build", Heavy},
		{corpus, "env PATH=/home/user/workspaces/bin:/usr/bin make check-pacer-hardening-tests", Light},
		{corpus, "bash apps/connect-corpus-image/connect/cmd/pacerfilingtie/test-postgres.sh", Light},
		{corpus, "env SMOKE_JOBS=1 bash clusters/database/base/corpus-search-smoke/test/smoke-scenarios.sh", Light},
		{corpus, "env SMOKE_JOBS=8 bash clusters/database/base/corpus-search-smoke/test/smoke-scenarios.sh", Heavy},
		{project, "env PYTHONPATH=/tmp/amw-stage/sqlfluff pnpm nx run-many -t lint -p caselaw-platform-api-db-e2e caselaw-billing-db --parallel=1", Light},
		{project, "pnpm nx run-many -t lint -p caselaw-billing-db caselaw-platform-api-db-e2e --parallel=2", Heavy},
		{project, "pnpm nx run-many -t lint -p --parallel=1 caselaw-billing-db", Heavy},
		{project, "nx run-many --targets --verbose lint --projects billing-new", Heavy},
		{project, "nx run-many -t lint --projects --output-style=static billing-new", Heavy},
		{project, "pnpm nx run-many -t lint -p caselaw-billing-db caddy --parallel=1", Heavy},
	} {
		if got, why := classify(Request{Dir: tc.dir, Argv: strings.Fields(tc.cmd)}); got != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.cmd, got, why, tc.want)
		}
	}
	if got, _ := classify(Request{Dir: project, Argv: []string{"bash", "-c", "scripts/ci/bin/test-shell scripts/ci/ci-runtime.bats"}}); got != Heavy {
		t.Error("shell wrapper lost fixture guard")
	}
}

func TestNamedPlatformHelper(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	for _, name := range []string{"amw-yiw-45-1-pgtap", "caselaw", "shared", "amw-other", "../amw-pgtap"} {
		args := strings.Fields("env -u HOST_PROJECT_PATH E2E_COMPOSE_PROJECT_NAME=" + name + " tools/dev-helpers/test-run.sh . --files apps/caselaw-platform-api-db-e2e/src/guard.sql")
		class, reason := classify(Request{Dir: dir, Argv: args})
		bound, err := foreground(args, dir)
		if name == "amw-yiw-45-1-pgtap" {
			if err != nil || class != Light || reason != platformSQL || bound[5] != dir || args[5] != "." || bound[3] != args[3] {
				t.Fatal(name, err, reason, bound)
			}
		} else if err == nil || class != Heavy {
			t.Fatal("unsafe project name", name)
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
	if !gateOverlap(strings.Fields(strings.Replace(cmd, "nx run-many", "nx --verbose run-many", 1))) {
		t.Fatal("leading output flag hid shared targets")
	}
	if !gateOverlap(strings.Fields(cmd)) || !gateOverlap([]string{"bash", "-ec", cmd + " --parallel=2"}) || gateOverlap(strings.Fields(cmd+" --parallel=1")) || gateOverlap(strings.Fields(strings.Replace(cmd, ",test-race", "", 1))) {
		t.Fatal("incorrect overlap detection")
	}
}

func TestFocusedFixtureForms(t *testing.T) {
	sql := []string{"env", "E2E_COMPOSE_PROJECT_NAME=amw-stage-schema", "PGTAP_TEST_PATHS=/tests/a.sql /tests/b.sql", "pnpm", "nx", "run", "caselaw-platform-api-db-e2e:test-current-schema", "--skip-nx-cache"}
	bypass := append([]string{"env", "E2E_ALLOW_HOST_PATH_MISMATCH=1"}, sql[1:]...)
	if filteredSchema(Request{Dir: "/wt", Argv: bypass}) || !filteredSchema(Request{Dir: "/wt", Argv: append([]string{"env", "HOST_PROJECT_PATH=/wt"}, bypass[1:]...)}) {
		t.Fatal("host path must match the worktree")
	}
	if !filteredSchema(Request{Argv: sql}) {
		t.Fatal("filtered schema blocked")
	}
	for _, bad := range []string{"PGTAP_TEST_PATHS=", "PGTAP_TEST_PATHS=/tests/*.sql", "PGTAP_TEST_PATHS=/tests/../all.sql", "PGTAP_TEST_PATHS=" + strings.Repeat("/tests/a.sql ", 7), "OTHER=x"} {
		a := slices.Clone(sql)
		a[2] = bad
		if filteredSchema(Request{Argv: a}) {
			t.Error(bad)
		}
	}
	if filteredSchema(Request{Argv: sql[3:]}) || filteredSchema(Request{Argv: append(sql, "--all")}) {
		t.Error("unbounded schema")
	}
	fixture := `set -eo pipefail
endpoint=$(< /tmp/fixture/endpoint)
[[ "$endpoint" =~ ^127\.0\.0\.1:[0-9]+$ ]]
export BILLING_QUOTA_GATE_INTEGRATION_DSN="postgres://private@$endpoint/platform_test?sslmode=disable"
cd apps/billing-quota-gate
env GOTOOLCHAIN=local CGO_ENABLED=0 go test -mod=vendor -timeout=60s -count=1 -v ./...`
	for _, suffix := range []string{"", " | tee /tmp/fixture/go.log"} {
		a := []string{"bash", "-c", fixture + suffix}
		if projectScope(Request{Argv: a}) != gateIntegration || commandSignature(a) != "go billing-quota-gate integration" {
			t.Fatal("expected redacted fixture")
		}
	}
	for _, bad := range []string{fixture + " && make test-db", fixture + " | tee $(other)", strings.Replace(fixture, "private", "$(other)", 1), strings.Replace(fixture, "$endpoint", "$remote", 1), strings.Replace(fixture, "/tmp/fixture", "/tmp/..", 1)} {
		if gateLauncher([]string{"bash", "-c", bad}) {
			t.Fatal("opaque wrapper admitted")
		}
	}
}

func TestManagePlansScope(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "git@gitlab.com:caselaw-group/caselaw-manage.git")
	base := "pnpm --filter @caselaw-manage/web test src/app/plans "
	cmd := strings.Fields(base + "--maxWorkers=2 --testTimeout=30000 --reporter=dot")
	if class, _ := classify(Request{Dir: dir, Argv: cmd}); class != Light || commandSignature(cmd) == "other" {
		t.Fatal("missing focused Plans scope")
	}
	if class, _ := classify(Request{Dir: t.TempDir(), Argv: cmd}); class != Heavy {
		t.Fatal("unverified checkout")
	}
	for _, extra := range []string{"", "--maxWorkers=8", "--maxWorkers=1 --watch", "--maxWorkers=1 src/app", "--maxWorkers=1 --maxWorkers=2"} {
		if class, _ := classify(Request{Dir: dir, Argv: strings.Fields(base + extra)}); class != Heavy {
			t.Error(extra)
		}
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

func TestDirectCorpusRunnerOverlap(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	for _, key := range []string{"COMPOSE_FILE", "E2E_COMPOSE_PROJECT_NAME", "CASELAW_API_DB_E2E_IMAGE_PREFIX"} {
		t.Setenv(key, "")
	}
	const runner = "env -u HOST_PROJECT_PATH -C apps/caselaw-corpus-api-db-e2e bash ../../scripts/local/e2e-compose-test.sh --up api-db --run pacerprep"
	pg := fixtureClaim(Entry{Class: Light, ClassificationReason: platformSQL})
	check := func(root, cmd string, overlap bool) {
		t.Helper()
		r := Request{Dir: root, Argv: strings.Fields(cmd)}
		class, reason := classify(r)
		claim := fixtureClaim(Entry{Class: class, ClassificationReason: reason, Request: r})
		if class != Heavy || fixtureConflict(pg, claim) == overlap || fixtureConflict(claim, pg) == overlap {
			t.Fatalf("%s class=%v claim=%c want overlap=%v", cmd, class, claim, overlap)
		}
	}
	check(dir, runner, true)
	check(dir, runner+" --run pacerexec", true)
	check(t.TempDir(), runner, false)
	for _, bad := range []string{
		strings.Replace(runner, "bash ", "COMPOSE_FILE=custom.yml bash ", 1),
		strings.Replace(runner, "bash ", "E2E_COMPOSE_PROJECT_NAME=shared bash ", 1),
		strings.Replace(runner, "api-db-e2e", "other", 1),
		strings.Replace(runner, "e2e-compose-test.sh", "other.sh", 1),
		runner + " --run unknown", runner + " --run",
	} {
		check(dir, bad, false)
	}
	t.Setenv("COMPOSE_FILE", "other.yml")
	check(dir, runner, false)
}
