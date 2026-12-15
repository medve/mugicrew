package testqueue

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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
	if start+1 >= end || a[start] != "--files" || (end-start != len(a)-2 && (base == "" || strings.HasPrefix(base, "-") || strings.Contains(base, ".."))) {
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

// Keep the existing single-byte run lock. Old supervisors may still hold
// 'b' or an empty lock. A shared fixture must wait for either one.
const (
	sharedFixture byte = 's'
	independent   byte = 'i'
	broadSuite    byte = 'b'
)

var stack = regexp.MustCompile(`(?i)\.sql\b|\b(docker|compose|pgtap|pg_prove|postgres|hurl|test-shell|test-current-schema|test-integration|e2e|test-db|test-api|test-runner|migrate|flyway|caselaw-activity)\b|PGTAP_|INTEGRATION_DSN=`)

func fixtureClaim(e Entry) byte {
	text := strings.Join(e.Argv, " ")
	args := words(text)
	if broadNx(args) && (slices.Contains(args, "test") || slices.Contains(args, "test-race")) {
		return sharedFixture
	}
	if strings.Contains(text, "BILLING_QUOTA_GATE_INTEGRATION_DSN=") || (os.Getenv("BILLING_QUOTA_GATE_INTEGRATION_DSN") != "" && strings.Contains(text, "billing-quota-gate")) {
		return sharedFixture
	}
	if !stack.MatchString(text) && !database.MatchString(text) {
		return independent
	}
	// Corpus keys the project and images by the physical worktree and
	// locks its local Compose runs. Project uses the checkout basename.
	if isolatedCorpus(e.Request) {
		return independent
	}
	return sharedFixture
}

func isolatedCorpus(r Request) bool {
	text := strings.Join(r.Argv, " ")
	for _, key := range []string{"COMPOSE_FILE", "COMPOSE_PROJECT_NAME", "E2E_COMPOSE_PROJECT_NAME", "CASELAW_API_DB_E2E_IMAGE_PREFIX", "MAKEFLAGS", "MAKEFILES", "GNUMAKEFLAGS", "MFLAGS"} {
		if os.Getenv(key) != "" || strings.Contains(text, key+"=") {
			return false
		}
	}
	a := r.Argv
	if len(a) >= 3 && slices.Equal(a[:3], []string{"env", "-u", "HOST_PROJECT_PATH"}) {
		a = a[3:]
	}
	if len(a) > 0 && a[0] == "env" {
		a = a[1:]
	}
	if len(a) == 2 && a[0] == "make" && (a[1] == "test-db" || a[1] == "test-api") {
		return caseLawRepo(r.Dir, "caselaw-corpus")
	}
	if len(a) >= 6 && a[0] == "-C" && (a[1] == "apps/caselaw-corpus-api-db-e2e" || a[1] == "apps/caselaw-corpus-api-e2e") && a[2] == "bash" && a[3] == "../../scripts/local/e2e-compose-test.sh" {
		return caseLawRepo(r.Dir, "caselaw-corpus")
	}
	return false
}

func fixtureConflict(a, b byte) bool {
	return a != independent && b != independent && (a == sharedFixture || b == sharedFixture)
}

// The queue can serialize two requests, never two targets in one Nx process.
func gateOverlap(argv []string) bool {
	text := strings.Join(argv, " ")
	if os.Getenv("BILLING_QUOTA_GATE_INTEGRATION_DSN") == "" && !strings.Contains(text, "BILLING_QUOTA_GATE_INTEGRATION_DSN=") {
		return false
	}
	for _, cmd := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(";&|\n", r) }) {
		args := words(cmd)
		if !(broadNx(args) || slices.Contains(args, "run-many") && slices.Contains(args, "billing-quota-gate")) || !slices.Contains(args, "test") || !slices.Contains(args, "test-race") {
			continue
		}
		i := slices.Index(args, "--parallel")
		if i < 0 || i+1 == len(args) || args[i+1] != "1" {
			return true
		}
	}
	return false
}
