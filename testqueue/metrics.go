package testqueue

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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
	if ms := m.wall.Milliseconds(); ms > 0 {
		attrs = append(attrs, "wall_ms", ms)
	}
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
	} else if c, ok := ReadCounts(log); ok {
		attrs = append(attrs, "passed", c.Passed, "failed", c.Failed, "skipped", c.Skipped)
	}
	return attrs
}

var projectName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
var validationCommand = regexp.MustCompile(`(?m)(?:^|[;&|])[ \t]*(?:exec[ \t]+)?(?:bash[ \t]+)?["']?(?:[^\s;&|]*/)?scripts/validate\.sh["']?(?:[ \t;&|]|$)`)

// SuiteLabel returns a bounded command family or recognized test target.
// Never use raw shell text, environment values, paths or unknown commands.
func SuiteLabel(argv []string) string {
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
	if tool == "pnpm" && len(args) > 0 && args[0] == "nx" {
		tool, args = "nx", args[1:]
	}
	switch tool {
	case "bash", "sh":
		if len(args) >= 2 && args[0] == "-c" && validationCommand.MatchString(args[1]) {
			return "scripts/validate.sh"
		}
		if i := shellScriptIndex(argv); i < len(argv) {
			for _, known := range []string{"scripts/validate.sh", "scripts/flux-bundle-test.sh", "scripts/service-admission-tests/test.sh"} {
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
	case "validate.sh":
		if strings.HasSuffix("/"+argv[0], "/scripts/validate.sh") {
			return "scripts/validate.sh"
		}
	}
	return "other"
}

// Counts holds test counts from a single complete runner summary.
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

// ReadCounts rejects partial, duplicate or inconsistent totals. A TAP plan
// or successful exit alone cannot distinguish passed tests from skips.
func ReadCounts(path string) (c Counts, ok bool) {
	summaries := 0
	complete := scanSummary(path, func(line string) {
		if !strings.HasPrefix(line, "Tests:") && !strings.HasPrefix(line, "Tests ") {
			return
		}
		summaries++
		m := jestTotals.FindStringSubmatch(line)
		if m == nil {
			m = vitestTotals.FindStringSubmatch(line)
			if m == nil {
				return
			}
			m[2], m[3] = m[3], m[2]
		}
		c.Failed, _ = strconv.Atoi(m[1])
		c.Skipped, _ = strconv.Atoi(m[2])
		c.Passed, _ = strconv.Atoi(m[3])
		total, _ := strconv.Atoi(m[4])
		ok = total > 0 && total == c.Passed+c.Failed+c.Skipped
	})
	return c, complete && summaries == 1 && ok
}
