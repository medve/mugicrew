package franky

import (
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestVerificationSelection(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) { projecttest.Git(t, dir, args...) }
	add := func(name string) {
		projecttest.WriteFile(t, filepath.Join(dir, name), "fixture\n")
		projecttest.Commit(t, dir)
	}
	run("init", "-b", "main", "--template=")
	run("remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	add("README.md")
	run("checkout", "-b", "effort/job")
	check := func(id, want string) {
		t.Helper()
		got := selectionFor(git.Repo(dir), id)
		if (want == "" && got != "") || !strings.Contains(got, want) {
			t.Fatalf("want %q, got %q", want, got)
		}
	}
	check("job", "")
	add("apps/connect-corpus-image/connect/pacerprep/probe_test.go")
	check("job", "test-corpus-go.sh connect")
	check("other", "")
	add("apps/caselaw-corpus-api-db/src/V1.sql")
	add("apps/connect-corpus-image/connect/pacerprep/check.go")
	check("job", "pgtap_scope/scope.py")
	run("remote", "set-url", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	check("job", "test-run.sh . --dry-run --files apps/caselaw-corpus-api-db/src/V1.sql")
	add("file;unexpected")
	check("job", "")
}
