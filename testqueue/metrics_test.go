package testqueue

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSuiteLabel(t *testing.T) {
	for _, test := range []struct {
		argv []string
		want string
	}{
		{nil, "other"},
		{[]string{"env", "SECRET=hidden", "-u", "PATH", "pnpm", "nx", "run", "scripts:test-all", "--secret=hidden"}, "nx scripts:test-all"},
		{[]string{"nx", "test", "billing-quota-gate"}, "nx billing-quota-gate:test"},
		{[]string{"pnpm", "nx", "run-many", "-t", "test", "lint", "-p", "billing-quota-gate"}, "nx run-many billing-quota-gate"},
		{[]string{"nx", "test", "--secret=hidden"}, "nx"},
		{[]string{"env", "PATH=/private", "make", "-j", "2", "test-db"}, "make test-db"},
		{[]string{"bash", "-c", "cd /private\nbash \"$alias_dir/platform/scripts/validate.sh\""}, "scripts/validate.sh"},
		{[]string{"bash", "-c", "echo scripts/validate.sh"}, "shell"},
		{[]string{"bash", "-c", "cd /tmp && bash scripts/validate.sh"}, "scripts/validate.sh"},
		{[]string{"bash", "/tmp/path/scripts/validate.sh"}, "scripts/validate.sh"},
		{[]string{"/private/unknown-command", "secret"}, "other"},
	} {
		if got := SuiteLabel(test.argv); got != test.want {
			t.Errorf("%q got %q want %q", test.argv, got, test.want)
		}
	}
}

func metricLog(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "output.log")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSummaryCounts(t *testing.T) {
	const jest = "Tests:  1 failed, 2 skipped, 7 passed, 10 total\n"
	for _, line := range []string{jest, "     Tests   1 failed | 7 passed | 2 skipped (10)\n"} {
		if got, ok := ReadCounts(metricLog(t, line)); !ok || got != (Counts{7, 1, 2}) {
			t.Errorf("%q: %+v %v", line, got, ok)
		}
	}
	for _, line := range []string{jest + jest, jest + "Tests: 2 todo, 2 total", "1..2\nResult: PASS", "Tests: 3 passed, 5 total", jest + strings.Repeat("\n", maxLog)} {
		if _, ok := ReadCounts(metricLog(t, line)); ok {
			t.Error("accepted ambiguous or oversized log")
		}
	}
}

func TestPlatformSummary(t *testing.T) {
	const summary = "slowest contract scripts (seconds):\n  3690 scripts/test-ci-spot-runners.sh\n  2893 scripts/test-model-serving.sh\n"
	path := metricLog(t, summary)
	if name, secs, ok := SlowestScript(path); !ok || name != "scripts/test-ci-spot-runners.sh" || secs != 3690 {
		t.Errorf("got %q %d %v", name, secs, ok)
	}
	if _, _, ok := SlowestScript(metricLog(t, summary+summary)); ok {
		t.Fatal("accepted duplicate summaries")
	}
}

func TestRunMetrics(t *testing.T) {
	var m runMetrics
	cmd := exec.Command("sh", "-c", "sleep 0.02; exit 7")
	if err := m.run(cmd); err == nil || cmd.ProcessState.ExitCode() != 7 || m.wall <= 0 {
		t.Fatalf("run %+v err=%v", m, err)
	}
	if m.cpu != cmd.ProcessState.UserTime()+cmd.ProcessState.SystemTime() {
		t.Fatal("CPU accounting changed")
	}
	var missing runMetrics
	if err := missing.run(exec.Command(filepath.Join(t.TempDir(), "missing"))); err == nil || missing.attrs(nil, "") != nil {
		t.Fatal("reported metrics before launch")
	}
	known := runMetrics{wall: 35 * time.Millisecond, cpu: 12 * time.Millisecond, maxRSS: 64}
	log := metricLog(t, "Tests: 4 passed, 4 total\n")
	want := []any{"suite", "nx project:test", "wall_ms", int64(35), "cpu_ms", int64(12), "maxrss_kb", int64(64), "passed", 4, "failed", 0, "skipped", 0}
	if got := known.attrs([]string{"nx", "test", "project"}, log); !reflect.DeepEqual(got, want) {
		t.Fatalf("attrs %v", got)
	}
}
