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

// Match the repository's bounded runners. Keep the original argv for execution.
func projectScope(r Request) string {
	a := r.Argv
	if len(a) > 2 && a[0] == "env" && a[1] == "TEST_RUN_BASE_SERIAL=1" {
		a = a[2:]
	}
	if len(a) > 0 && focusedProjectHelper(a, r.Dir) {
		return "project_helper"
	}
	if len(a) > 0 && platformFiles(a, r.Dir) {
		return platformSQL
	}
	return gateTest(r.Argv, r.Dir)
}

var baseSHA = regexp.MustCompile("^[0-9a-f]{40}$")
var sqlFile = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]*[.]sql$")

func platformFiles(a []string, dir string) bool {
	const script = "tools/dev-helpers/test-run.sh"
	if len(a) < 4 || (a[0] != script && a[0] != filepath.Join(dir, script)) || (a[1] != "." && a[1] != dir) || a[2] != "--files" {
		return false
	}
	files := a[3:]
	if n := len(files); n >= 2 && files[n-2] == "--base" && baseSHA.MatchString(files[n-1]) {
		files = files[:n-2]
	}
	// One small group including the standard guard files. Full schema stays heavy.
	if len(files) == 0 || len(files) > 6 {
		return false
	}
	for _, file := range files {
		name, ok := strings.CutPrefix(file, "apps/caselaw-platform-api-db-e2e/src/")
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
func isolatedCorpus(r Request) bool {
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
	if e.ClassificationReason == platformSQL || e.ClassificationReason == gateIntegration ||
		(os.Getenv("BILLING_QUOTA_GATE_INTEGRATION_DSN") != "" && strings.Contains(strings.Join(e.Argv, " "), "billing-quota-gate")) {
		return sharedFixture
	}
	if e.Class == Heavy && (composeOverride() || !isolatedCorpus(e.Request)) {
		return broadSuite
	}
	return independent
}

func fixtureConflict(a, b byte) bool {
	if a == independent || b == independent {
		return false
	}
	return a == sharedFixture || b == sharedFixture
}
