package testqueue

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestDeliveryWorkerStack(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.WriteFile(t, filepath.Join(dir, DeliveryWorker), `set -eu
[[ $HOST_PROJECT_PATH == "$PWD" && $CASELAW_API_DB_E2E_IMAGE_PREFIX == worker-* ]]
[[ -z ${PACER_SENDER_LANE-}${BILLING_FIXTURE_ROOT-}${BILLING_TEST_GO_IMAGE-}${BILLING_TEST_REPORT_IMAGE-} ]]
if [[ $MODE == empty ]]; then exit 0; fi
echo '--- PASS: TestPGStoreIntegration (1s)'
echo '--- PASS: TestPlatformRollupSendGuard (1s)'
if [[ $MODE == skip ]]; then echo '    --- SKIP: TestPGStoreIntegration/Feature (0s)'; fi
if [[ $MODE == pass ]]; then echo '    --- PASS: TestPGStoreIntegration/PacerSnapshotSenderBytes (1s)'; fi`)
	projecttest.Commit(t, dir)
	for _, key := range []string{"HOST_PROJECT_PATH", "BILLING_FIXTURE_ROOT", "BILLING_TEST_GO_IMAGE", "BILLING_TEST_REPORT_IMAGE", "PACER_SENDER_LANE"} {
		t.Setenv(key, "other")
	}
	for _, scope := range []string{"integration", "pacer"} {
		argv := []string{"bash", "-ec", WorkerStack, "worker", DeliveryWorker, scope}
		e := Entry{Request: Request{Argv: argv}}
		e.classify()
		if e.Class != Heavy || fixtureClaim(e) != independent {
			t.Fatal("private worker stack must use heavy capacity")
		}
		for _, mode := range []string{"pass", "skip", "empty", "missing-sender"} {
			t.Setenv("MODE", mode)
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = dir
			want := mode == "pass" || mode == "missing-sender" && scope == "integration"
			if out, err := cmd.CombinedOutput(); (err == nil) != want {
				t.Fatal(scope, mode, err, string(out))
			}
		}
	}
}

func TestQueuedStacks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	write := func(path, body string) {
		projecttest.WriteFile(t, filepath.Join(dir, path), "#!/bin/bash\nset -eu\n"+body+"\n")
	}
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	write(BrowseSeed, "probe-only")
	write("apps/caselaw-corpus-api-e2e/search-local.sh", `
echo "$1 $COMPOSE_PROJECT_NAME" >> "$TRACE"
echo "private-output" >&2
if [[ "$1" == up ]]; then
  test -n "$(find "$HOST_PROJECT_PATH" -name bootstrap.sql -perm -004)"
  echo "==> Seeding private-output"
  grep -qx "$EXPECTED" "$(dirname "$0")/seed.sql"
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
	t.Setenv("EXPECTED", "probe-only")
	t.Setenv("PATH", filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	for _, runner := range []string{PacerPair, PacerUpgrade, dir} {
		script := PacerStack
		if runner == dir {
			script = BrowseStack
		}
		argv := []string{"bash", "-ec", script, "run", runner, "HEAD"}
		e := Entry{Request: Request{Argv: argv}}
		e.classify()
		if e.Class != Heavy || fixtureClaim(e) != independent {
			t.Fatal("private stack must use heavy capacity only")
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
				if mode == "fail" && !strings.Contains(string(out), "phase: seed") {
					t.Fatal(string(out))
				}
				data, _ := os.ReadFile(trace)
				steps := strings.Fields(string(data))
				if len(steps) != 4 || steps[0] != "up" || steps[2] != "down" || steps[1] != steps[3] || !strings.HasPrefix(steps[1], "browse-") {
					t.Fatal(string(data))
				}
			}
		}
	}
	t.Setenv("MODE", "pass")
	t.Setenv("EXPECTED", "upstream")
	write("apps/caselaw-corpus-api-e2e/seed.sql", "upstream")
	projecttest.Commit(t, dir)
	cmd := exec.Command("bash", "-ec", BrowseStack, "browse", dir, "HEAD")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal("upstream seed was not preserved", err, string(out))
	}
	seed := filepath.Join(dir, "apps/caselaw-corpus-api-e2e/seed.sql")
	if err := os.Rename(seed, seed+".orig"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("seed.sql.orig", seed); err != nil {
		t.Fatal(err)
	}
	projecttest.Commit(t, dir)
	cmd = exec.Command("bash", "-ec", BrowseStack, "browse", dir, "HEAD")
	cmd.Dir = dir
	if cmd.Run() == nil {
		t.Fatal("accepted a linked seed")
	}
}
