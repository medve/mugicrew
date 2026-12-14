package testqueue

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestToolPreflightUsesOnlyKnownChecks(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, key := range []string{"MAKEFLAGS", "GNUMAKEFLAGS", "MAKEFILES", "PYTHONHOME", "PYTHONPATH"} {
		t.Setenv(key, "")
	}
	for name, script := range map[string]string{
		"sqlfluff": `test "$*" = --version && echo "ModuleNotFoundError: No module named 'sqlfluff'" >&2; exit 1`,
		"python3":  `test "$*" = '-P -m jsonschema --version' && echo 'python3: No module named jsonschema' >&2; exit 1`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	corpus := t.TempDir()
	project := t.TempDir()
	for name, dir := range map[string]string{"caselaw-corpus": corpus, "caselaw-project": project} {
		projecttest.Git(t, dir, "init", "-b", "effort/fixture", "--template=")
		projecttest.Git(t, dir, "remote", "add", "origin", "git@gitlab.com:caselaw-group/"+name+".git")
	}
	const script = "libs/source-adapter-contracts/tools/validate-contracts.py"
	projecttest.WriteFile(t, filepath.Join(corpus, "Makefile"), ".PHONY: check check-adapters\ncheck: check-adapters\n\ncheck-adapters:\n\tpython3 "+script+"\n")
	projecttest.WriteFile(t, filepath.Join(corpus, script), "import json\nfrom jsonschema import Draft202012Validator, FormatChecker\n")
	projecttest.WriteFile(t, filepath.Join(project, "scripts", "sqlfluff-lint-migrations.sh"), `mutable_globs=('R__*.sql')
exec sqlfluff lint "${targets[@]}"
`)
	db := filepath.Join(project, "apps", "caselaw-billing-db")
	projecttest.WriteFile(t, filepath.Join(db, "project.json"), `{"targets":{"lint":{"executor":"nx:run-commands","options":{"command":"bash scripts/sqlfluff-lint-migrations.sh {projectRoot}/src","forwardAllArgs":false}}}}`)
	projecttest.WriteFile(t, filepath.Join(db, "src", "R__mutable.sql"), "select 1\n")
	verify := func(string) error { return nil }
	for _, tc := range []struct {
		root string
		argv []string
		want string
	}{
		{corpus, []string{"make", "-j4", "check", "build-go", "build-sql"}, "jsonschema"},
		{corpus, []string{"make", "check-adapters"}, "jsonschema"},
		{corpus, []string{"make", "--dry-run", "check"}, ""},
		{corpus, []string{"make", "check-search"}, ""},
		{corpus, []string{"bash", "-ec", "make check"}, ""},
		{project, []string{"pnpm", "nx", "run-many", "-t", "lint", "-p", "caselaw-billing-db", "caselaw-platform-api-db-e2e", "--parallel=1"}, ""},
		{project, []string{"pnpm", "nx", "run-many", "-t", "lint", "-p", "caselaw-billing-db", "caselaw-platform-api-db-e2e", "--parallel=1", "--skip-nx-cache"}, "sqlfluff"},
		{project, []string{"pnpm", "nx", "run", "caselaw-billing-db:lint", "--help"}, ""},
		{project, []string{"pnpm", "nx", "run", "caselaw-billing-db:test"}, ""},
	} {
		r := Request{Root: tc.root, Dir: tc.root, Argv: tc.argv, Runtime: "fixture-runtime"}
		rejected := ToolPreflight(r, verify)
		if tc.want == "" && rejected.Cause != "" || tc.want != "" && (rejected.Cause != "missing_dependency" || !strings.Contains(rejected.Message, tc.want)) {
			t.Errorf("ToolPreflight(%v) = %+v; want %q", tc.argv, rejected, tc.want)
		}
	}
	r := Request{Root: corpus, Dir: corpus, Argv: []string{"make", "check"}, Runtime: "fixture-runtime"}
	if got := ToolPreflight(r, func(string) error { return errors.New("unapproved") }); got.Cause != "" {
		t.Fatalf("ran prerequisite probe outside approved runtime: %+v", got)
	}
	projecttest.WriteFile(t, filepath.Join(corpus, filepath.Dir(script), "jsonschema.py"), "# local module\n")
	if got := ToolPreflight(r, verify); got.Cause != "" {
		t.Fatalf("rejected possible local dependency: %+v", got)
	}
	if err := os.Remove(filepath.Join(db, "src", "R__mutable.sql")); err != nil {
		t.Fatal(err)
	}
	r.Root, r.Dir, r.Argv = project, project, []string{"pnpm", "nx", "run", "caselaw-billing-db:lint", "--skip-nx-cache"}
	if got := ToolPreflight(r, verify); got.Cause != "" {
		t.Fatalf("rejected lint without a known applicable migration: %+v", got)
	}
}

func TestToolPreflightReceiptIsAvailableWithoutSlot(t *testing.T) {
	dir := t.TempDir()
	q := AtCommon(dir)
	r := Request{Owner: "stage", Root: dir, Dir: dir, Head: strings.Repeat("a", 40), Runtime: "fixture-runtime", Attempt: 1, Argv: []string{"make", "check"}}
	rejected := missingTool(r.Runtime, "jsonschema unavailable")
	id, err := q.SubmitRejected(r, rejected)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := q.Latest(r.Owner)
	if err != nil || latest.ID != id || latest.Status != Done || latest.Result.Exit != -1 || !strings.Contains(latest.Result.Error, "No test ran. jsonschema unavailable") {
		t.Fatalf("preflight receipt = %+v, %v", latest, err)
	}
	if again, err := q.Submit(r); err != nil || id != again {
		t.Fatalf("repeated preflight submission = %s, %v", again, err)
	}
	if _, err := os.Stat(q.path(id, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected worker marker: %v", err)
	}
}
