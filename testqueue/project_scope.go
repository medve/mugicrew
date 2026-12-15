package testqueue

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	platformSQL     = "project_pgtap_files"
	gateIntegration = "project_gate_integration"
)

// Keep helper recognition and checkout binding in sync. A named local
// Compose project is still a shared fixture, never an isolation exemption.
func helperPrefix(a []string) int {
	if len(a) < 3 || !slices.Contains([]string{"env", "/usr/bin/env", "/bin/env"}, a[0]) {
		return 0
	}
	if a[1] == "TEST_RUN_BASE_SERIAL=1" || a[1] == "NO_COLOR=1" || a[1] == "FORCE_COLOR=0" {
		return 2
	}
	if len(a) > 4 && a[1] == "-u" && a[2] == "HOST_PROJECT_PATH" {
		if name, ok := strings.CutPrefix(a[3], "E2E_COMPOSE_PROJECT_NAME="); ok && projectName.MatchString(name) && strings.HasPrefix(name, "amw-") && strings.HasSuffix(name, "-pgtap") {
			return 4
		}
	}
	return 0
}

// Match the repository's bounded runners. Keep the original argv for execution.
func projectScope(r Request) string {
	if gateLauncher(r.Argv) {
		return gateIntegration
	}
	if filteredSchema(r) {
		return platformSQL
	}
	a := r.Argv[helperPrefix(r.Argv):]
	if len(a) > 0 && helperPrefix(r.Argv) != 4 && focusedProjectHelper(a, r.Dir) {
		return "project_helper"
	}
	if len(a) > 0 && platformFiles(a, r.Dir) {
		return platformSQL
	}
	return gateTest(r.Argv, r.Dir)
}

var baseSHA = regexp.MustCompile("^[0-9a-f]{40}$")
var sqlFile = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]*[.]sql$")

// projectFiles returns the original contiguous file range. The repository
// accepts --base on either side. Never reorder the submitted command.
func projectFiles(a []string, dir string) (start, end int, base string) {
	const script = "tools/dev-helpers/test-run.sh"
	if len(a) < 4 || (strings.TrimPrefix(a[0], "./") != script && a[0] != filepath.Join(dir, script)) || (a[1] != "." && a[1] != dir) {
		return
	}
	start, end = 2, len(a)
	if a[start] == "--base" {
		base = a[start+1]
		start += 2
	} else if a[end-2] == "--base" {
		base = a[end-1]
		end -= 2
	}
	if start+1 >= end || a[start] != "--files" || (end-start != len(a)-2 && (base == "" || strings.HasPrefix(base, "-"))) {
		return 0, 0, ""
	}
	start++
	for _, f := range a[start:end] {
		if f == "" || strings.HasPrefix(f, "-") {
			return 0, 0, ""
		}
	}
	return
}

func supportedBase(ref string) bool {
	return ref == "" || baseSHA.MatchString(ref) || (comparisonBase.MatchString(ref) && filepath.Clean(ref) == ref && !strings.Contains(ref, ".."))
}

func platformFiles(a []string, dir string) bool {
	start, end, base := projectFiles(a, dir)
	if !supportedBase(base) {
		return false
	}
	files := a[start:end]
	// The helper adds the standard migration guards to the same schema job.
	const src = "apps/caselaw-platform-api-db-e2e/src/"
	limit := 6
	if slices.Contains(files, src+"18_rls_behavioral.sql") && slices.Contains(files, src+"93_tenant_isolation_sweep.sql") {
		limit += 2
	}
	if len(files) == 0 || len(files) > limit {
		return false
	}
	for _, file := range files {
		name, ok := strings.CutPrefix(file, src)
		if !ok || !sqlFile.MatchString(name) {
			return false
		}
	}
	return true
}

func gateTest(a []string, dir string) string {
	reason := "project_gate_unit"
	if len(a) > 0 && a[0] == "env" {
		a = a[1:]
		if len(a) > 0 && a[0] == "GOTOOLCHAIN=local" {
			a = a[1:]
		}
		if len(a) > 0 && (a[0] == "CGO_ENABLED=0" || a[0] == "CGO_ENABLED=1") {
			a = a[1:]
		}
		if len(a) > 0 {
			if dsn, ok := strings.CutPrefix(a[0], "BILLING_QUOTA_GATE_INTEGRATION_DSN="); ok {
				u, err := url.Parse(dsn)
				if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/platform_test" {
					return ""
				}
				for key := range u.Query() {
					if key != "sslmode" {
						return ""
					}
				}
				reason = gateIntegration
				a = a[1:]
			}
		}
	}
	const gate = "apps/billing-quota-gate"
	if len(a) < 5 || a[0] != "go" || a[1] != "-C" || (a[2] != gate && a[2] != filepath.Join(dir, gate)) || a[3] != "test" || a[len(a)-1] != "./..." {
		return ""
	}
	for i, flag := range a[4 : len(a)-1] {
		if !slices.Contains([]string{"-mod=vendor", "-race", "-timeout=60s", "-timeout=120s", "-count=1", "-v"}, flag) || slices.Contains(a[4:4+i], flag) {
			return ""
		}
	}
	return reason
}

