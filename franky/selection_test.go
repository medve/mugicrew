package franky

import (
	"path/filepath"
	"reflect"
	"testing"

	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestPlannedCommand(t *testing.T) {
	dir := t.TempDir()
	repo := git.Repo(dir)
	run := func(args ...string) { projecttest.Git(t, dir, args...) }
	head := func() string {
		t.Helper()
		sha, err := repo.Head("HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	add := func(name, content string) {
		projecttest.WriteFile(t, filepath.Join(dir, name), content)
		projecttest.Commit(t, dir)
	}
	check := func(method, revision string, want []string) {
		t.Helper()
		got, err := plannedCommand(repo, method, revision)
		if want == nil {
			if err == nil || len(got) != 0 {
				t.Fatalf("%s produced %q without refusing it", method, got)
			}
			return
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s produced %q, %v, want %q", method, got, err, want)
		}
	}

	run("init", "-b", "main", "--template=")
	run("remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	add("README.md", "fixture\n")
	base := head()
	run("checkout", "-b", "effort/job")
	check("project-files", base, nil)
	add("src/feature.ts", "fixture\n")
	stale := head()
	add("src/feature.spec.ts", "fixture\n")
	paths := []string{"tools/dev-helpers/test-run.sh", ".", "--files", "src/feature.spec.ts", "src/feature.ts"}
	check("project-files", head(), paths)
	check("@affected", head(), paths)
	check("project-regression", head(), append(paths, "--base", base))
	check("project-files", stale, nil)
	check("project-files", "HEAD", nil)
	check("corpus-connect", head(), nil)
	check("make test", head(), nil)
	run("mv", "README.md", "renamed.md")
	projecttest.Commit(t, dir)
	check("project-files", head(), []string{"tools/dev-helpers/test-run.sh", ".", "--files", "renamed.md", "src/feature.spec.ts", "src/feature.ts"})
	add(" file.ts", "fixture\n")
	check("project-files", head(), nil)

	run("checkout", "main")
	run("checkout", "-b", "effort/deletion")
	run("rm", "README.md")
	projecttest.Commit(t, dir)
	check("project-files", head(), nil)

	run("checkout", "main")
	run("remote", "set-url", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	run("checkout", "-b", "effort/corpus")
	add("apps/connect-corpus-image/connect/pacerprep/probe_test.go", "fixture\n")
	check("corpus-connect", head(), []string{"bash", "scripts/test-corpus-go.sh", "connect"})
	check("@affected", head(), []string{"bash", "scripts/test-corpus-go.sh", "connect"})
	check("corpus-db", head(), nil)
	add("apps/caselaw-corpus-api-db/src/V1.sql", "fixture\n")
	check("@affected", head(), nil)
	check("corpus-connect", head(), nil)
	check("corpus-db", head(), nil)
	add("Makefile", "test-db:\n\t@echo fixture\n")
	check("corpus-db", head(), []string{"make", "test-db"})
	run("remote", "set-url", "origin", "https://example.com/caselaw-group/caselaw-corpus.git")
	check("corpus-db", head(), nil)
}
