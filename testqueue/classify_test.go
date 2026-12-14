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
		{"shell command string", project, []string{"bash", "-c", "pnpm nx test billing-quota-gate"}, Heavy},
		{"parallel targets", project, []string{"pnpm", "nx", "run-many", "-t", "compile,lint,test", "-p", "billing-quota-gate", "--parallel=2"}, Heavy},
		{"missing serial setting", project, []string{"pnpm", "nx", "run-many", "-t", "compile,lint,test", "-p", "billing-quota-gate"}, Heavy},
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
		Argv: []string{"env", "NX_DAEMON=false", "./node_modules/.bin/nx", "test", "billing-quota-gate", "--skip-nx-cache"}}
	q := Queue{Dir: t.TempDir()}
	id, err := q.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved Entry
	if err := readJSON(q.path(id, "request.json"), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ClassificationReason != "project_nx" || saved.CommandSignature != "nx test billing-quota-gate --skip-nx-cache" {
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
		{[]string{"bash", "-ec", "echo private"}, "shell", "default"},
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