// Only a known Make invocation can claim the worktree-scoped Corpus stack.
// An arbitrary shell in that checkout could cd into a different repository.
// The repository's direct runner uses the same checkout-keyed Compose
// project, image prefix and locks as make test-db. Keep its heavy slot.
// Custom Compose files can change resource ownership, so stay conservative.
func directCorpusDB(a []string) bool {
	prefix := []string{"env", "-u", "HOST_PROJECT_PATH", "-C", "apps/caselaw-corpus-api-db-e2e",
		"bash", "../../scripts/local/e2e-compose-test.sh", "--up", "api-db"}
	if len(a) < len(prefix)+2 || !slices.Equal(a[:len(prefix)], prefix) {
		return false
	}
	for rest := a[len(prefix):]; len(rest) > 0; rest = rest[2:] {
		if len(rest) < 2 || rest[0] != "--run" {
			return false
		}
		switch rest[1] {
		case "pgtap", "historylock", "pacerexec", "reviewcopy", "pacerprep", "prodshape":
		default:
			return false
		}
	}
	return true
}

func isolatedCorpus(r Request) bool {
	if os.Getenv("COMPOSE_FILE") != "" {
		return false
	}
	if directCorpusDB(r.Argv) {
		return caseLawRepo(r.Dir, "caselaw-corpus")
	}
	a, _, _ := commandEnv(r.Argv, false)
	if len(a) < 2 || a[0] != "make" {
		return false
	}
	for _, arg := range r.Argv[:len(r.Argv)-len(a)] {
		key, _, set := strings.Cut(arg, "=")
		if set && !slices.Contains([]string{"PATH", "PACER_BROWSER_TEST_CHROME", "PGTAP_SHARDS", "PGTAP_FILES", "SMOKE_JOBS", "DATABASE_SCRIPTS_JOBS", "PYTHONPATH"}, key) {
			return false
		}
	}
	target := false
	for _, arg := range a[1:] {
		switch arg {
		case "check", "build-go", "build-sql", "build-corpus", "test-db", "test-api", "test-corpus-go", "test-go", "check-filings-boundary", "check-go-offline", "check-pgtap-plans":
			target = true
		default:
			if focusedCorpusTarget(arg) {
				target = true
				continue
			}
			if arg != "-k" && !strings.HasPrefix(arg, "PGTAP_SHARDS=") && !strings.HasPrefix(arg, "PGTAP_FILES=") {
				return false
			}
		}
	}
	return target && caseLawRepo(r.Dir, "caselaw-corpus")
}

func composeOverride() bool {
	return os.Getenv("E2E_COMPOSE_PROJECT_NAME") != "" || os.Getenv("CASELAW_API_DB_E2E_IMAGE_PREFIX") != ""
}

// A legacy empty run lock has no isolation evidence.
const (
	sharedFixture byte = 's'
	independent   byte = 'i'
	broadSuite    byte = 'b'
)

func fixtureClaim(e Entry) byte {
	if e.ClassificationReason == "project_shell_tests" || e.ClassificationReason == platformSQL || e.ClassificationReason == gateIntegration ||
		(os.Getenv("BILLING_QUOTA_GATE_INTEGRATION_DSN") != "" && strings.Contains(strings.Join(e.Argv, " "), "billing-quota-gate")) {
		return sharedFixture
	}
	if e.Class == Heavy && (composeOverride() || !isolatedCorpus(e.Request)) {
		return broadSuite
	}
	return independent
}

// The queue can serialize requests, but cannot separate two targets within
// a single Nx invocation. Require the caller to choose serial execution only
// when both tests actually inherit the same Gate integration database.
func gateOverlap(argv []string) bool {
	if os.Getenv("BILLING_QUOTA_GATE_INTEGRATION_DSN") == "" {
		return false
	}
	cmd, _, _ := commandEnv(argv, false)
	if commands := literalShellCommands(cmd); len(commands) > 0 {
		for _, a := range commands {
			direct, _, _ := commandEnv(a, true)
			if parallelGateTargets(direct) {
				return true
			}
		}
		return false
	}
	return parallelGateTargets(cmd)
}

