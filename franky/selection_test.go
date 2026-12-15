package franky

import (
	"path/filepath"
	"reflect"
	"testing"

	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestPlannedPaths(t *testing.T) {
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
	run("init", "-b", "main", "--template=")
	add("README.md", "initial")
	base := head()
	run("mv", "README.md", "renamed.md")
	add("src/feature.ts", "change")
	files, live, err := plannedPaths(repo, base, head())
	if err != nil || len(files) != 3 || !reflect.DeepEqual(live, []string{"renamed.md", "src/feature.ts"}) {
		t.Fatal(files, live, err)
	}
	add(" file.ts", "invalid")
	if _, _, err := plannedPaths(repo, base, head()); err == nil {
		t.Fatal("unsafe path")
	}
	run("checkout", "-b", "deletion", base)
	run("rm", "README.md")
	projecttest.Commit(t, dir)
	if _, _, err := plannedPaths(repo, base, head()); err == nil {
		t.Fatal("deletion-only diff")
	}
}
