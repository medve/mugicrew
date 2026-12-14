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
	for _, line := range []string{
		jest,
		"web-app: " + jest,
		"\x1b[36mweb-app:test:\x1b[0m \x1b[1mTests:\x1b[0m 1 failed, 2 skipped, 7 passed, 10 total\n",
		"     Tests   1 failed | 7 passed | 2 skipped (10)\n",
	} {
		if got, ok := ReadCounts(metricLog(t, line)); !ok || got != (Counts{7, 1, 2}) {
			t.Errorf("%q: %+v %v", line, got, ok)
		}
	}
	for _, line := range []string{jest + jest, "web-app: " + jest + jest, jest + "Tests: 2 todo, 2 total", "1..2\nResult: PASS", "Tests: 3 passed, 5 total", jest + strings.Repeat("\n", maxLog)} {
		if _, ok := ReadCounts(metricLog(t, line)); ok {
			t.Error("accepted ambiguous or oversized log")
		}
	}
}

func TestTAPSummary(t *testing.T) {
	const totals = "Files=702, Tests=20850, 2123 wallclock secs (2 shards dealt by measured time)\n"
	const pass = totals + "Result: PASS\n"
	const fail = totals + "Result: FAIL\n"
	for _, log := range []string{pass, fail, "Files=1, Tests=2, 1 wallclock secs ( 0.02 usr 0.00 sys + 0.15 cusr 0.03 csys = 0.20 CPU)\nResult: PASS\n"} {
		path := metricLog(t, log)
		summary, ok := readTestSummary(path)
		want := 20850
		if strings.HasPrefix(log, "Files=1,") {
			want = 2
		}
		if !ok || summary.tapTotal != want {
			t.Errorf("%q: got %+v %v, want %d TAP assertions", log, summary, ok, want)
		}
		if _, ok := ReadCounts(path); ok {
			t.Errorf("%q: TAP total was accepted as split counts", log)
		}
	}
	for _, log := range []string{totals, pass + pass, pass + totals, totals + "\nResult: PASS\n", "Test run interrupted!\n" + fail, pass + "Tests: 1 passed, 1 total\n"} {
		if _, ok := readTestSummary(metricLog(t, log)); ok {
			t.Errorf("accepted incomplete or ambiguous TAP summary %q", log)
		}
	}
	m := runMetrics{wall: time.Millisecond}
	want := []any{"suite", "make test-db", "wall_ms", int64(1), "tests", 20850}
	if got := m.attrs([]string{"make", "test-db"}, metricLog(t, pass)); !reflect.DeepEqual(got, want) {
		t.Errorf("TAP attrs = %v, want %v", got, want)
	}
}

func TestGoCounts(t *testing.T) {
	const start = `{"Action":"start","Package":"example.test/a"}` + "\n"
	const tests = `{"Action":"run","Package":"example.test/a","Test":"TestParent"}
{"Action":"run","Package":"example.test/a","Test":"TestParent/child"}
{"Action":"pass","Package":"example.test/a","Test":"TestParent/child"}
{"Action":"pass","Package":"example.test/a","Test":"TestParent"}
{"Action":"run","Package":"example.test/a","Test":"TestSkip"}
{"Action":"skip","Package":"example.test/a","Test":"TestSkip"}
{"Action":"run","Package":"example.test/a","Test":"TestFail"}
{"Action":"fail","Package":"example.test/a","Test":"TestFail"}
`
	const end = `{"Action":"fail","Package":"example.test/a"}` + "\n"
	const noTests = `{"Action":"start","Package":"example.test/b"}
{"Action":"skip","Package":"example.test/b"}
`
	const log = start + tests + noTests + end
	path := metricLog(t, log)
	if got, ok := readGoCounts(path); !ok || got != (Counts{2, 1, 1}) {
		t.Errorf("go test counts = %+v %v", got, ok)
	}
	m := runMetrics{wall: time.Millisecond}
	want := []any{"suite", "go", "wall_ms", int64(1), "passed", 2, "failed", 1, "skipped", 1}
	if got := m.attrs([]string{"go", "test", "-json", "./..."}, path); !reflect.DeepEqual(got, want) {
		t.Errorf("Go attrs = %v, want %v", got, want)
	}
	for _, bad := range []string{start + tests, log + log, log + start, log + tests, log + "{", noTests, "ok example.test/a 0.02s\n"} {
		if _, ok := readGoCounts(metricLog(t, bad)); ok {
			t.Errorf("accepted incomplete or ambiguous Go output %q", bad)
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

func TestInterruptedOrMixedReport(t *testing.T) {
	for _, s := range []string{"Tests: 4 passed, 4 total\nTest run interrupted!\n", "Result: FAIL\nTests: 4 passed, 4 total\n"} {
		if _, ok := ReadCounts(metricLog(t, s)); ok {
			t.Fatalf("accepted %q", s)
		}
	}
}

func TestMultipleTAPReportsMeasureWorkOnly(t *testing.T) {
	const small = "Files=1, Tests=37, 16 wallclock secs\nResult: PASS\n"
	const large = "Files=707, Tests=21024, 3251 wallclock secs\nResult: FAIL\n"
	m := runMetrics{wall: time.Millisecond}
	base := []any{"suite", "make test-db", "wall_ms", int64(1)}
	for _, tc := range []struct {
		log   string
		valid bool
	}{
		{small + large, true},
		{small + large + "Files=1, Tests=3, 1 wallclock secs\n", false},
		{small + large + "Test run interrupted!\n", false},
		{small + large + "Tests: 2 passed, 2 total\n", false},
	} {
		want := base
		if tc.valid {
			want = append(want, "tap_reports", 2, "tap_assertions", int64(21061))
		}
		if got := m.attrs([]string{"make", "test-db"}, metricLog(t, tc.log)); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
