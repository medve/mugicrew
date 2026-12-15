package testqueue

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestFixtureCleanup(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	root := filepath.Join(tmp, "mugicrew-wt-42", "wt")
	r := Request{Owner: "amw-abc.1", Root: root, Dir: filepath.Join(root, "caselaw-corpus"), Argv: []string{"make", "test-db"}, Head: strings.Repeat("b", 40), Runtime: "test", Attempt: 1}
	e := Entry{Request: r, Class: Heavy, ID: r.id()}
	q := Queue{Dir: t.TempDir()}
	dir := filepath.Join(q.Dir, e.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "request.json"), e); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"started", "run.lock"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	id := strings.Repeat("f", 64)
	app := filepath.Join(e.Dir, "apps/caselaw-corpus-api-db-e2e")
	project := fixtureProjects(e)[app]
	if project == "" {
		t.Fatal("no project")
	}
	old := corpusLockDir
	corpusLockDir = tmp
	t.Cleanup(func() { corpusLockDir = old })
	lockPath := filepath.Join(tmp, fmt.Sprintf("project-%x", sha256.Sum256([]byte(project))))
	if err := os.WriteFile(lockPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	owned := id + "\n"
	foreign := ""
	var stops int
	var fail bool
	listings := foreign
	call := func(ctx context.Context, args ...string) ([]byte, error) {
		if fail {
			return nil, errors.New("unavailable")
		}
		if args[0] == "ps" {
			if !slices.Contains(args, "label=com.docker.compose.project="+project) {
				return nil, nil
			}
			if !slices.Contains(args, "label=com.docker.compose.project.working_dir="+app) {
				t.Fatal(args)
			}
			return []byte(listings), nil
		}
		if !slices.Equal(args, []string{"stop", "--timeout", "8", id}) {
			t.Fatal(args)
		}
		stops++
		return nil, nil
	}
	marker := filepath.Join(dir, fixtureMarker)
	finish := armFixtures(e, dir, call)
	listings += owned
	finish()
	if stops != 1 {
		t.Fatal(stops)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("marker not cleared")
	}
	armFixtures(e, dir, call)()
	fail = true
	armFixtures(e, dir, call)()
	if stops != 1 {
		t.Fatal("preexisting or unavailable", stops)
	}
	fail = false
	listings = foreign
	finish = armFixtures(e, dir, call)
	fail = true
	finish()
	fail = false
	listings += owned
	closed := func(string) bool { return true }
	q.recoverFixtures(func(string) bool { return false }, call)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	q.recoverFixtures(closed, call)
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(filepath.Join(dir, "run.lock"), syscall.LOCK_EX, false)
	if err != nil {
		t.Fatal(err)
	}
	q.recoverFixtures(closed, call)
	lock.Close()
	sibling, err := acquire(lockPath, syscall.LOCK_EX, false)
	if err != nil {
		t.Fatal(err)
	}
	q.recoverFixtures(closed, call)
	sibling.Close()
	if stops != 1 {
		t.Fatal("open owner, retained tree or lock", stops)
	}
	q.recoverFixtures(closed, call)
	q.recoverFixtures(closed, call)
	if stops != 2 {
		t.Fatal("recovery must stop exactly once", stops)
	}
}

func TestFixtureProjectBoundaries(t *testing.T) {
	root := filepath.Join(os.TempDir(), "mugicrew-wt-123", "wt")
	e := Entry{Request: Request{Owner: "amw-yiw.45.1", Root: root, Dir: filepath.Join(root, "caselaw-project"), Argv: strings.Fields("env -u HOST_PROJECT_PATH E2E_COMPOSE_PROJECT_NAME=amw-yiw-45-1-pgtap tools/dev-helpers/test-run.sh . --files a.sql")}}
	if len(fixtureProjects(e)) != 1 {
		t.Fatal("expected owner-scoped pgtap")
	}
	e.Argv[3] = "E2E_COMPOSE_PROJECT_NAME=amw-another-pgtap"
	if len(fixtureProjects(e)) != 0 {
		t.Fatal("another owner")
	}
	e.Dir = filepath.Join(os.TempDir(), "caselaw-corpus")
	if len(fixtureProjects(e)) != 0 {
		t.Fatal("ordinary checkout")
	}
}

func TestServiceExits(t *testing.T) {
	const before = "pgtap 0\nhistorylock 0\npacerexec 0\nreviewcopy 0\n"
	got := serviceExits(before + "pacerprep 2\n")
	if got == nil || strings.Join(got.Completed, " ") != "pgtap historylock pacerexec reviewcopy" || strings.Join(got.Remaining, " ") != "pacerprep prodshape" {
		t.Fatal(got)
	}
	for _, invalid := range []string{"", "pacerprep 2", before, before + "pacerprep 0\nprodshape 0", before + "pacerprep 2\nprodshape 0", before + "unknown 1", "pgtap 0\npgtap 1", before + "pacerprep invalid"} {
		if v := serviceExits(invalid); v != nil {
			t.Fatal(invalid, v)
		}
	}
}
