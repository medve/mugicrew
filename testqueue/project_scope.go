package testqueue

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/git"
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
	ciShell       byte = 'c'
)

var stack = regexp.MustCompile(`(?i)\.sql\b|\b(docker|compose|pgtap|pg_prove|postgres|hurl|test-shell|test-current-schema|test-integration|e2e|test-db|test-api|test-runner|migrate|flyway|caselaw-activity)\b|PGTAP_|INTEGRATION_DSN=`)

// Project runs scripts/ci Bats files in parallel with private test
// directories and stubbed services. Keep concurrent invocations of the
// suite apart, without reserving the database for a shell test.
func projectShell(r Request) bool {
	if len(r.Argv) < 2 || r.Argv[0] != "scripts/ci/bin/test-shell" || !caseLawRepo(r.Dir, "caselaw-project") {
		return false
	}
	for _, file := range r.Argv[1:] {
		if filepath.Clean(file) != file || filepath.Dir(file) != "scripts/ci" || filepath.Ext(file) != ".bats" {
			return false
		}
		info, err := os.Lstat(filepath.Join(r.Dir, file))
		if err != nil || !info.Mode().IsRegular() || !git.Repo(r.Dir).PathAt(r.Head, file) {
			return false
		}
	}
	return true
}

func fixtureClaim(e Entry) byte {
	if projectShell(e.Request) {
		return ciShell
	}
	if StackName(e.Argv) != "" {
		return independent // Each approved stack owns a random Compose project and image prefix.
	}
	if e.Plan != nil {
		if e.Plan.Shared && e.platformProject() == "" {
			return sharedFixture
		}
		return independent
	}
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

// One invocation of the owning Compose runner migrates once and shares
// the isolated stack with every selected service until its cleanup trap.
const SchemaBatch = `set -eu
unset HOST_PROJECT_PATH PGTAP_FILES PGTAP_TEST_PATHS
if [ "$1" != - ]; then
 scope=$(python3 scripts/pgtap_scope/scope.py --base "$1" --head "$2")
 test -n "$scope"
 if [ "$scope" != ALL ]; then
   export PGTAP_FILES="$(printf '%s' "$scope" | tr '\n' ' ')"
 fi
fi
shift 2
for arg do if [ "$arg" = prodshape ]; then python3 scripts/prod_shape/extract.py; fi; done
cd apps/caselaw-corpus-api-db-e2e
exec bash ../../scripts/local/e2e-compose-test.sh --up api-db "$@"`

var commitID = regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$")

func isolatedCorpus(r Request) bool {
	text := strings.Join(r.Argv, " ")
	for _, key := range []string{"COMPOSE_FILE", "COMPOSE_PROJECT_NAME", "E2E_COMPOSE_PROJECT_NAME", "CASELAW_API_DB_E2E_IMAGE_PREFIX", "MAKEFLAGS", "MAKEFILES", "GNUMAKEFLAGS", "MFLAGS"} {
		if os.Getenv(key) != "" || strings.Contains(text, key+"=") {
			return false
		}
	}
	a := r.Argv
	if len(a) >= 8 && slices.Equal(a[:4], []string{"bash", "-ec", SchemaBatch, "schema"}) {
		if a[5] != r.Head || (a[4] != "-" && !commitID.MatchString(a[4])) || len(a)%2 != 0 {
			return false
		}
		for i := 6; i < len(a); i += 2 {
			if a[i] != "--run" || !slices.Contains(schemaServices, a[i+1]) {
				return false
			}
		}
		return caseLawRepo(r.Dir, "caselaw-corpus")
	}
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

// A mixed or legacy test-shell group can hold a shared lock and still
// include the same Bats files as a CI-only group.
func (e Entry) conflicts(other Entry) bool {
	if e.fixture == ciShell && other.fixture == ciShell {
		return slices.ContainsFunc(e.Argv[1:], func(file string) bool { return slices.Contains(other.Argv[1:], file) })
	}
	return fixtureConflict(e.fixture, other.fixture) ||
		e.fixture == ciShell && strings.Contains(strings.Join(other.Argv, " "), "test-shell") ||
		other.fixture == ciShell && strings.Contains(strings.Join(e.Argv, " "), "test-shell")
}

func fixtureConflict(a, b byte) bool {
	if a == ciShell || b == ciShell {
		return a == b || a == 0 || b == 0
	}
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
