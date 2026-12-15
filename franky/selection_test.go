package franky

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"path/filepath"
	"reflect"
	"strings"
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
	add("apps/connect-corpus-image/connect/pacerprep/testdata/fixture.html")
	check("job", mixedConnectAdvice)
	head, err := git.Repo(dir).Head("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"@affected", "corpus-connect"} {
		if argv, err := plannedCommand(git.Repo(dir), method, head); argv != nil || err == nil || !strings.Contains(err.Error(), mixedConnectAdvice) {
			t.Fatal(method, argv, err)
		}
	}
	add("apps/caselaw-corpus-api-db/src/V1.sql")
	add("apps/connect-corpus-image/connect/pacerprep/check.go")
	check("job", "pgtap_scope/scope.py")
	run("remote", "set-url", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	check("job", "test-run.sh . --dry-run --files apps/caselaw-corpus-api-db/src/V1.sql")
	add("file;unexpected")
	check("job", "")
}

func TestRepairUsesEntireRecordedCut(t *testing.T) {
	dir := t.TempDir()
	repo := git.Repo(dir)
	run := func(args ...string) { projecttest.Git(t, dir, args...) }
	add := func(p string) {
		projecttest.WriteFile(t, filepath.Join(dir, p), "fixture\n")
		projecttest.Commit(t, dir)
	}
	run("init", "-b", "main", "--template=")
	add("README")
	old, _ := repo.Head("HEAD^{tree}")
	add("db/migration.sql")
	cut, _ := repo.Head("HEAD")
	tree, _ := repo.Head("HEAD^{tree}")
	run("branch", "checkpoint/ws")
	run("checkout", "-b", "effort/ws.2")
	b := bd.Bead{ID: "ws.2", Parent: "ws", Kind: contract.KindCritique}
	kids := []bd.Bead{{ID: "ws.1", Parent: "ws", Status: "closed", Kind: contract.KindBuild, Labels: []string{bd.CorpusTree + tree}}, {ID: "ws.3", Parent: "ws", Status: "open", Kind: contract.KindCritique}}
	check := func(want string) {
		t.Helper()
		head, _ := repo.Head("HEAD")
		if got := repairCut(repo, b, kids, head); got != want {
			t.Fatalf("cut %q want %q", got, want)
		}
	}
	const src = "apps/connect-corpus-image/connect/"
	add(src + "a.go")
	check("")
	run("update-ref", git.CutRef(b.ID), cut)
	add(src + "b.go")
	check(cut)
	kids[1].Status = "closed"
	check("")
	kids[1].Status = "open"
	kids[0].Labels = []string{bd.CorpusTree + old}
	check("")
	kids[0].Labels = []string{bd.CorpusTree + tree}
	add("db/another.sql")
	add(src + "c.go")
	check("")
	run("update-ref", git.CutRef(b.ID), "HEAD~1")
	check("")
}

func TestCombinedOwnerAndFocusedEvidence(t *testing.T) {
	prompt := implementPrompt(promptArgs{Combined: true, BeadID: "repair"})
	if strings.Contains(prompt, "bd close repair") || !strings.Contains(prompt, "Never close this Critique yourself") {
		t.Fatal("combined verifier could self-close")
	}
	result := buildResult{Head: "current", Checks: []buildCheck{{Name: "connect", Status: "passed"}, {Name: "integration", Status: "passed"}}}
	ok := &contract.LocalTestReceipt{Head: "current"}
	if !focusedPassed(result, ok) || focusedPassed(result, nil) || focusedPassed(result, &contract.LocalTestReceipt{Head: "current", Exit: 1}) || focusedPassed(result, &contract.LocalTestReceipt{Head: "old"}) {
		t.Fatal("unexpected receipt acceptance")
	}
	result.Checks[1].Status = "not-applicable"
	if focusedPassed(result, ok) {
		t.Fatal("missing integration evidence")
	}
}
