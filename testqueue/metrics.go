package testqueue

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type runMetrics struct {
	wall, cpu time.Duration
	maxRSS    int64
}

// Measure only the supervised command. The OS accounts for descendants
// reaped by their parents, not detached services or Docker workloads.
func (m *runMetrics) run(cmd *exec.Cmd) error {
	start := time.Now()
	err := cmd.Run()
	if state := cmd.ProcessState; state != nil {
		m.wall = time.Since(start)
		m.cpu = state.UserTime() + state.SystemTime()
		if usage, ok := state.SysUsage().(*syscall.Rusage); ok {
			switch runtime.GOOS {
			case "linux":
				m.maxRSS = int64(usage.Maxrss)
			case "darwin":
				m.maxRSS = int64(usage.Maxrss) / 1024
			}
		}
	}
	return err
}

func (m runMetrics) attrs(argv []string, log string) []any {
	if m.wall <= 0 {
		return nil
	}
	suite := SuiteLabel(argv)
	attrs := []any{"suite", suite}
	attrs = append(attrs, "wall_ms", m.wall.Milliseconds())
	if ms := m.cpu.Milliseconds(); ms > 0 {
		attrs = append(attrs, "cpu_ms", ms)
	}
	if m.maxRSS > 0 {
		attrs = append(attrs, "maxrss_kb", m.maxRSS)
	}
	if suite == "scripts/validate.sh" {
		if name, secs, ok := SlowestScript(log); ok {
			attrs = append(attrs, "slowest_script", name, "slowest_seconds", secs)
		}
	} else if suite == "go" {
		if counts, ok := readGoCounts(log); ok {
			attrs = append(attrs, "passed", counts.Passed, "failed", counts.Failed, "skipped", counts.Skipped)
		}
	} else if summary, ok := readTestSummary(log); ok {
		if summary.tapTotal > 0 {
			attrs = append(attrs, "tests", summary.tapTotal)
		} else {
			counts := summary.counts
			attrs = append(attrs, "passed", counts.Passed, "failed", counts.Failed, "skipped", counts.Skipped)
		}
	} else if summary.tapReports > 1 {
		attrs = append(attrs, "tap_reports", summary.tapReports, "tap_assertions", summary.tapAssertions)
	}
	return attrs
}

var projectName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
var validationCommand = regexp.MustCompile(`(?m)(?:^|[;&|])[ \t]*(?:exec[ \t]+)?(?:bash[ \t]+)?["']?(?:[^\s;&|]*/)?scripts/validate\.sh["']?(?:[ \t;&|]|$)`)

// SuiteLabel returns a bounded command family or recognized test target.
// Never use raw shell text, environment values, paths or unknown commands.
func SuiteLabel(argv []string) string {
	if strings.Contains(strings.Join(argv, " "), "BILLING_QUOTA_GATE_INTEGRATION_DSN=") && strings.Contains(strings.Join(argv, " "), "go -C apps/billing-quota-gate test") {
		return "go"
	}
	if len(argv) > 0 && filepath.Base(argv[0]) == "env" {
		argv = argv[1:]
		for len(argv) > 0 {
			if argv[0] == "-u" && len(argv) > 1 {
				argv = argv[2:]
				continue
			}
			if !strings.Contains(argv[0], "=") {
				break
			}
			argv = argv[1:]
		}
	}
	if len(argv) == 0 {
		return "other"
	}
	tool, args := filepath.Base(argv[0]), argv[1:]
	if tool == "pnpm" {
		if nx, ok := pnpmNx(args); ok {
			tool, args = "nx", nx
		}
	}
	switch tool {
	case "bash", "sh":
		if len(args) >= 2 && args[0] == "-c" && validationCommand.MatchString(args[1]) {
			return "scripts/validate.sh"
		}
		if i := shellScriptIndex(argv); i < len(argv) {
			for _, known := range []string{"scripts/check-service-sources.sh", "scripts/validate.sh", "scripts/flux-bundle-test.sh", "scripts/service-admission-tests/test.sh"} {
				if strings.HasSuffix("/"+argv[i], "/"+known) {
					return known
				}
			}
			if filepath.Base(argv[i]) == "test-run.sh" {
				return "test-run.sh"
			}
		}
		return "shell"
	case "nx":
		if len(args) >= 2 {
			switch args[0] {
			case "run":
				if project, target, ok := strings.Cut(args[1], ":"); ok && projectName.MatchString(project) && projectName.MatchString(target) {
					return "nx " + project + ":" + target
				}
			case "test":
				if projectName.MatchString(args[1]) {
					return "nx " + args[1] + ":test"
				}
			case "run-many":
				for i, arg := range args[:len(args)-1] {
					if (arg == "-p" || arg == "--projects") && projectName.MatchString(args[i+1]) {
						return "nx run-many " + args[i+1]
					}
				}
				return "nx run-many"
			}
		}
		return "nx"
	case "make":
		for _, arg := range args {
			switch arg {
			case "check", "test", "test-db", "test-api", "test-corpus-go", "check-pacer-hardening-tests", "build-sql":
				return "make " + arg
			}
		}
		return "make"
	case "go", "pnpm", "pytest", "test-run.sh", "cargo", "npm":
		return tool
	case "test-shell":
		if argv[0] == "scripts/ci/bin/test-shell" {
			return "project bats"
		}
	case "check-service-sources.sh":
		if argv[0] == "scripts/check-service-sources.sh" || argv[0] == "./scripts/check-service-sources.sh" {
			return "scripts/check-service-sources.sh"
		}
	case "validate.sh":
		if strings.HasSuffix("/"+argv[0], "/scripts/validate.sh") {
			return "scripts/validate.sh"
		}
	}
	return "other"
}