func parallelGateTargets(a []string) bool {
	if len(a) > 0 && a[0] == "pnpm" {
		a = a[1:]
		if len(a) > 0 && a[0] == "exec" {
			a = a[1:]
		}
	}
	if len(a) < 2 || filepath.Base(a[0]) != "nx" || !slices.Contains(a[1:], "run-many") || slices.Contains(a, "--parallel=1") {
		return false
	}
	var test, race, gate bool
	for _, word := range a[1:] {
		_, value, ok := strings.Cut(word, "=")
		if !ok {
			value = word
		}
		for _, name := range strings.Split(value, ",") {
			switch name {
			case "test":
				test = true
			case "test-race":
				race = true
			case "billing-quota-gate":
				gate = true
			}
		}
	}
	return gate && test && race
}

func fixtureConflict(a, b byte) bool {
	if a == independent || b == independent {
		return false
	}
	return a == sharedFixture || b == sharedFixture
}

// The DB project documents test-current-schema with explicit pg_prove paths
// as its focused runner. A target name alone does not narrow a test run.
func filteredSchema(r Request) bool {
	if len(r.Argv) < 6 || r.Argv[0] != "env" {
		return false
	}
	a, _, _ := commandEnv(r.Argv, false)
	if len(a) < 4 || !slices.Equal(a[:4], []string{"pnpm", "nx", "run", "caselaw-platform-api-db-e2e:test-current-schema"}) {
		return false
	}
	for _, flag := range a[4:] {
		switch flag {
		case "--skip-nx-cache", "--output-style=static", "--outputStyle=stream":
		default:
			return false
		}
	}
	seen := map[string]bool{}
	for _, arg := range r.Argv[1 : len(r.Argv)-len(a)] {
		k, v, ok := strings.Cut(arg, "=")
		if !ok || seen[k] {
			return false
		}
		seen[k] = true
		switch {
		case arg == "NX_DAEMON=false", arg == "E2E_ALLOW_HOST_PATH_MISMATCH=1", k == "HOST_PROJECT_PATH" && v == r.Dir:
		case k == "E2E_COMPOSE_PROJECT_NAME" && projectName.MatchString(v) && strings.HasPrefix(strings.TrimPrefix(v, "platform-e2e-"), "amw-"):
		case k == "PGTAP_TEST_PATHS":
			files := strings.Fields(v)
			if len(files) == 0 || len(files) > 6 {
				return false
			}
			for _, file := range files {
				name, ok := strings.CutPrefix(file, "/tests/")
				if !ok || !sqlFile.MatchString(name) {
					return false
				}
			}
		default:
			return false
		}
	}
	return seen["PGTAP_TEST_PATHS"] && (!seen["E2E_ALLOW_HOST_PATH_MISMATCH"] || seen["HOST_PROJECT_PATH"])
}

// A fixed local fixture launcher reads a loopback port, exports one DSN,
// then runs the same Gate module tests as direct argv. Match the entire
// launcher without evaluating shell text or storing any interpolated value.
var gateEndpoint = regexp.MustCompile(`^endpoint=\$\(< /tmp/[a-zA-Z0-9][a-zA-Z0-9_.-]*/endpoint\)$`)
var gateExport = regexp.MustCompile(`^export BILLING_QUOTA_GATE_INTEGRATION_DSN="postgres://[a-zA-Z0-9_.:%-]+@\$endpoint/platform_test\?sslmode=disable"$`)
var gateLog = regexp.MustCompile(`^/tmp/[a-zA-Z0-9][a-zA-Z0-9_.-]*/[a-zA-Z0-9_.-]+$`)

func gateLauncher(a []string) bool {
	if len(a) != 3 || a[0] != "bash" || a[1] != "-c" {
		return false
	}
	lines := strings.Split(a[2], "\n")
	if len(lines) != 6 || lines[0] != "set -eo pipefail" || !gateEndpoint.MatchString(lines[1]) ||
		lines[2] != `[[ "$endpoint" =~ ^127\.0\.0\.1:[0-9]+$ ]]` || !gateExport.MatchString(lines[3]) ||
		lines[4] != "cd apps/billing-quota-gate" {
		return false
	}
	cmd, log, tee := strings.Cut(lines[5], " | tee ")
	if tee && !gateLog.MatchString(log) {
		return false
	}
	switch cmd {
	case "env GOTOOLCHAIN=local CGO_ENABLED=0 go test -mod=vendor -timeout=60s -count=1 -v ./...",
		"env GOTOOLCHAIN=local CGO_ENABLED=1 go test -mod=vendor -race -timeout=120s -count=1 -v ./...":
		return true
	}
	return false
}
