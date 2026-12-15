package testqueue

import (
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/internal/projecttest"
)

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
		if !slices.Equal(FailedFiles(a, "/tmp/work", log), strings.Fields(strings.ReplaceAll(cmd, src+"a.sql ", ""))) {
			t.Fatal(cmd)
		}
	}
	for _, args := range []string{base + " " + files + " " + base, "--base ../foo " + files, base + " " + files + " --full", "--base --files x", "--base  " + files} {
		if start, _, _ := projectFiles(strings.Fields(helper+args), "."); start != 0 {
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