// Counts holds test outcomes from a complete runner report.
type Counts struct{ Passed, Failed, Skipped int }

const maxLog = 4 << 20

func scanSummary(path string, visit func(string)) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxLog {
		return false
	}
	r := &io.LimitedReader{R: f, N: maxLog + 1}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		visit(strings.TrimSpace(scanner.Text()))
	}
	return scanner.Err() == nil && r.N > 0
}

var slowestLine = regexp.MustCompile(`^([0-9]{1,8}) (scripts/(?:test|check)-[a-z0-9-]{1,90}\.sh)$`)

// SlowestScript reads the first ranked row in the Platform validator's summary.
func SlowestScript(path string) (name string, seconds int, ok bool) {
	next := false
	headers := 0
	complete := scanSummary(path, func(line string) {
		if next {
			if m := slowestLine.FindStringSubmatch(line); m != nil {
				name = m[2]
				seconds, _ = strconv.Atoi(m[1])
			}
		}
		next = line == "slowest contract scripts (seconds):"
		if next {
			headers++
		}
	})
	return name, seconds, complete && headers == 1 && name != "" && seconds > 0
}

var jestTotals = regexp.MustCompile(`^Tests:\s+(?:(\d{1,8}) failed, )?(?:(\d{1,8}) skipped, )?(?:(\d{1,8}) passed, )?(\d{1,8}) total$`)
var vitestTotals = regexp.MustCompile(`^Tests\s+(?:(\d{1,8}) failed \| )?(\d{1,8}) passed(?: \| (\d{1,8}) skipped)? \((\d{1,8})\)$`)
var tapTotals = regexp.MustCompile(`^Files=[1-9]\d{0,7}, Tests=(\d{1,8}), \d{1,8} wallclock secs(?: \([^()]{1,160}\))?$`)
var nxTestTotals = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}(?::[a-z][a-z0-9-]{0,63})?:[ \t]+(Tests[: ].*)$`)
var terminalColor = regexp.MustCompile("\x1b\\[[0-9;]*m")

type testSummary struct {
	counts        Counts
	tapTotal      int
	tapReports    int
	tapAssertions int64
}

// ReadCounts reads a complete summary that reports individual outcomes.
func ReadCounts(path string) (Counts, bool) {
	summary, ok := readTestSummary(path)
	return summary.counts, ok && summary.tapTotal == 0
}

// readTestSummary accepts one complete summary. TAP's reported total can
// include skips and TODOs, so only report the number of assertions.
func readTestSummary(path string) (testSummary, bool) {
	var summary testSummary
	summaries, tapResults, pendingTAP := 0, 0, 0
	valid, interrupted := false, false
	complete := scanSummary(path, func(line string) {
		if strings.ContainsRune(line, '\x1b') {
			line = strings.TrimSpace(terminalColor.ReplaceAllString(line, ""))
		}
		if m := nxTestTotals.FindStringSubmatch(line); m != nil {
			line = m[1]
		}
		tapTotal := pendingTAP
		pendingTAP = 0
		switch {
		case line == "Test run interrupted!":
			interrupted = true
		case strings.HasPrefix(line, "Files="):
			summaries++
			if m := tapTotals.FindStringSubmatch(line); m != nil {
				pendingTAP, _ = strconv.Atoi(m[1])
			}
		case line == "Result: PASS" || line == "Result: FAIL" || line == "Result: NOTESTS":
			tapResults++
			if tapTotal > 0 && line != "Result: NOTESTS" {
				summary.tapTotal, valid = tapTotal, true
				summary.tapReports++
				summary.tapAssertions += int64(tapTotal)
			}
		case strings.HasPrefix(line, "Tests:") || strings.HasPrefix(line, "Tests "):
			summaries++
			summary.counts, valid = parseSplitCounts(line)
		}
	})
	if !complete || interrupted || summary.tapReports != summaries || tapResults != summaries {
		summary.tapReports, summary.tapAssertions = 0, 0
	}
	if interrupted || (summary.tapTotal > 0 && tapResults != 1) || (summary.tapTotal == 0 && tapResults != 0) {
		valid = false
	}
	return summary, complete && summaries == 1 && valid
}

func parseSplitCounts(line string) (Counts, bool) {
	m := jestTotals.FindStringSubmatch(line)
	if m == nil {
		m = vitestTotals.FindStringSubmatch(line)
		if m == nil {
			return Counts{}, false
		}
		m[2], m[3] = m[3], m[2]
	}
	var counts Counts
	counts.Failed, _ = strconv.Atoi(m[1])
	counts.Skipped, _ = strconv.Atoi(m[2])
	counts.Passed, _ = strconv.Atoi(m[3])
	total, _ := strconv.Atoi(m[4])
	return counts, total > 0 && total == counts.Passed+counts.Failed+counts.Skipped
}

type goTestEvent struct {
	Action      string
	Package     string
	Test        string
	FailedBuild string
}

// readGoCounts counts matched run and result events from go test -json.
// Package terminal events prove the observed streams finished. They carry no
// test counts, and a repeated package stream is ambiguous.
func readGoCounts(path string) (Counts, bool) {
	var counts Counts
	packages := map[string]map[string]bool{}
	openPackages := 0
	valid := true
	complete := scanSummary(path, func(line string) {
		if !valid || !strings.HasPrefix(line, "{") {
			return
		}
		var event goTestEvent
		if json.Unmarshal([]byte(line), &event) != nil || event.Action == "build-fail" || event.FailedBuild != "" {
			valid = false
			return
		}
		tests, started := packages[event.Package]
		switch event.Action {
		case "start":
			valid = !started && event.Package != "" && event.Test == ""
			packages[event.Package] = map[string]bool{}
			openPackages++
		case "run":
			valid = tests != nil && event.Test != "" && !tests[event.Test]
			if valid {
				tests[event.Test] = true
			}
		case "pass", "fail", "skip":
			if event.Test == "" {
				valid = tests != nil && len(tests) == 0
				packages[event.Package] = nil
				openPackages--
				return
			}
			valid = tests[event.Test]
			if valid {
				delete(tests, event.Test)
				switch event.Action {
				case "pass":
					counts.Passed++
				case "fail":
					counts.Failed++
				case "skip":
					counts.Skipped++
				}
			}
		}
	})
	return counts, complete && valid && openPackages == 0 && counts.Passed+counts.Failed+counts.Skipped > 0
}

// The Project shell runner concatenates one TAP stream per shard.
func completeBats(log string) bool {
	remaining, passed := 0, 0
	valid := true
	ok := scanSummary(log, func(line string) {
		if strings.HasPrefix(line, "1..") {
			n, err := strconv.Atoi(line[3:])
			valid = valid && err == nil && n > 0 && remaining == 0
			remaining = n
		} else if strings.HasPrefix(line, "ok ") {
			remaining--
			passed++
			valid = valid && remaining >= 0 && !strings.Contains(strings.ToLower(line), "# skip")
		} else if strings.HasPrefix(line, "not ok ") {
			valid = false
		}
	})
	return ok && valid && remaining == 0 && passed > 0
}

// HelperSummary returns only the runner's numeric result line. Never use a
// subtest count as the exit status or pass arbitrary log text into the prompt.
func HelperSummary(path string) string {
	var summary string
	count := 0
	if scanSummary(path, func(line string) {
		if helperResult.MatchString(line) {
			count++
			summary = line
		}
	}) && count == 1 {
		return summary
	}
	return ""
}

var helperResult = regexp.MustCompile(`^test-run: pass=[0-9]+ fail=[0-9]+ error=[0-9]+ skip=[0-9]+( base-red=[0-9]+ base-green=[0-9]+ base-unproven=[0-9]+ base-existing=[0-9]+)?$`)

// Only documented source mapping misses may use alternate evidence.
// Missing build descriptors and skipped tests are verification failures.
func unmappedSources(argv []string, log string) []string {
	var paths []string
	if !scanSummary(log, func(line string) {
		before, reason, ok := strings.Cut(line, "  # ")
		fields := strings.Fields(before)
		if !ok || len(fields) != 4 || fields[0] != "skip" || !slices.Contains(argv, fields[1]) {
			return
		}
		switch reason {
		case "no runner for this file type":
			// The paired HTTP and upgrade runners cover this fixture together.
			// Require explicit evidence for each input, never credit the skip.
			const paired = "apps/caselaw-platform-api-e2e/pacer-paired/"
			if file := fields[1]; filepath.Clean(file) == file && (file == paired+"manifest.sha256" ||
				file == paired+"run-http.sh" ||
				(strings.HasPrefix(file, paired+"cases/") && strings.HasSuffix(file, ".hurl")) ||
				((strings.HasPrefix(file, paired+"sql/") || strings.HasPrefix(file, paired+"upgrade/")) && strings.HasSuffix(file, ".sql"))) {
				break
			}
			switch filepath.Ext(fields[1]) {
			case ".go", ".md", ".json", ".yaml", ".yml", ".txt", ".dockerignore", "":
			case ".allowlist":
				if !strings.HasPrefix(fields[1], ".caselaw/read-surface/") {
					return
				}
			case ".sh":
				if fields[1] != "apps/billing-delivery-worker/test-integration.sh" {
					return
				}
			case ".hurl":
				if !strings.HasPrefix(fields[1], "apps/caselaw-platform-api-e2e/src/") {
					return
				}
			case ".sql":
				if !strings.HasPrefix(fields[1], "clusters/") {
					return
				}
			default:
				return
			}
		case "no spec file found for this source file", "no test class found for this source file", "no unit test file found for this file", "no pgTAP file found for this file":
		default:
			return
		}
		if !slices.Contains(paths, fields[1]) {
			paths = append(paths, fields[1])
		}
	}) {
		return nil
	}
	return paths
}

// FailedFiles narrows a Project helper request only when every failing test
// names an original file. Never construct executable arguments from log text.
func FailedFiles(argv []string, dir, log string) []string {
	i := helperPrefix(argv)
	if len(argv) <= i || argv[i] != "tools/dev-helpers/test-run.sh" {
		return nil
	}
	start, end, _ := projectFiles(argv[i:], dir)
	files := argv[i+start : i+end]
	if len(files) < 2 {
		return nil
	}
	failed := map[string]bool{}
	count := -1
	ok := scanSummary(log, func(line string) {
		if strings.HasPrefix(line, "fail  ") {
			if f := strings.Fields(line); len(f) >= 3 {
				failed[f[1]] = true
			}
		}
		if helperResult.MatchString(line) {
			fields := strings.Fields(line)
			if count != -1 || fields[3] != "error=0" || fields[4] != "skip=0" {
				count = 0
				return
			}
			count, _ = strconv.Atoi(strings.TrimPrefix(fields[2], "fail="))
		}
	})
	if !ok || count <= 0 || count != len(failed) || count >= len(files) {
		return nil
	}
	result := append([]string{}, argv[:i+start]...)
	for _, file := range files {
		if failed[file] {
			result = append(result, file)
			delete(failed, file)
		}
	}
	if len(failed) > 0 {
		return nil
	}
	return append(result, argv[i+end:]...)
}
