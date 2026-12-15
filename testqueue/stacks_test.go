package testqueue

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestQueuedStacks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	write := func(path, body string) {
		projecttest.WriteFile(t, filepath.Join(dir, path), "#!/bin/bash\nset -eu\n"+body+"\n")
	}
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	write("apps/caselaw-corpus-api-e2e/search-local.sh", `
echo "$1 $COMPOSE_PROJECT_NAME" >> "$TRACE"
echo "private-output" >&2
if [[ "$1" == up ]]; then
  test -n "$(find "$HOST_PROJECT_PATH" -name bootstrap.sql -perm -004)"
  if [[ $MODE == fail ]]; then exit 1; fi
fi`)
	write("apps/bootstrap.sql", "")
	write("bin/docker", `
case "$*" in
  inspect*) echo exited:0 ;;
  *"ps -aq api-db") echo migration ;;
  *"port corpus-api 3000") echo 127.0.0.1:34909 ;;
  *"ps -q postgres") echo disposable ;;
  *) exit 1 ;;
esac`)
	if err := os.Chmod(filepath.Join(dir, "bin/docker"), 0755); err != nil {
		t.Fatal(err)
	}
	write(BrowseProbe, `
test "$BROWSE_PROBE_API" = http://127.0.0.1:34909
test "$BROWSE_PROBE_POSTGRES_CONTAINER" = disposable
test -n "$BROWSE_PROBE_JWT_SECRET"
if [[ $MODE == skip ]]; then echo '--- SKIP: TestBrowseForwardingProbe'; exit 0; fi
echo "probe rows=1 ok"
echo "--- PASS: TestBrowseForwardingProbe (1s)"`)
	write(PacerPair, `
test "$1 $2 $3" = "--baseline HEAD --out"
echo paired_http=ok > "$4/receipt.txt"
echo "regression_baseline=exit_0 revision=HEAD" >> "$4/receipt.txt"
if [[ $MODE != skip ]]; then echo "regression_candidate=exit_0 revision=$(git rev-parse HEAD)" >> "$4/receipt.txt";fi`)
	write(PacerUpgrade, `
echo "baseline_sha=$2 candidate_sha=$(git rev-parse HEAD)" > "$4/receipt.txt"
if [[ $MODE != skip ]]; then echo "upgrade_in_place=ok post_checks=2 old_client=ok" >> "$4/receipt.txt";fi`)
	projecttest.Commit(t, dir)
	t.Setenv("PATH", filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	for _, runner := range []string{PacerPair, PacerUpgrade, dir} {
		script := PacerStack
		if runner == dir {
			script = BrowseStack
		}
		argv := []string{"bash", "-ec", script, "run", runner, "HEAD"}
		e := Entry{Request: Request{Argv: argv}}
		e.classify()
		if e.Class != Heavy || !fixtureConflict(fixtureClaim(e), sharedFixture) {
			t.Fatal("missing stack reservation")
		}
		for _, mode := range []string{"pass", "skip", "fail"} {
			if mode == "fail" && runner != dir {
				continue
			}
			trace := filepath.Join(t.TempDir(), "trace")
			t.Setenv("TRACE", trace)
			t.Setenv("MODE", mode)
			args := append([]string{"-c", `umask 077; exec "$@"`, "private-worker"}, argv...)
			cmd := exec.Command("bash", args...)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if (err == nil) != (mode == "pass") || strings.Contains(string(out), "private-output") {
				t.Fatal(mode, runner, err, string(out))
			}
			if runner == dir {
				data, _ := os.ReadFile(trace)
				steps := strings.Fields(string(data))
				if len(steps) != 4 || steps[0] != "up" || steps[2] != "down" || steps[1] != steps[3] || !strings.HasPrefix(steps[1], "browse-") {
					t.Fatal(string(data))
				}
			}
		}
	}
}
