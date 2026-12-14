package testqueue

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/git"
)

func classify(r Request) (Class, string) {
	if slices.Equal(r.Argv, []string{"bash", "apps/connect-corpus-image/connect/cmd/pacerfilingtie/test-postgres.sh"}) || slices.Equal(r.Argv, []string{"env", "SMOKE_JOBS=1", "bash", "clusters/database/base/corpus-search-smoke/test/smoke-scenarios.sh"}) {
		if caseLawRepo(r.Dir, "caselaw-corpus") {
			return Light, "corpus_fixture"
		}
		return Heavy, "repository_unverified"
	}
	if focusedDBLint(r.Argv) {
		if caseLawRepo(r.Dir, "caselaw-project") {
			return Light, "project_nx"
		}
		return Heavy, "repository_unverified"
	}
	if reason := projectScope(r); reason != "" {
		if caseLawRepo(r.Dir, "caselaw-project") {
			return Light, reason
		}
		return Heavy, "repository_unverified"
	}
	argv, _, safe := commandEnv(r.Argv, false)
	if len(argv) > 0 {
		switch argv[0] {
		case "docker", "docker-compose":
			return Heavy, "container"
		case "bash", "sh", "/bin/bash", "/bin/sh":
			if script, _ := shellCommandText(argv); script != "" && len(literalShellCommands(argv)) == 0 {
				return Heavy, "opaque_shell"
			}
		case "pnpm", "nx", "./node_modules/.bin/nx":
			if slices.Contains(argv, "affected") || slices.Contains(argv, "--all") {
				return Heavy, "broad_suite"
			}
		}
	}
	if !safe || len(argv) == 0 {
		return Heavy, "unsupported_env"
	}
	if argv[0] == "scripts/ci/bin/test-shell" {
		if len(argv) < 2 || len(argv) > 4 || slices.ContainsFunc(argv[1:], func(a string) bool { return !batsFile.MatchString(a) }) {
			return Heavy, "broad_suite"
		}
		if caseLawRepo(r.Dir, "caselaw-project") {
			return Light, "project_shell_tests"
		}
		return Heavy, "repository_unverified"
	}
	if commands := literalShellCommands(argv); len(commands) > 0 {
		checks := 0
		for _, args := range commands {
			switch args[0] {
			case "cd":
				if len(args) == 2 && (args[1] == "." || args[1] == r.Dir) {
					continue
				}
			case "set":
				if slices.Equal(args, []string{"set", "-euo", "pipefail"}) {
					continue
				}
			default:
				command, _, safe := commandEnv(args, true)
				if safe && len(command) > 0 {
					class, _ := classifyDirect(r.Dir, command)
					if class == Light {
						checks++
						continue
					}
				}
			}
			return Heavy, "shell_not_focused"
		}
		if checks > 0 {
			return Light, "focused_shell"
		}
		return Heavy, "shell_not_focused"
	}
	return classifyDirect(r.Dir, argv)
}

func namedCorpusCheck(target string) bool {
	switch target {
	case "check-lineage", "check-search", "check-adapters", "check-pacer-hardening-tests",
		"check-uksc-coverage", "check-opinion-text-links", "check-courtlistener-contract":
		return true
	}
	return false
}

// Check families are local by default. The aggregate check, Docker-backed
// checks, generated suites and arbitrary Make flags are outside this class.
func focusedCorpusTarget(target string) bool {
	if !strings.HasPrefix(target, "check-") || !projectName.MatchString(target) || strings.Contains(target, "docker") || strings.Contains(target, "compose") || strings.Contains(target, "build") {
		return false
	}
	switch target {
	case "check-all", "check-full", "check-postgrest-ro", "check-database-scripts", "check-review-contract", "check-repository", "check-enrich-eval", "check-prod-shape":
		return false
	}
	return !serviceScope(target)
}

func classifyDirect(dir string, argv []string) (Class, string) {
	if managePlans(argv) {
		if caseLawRepo(dir, "caselaw-manage") {
			return Light, "manage_vitest_plans"
		}
		return Heavy, "repository_unverified"
	}
	tool, args := argv[0], argv[1:]
	switch tool {
	case "bash", "./scripts/check-service-sources.sh", "scripts/check-service-sources.sh":
		if tool == "bash" && len(args) == 1 && args[0] == "scripts/check-service-sources.sh" || tool != "bash" && len(args) == 0 {
			if caseLawRepo(dir, "caselaw-platform") {
				return Light, "platform_sources"
			}
			return Heavy, "repository_unverified"
		}
		return Heavy, "default"
	case "make":
		if len(args) == 0 || len(args) > 6 {
			return Heavy, "make_not_focused"
		}
		for i, target := range args {
			if !focusedCorpusTarget(target) || slices.Contains(args[:i], target) {
				return Heavy, "make_not_focused"
			}
		}
		if caseLawRepo(dir, "caselaw-corpus") {
			return Light, "corpus_make"
		}
	case "pnpm", "nx", "./node_modules/.bin/nx":
		if tool == "pnpm" {
			var ok bool
			args, ok = pnpmNx(args)
			if !ok {
				return Heavy, "default"
			}
		}
		args = nxSelectors(args)
		if manageLint(args) && caseLawRepo(dir, "caselaw-manage") {
			return Light, "manage_lint"
		}
		if !focusedNx(args) {
			return Heavy, "nx_not_focused"
		}
		if caseLawRepo(dir, "caselaw-project") {
			return Light, "project_nx"
		}
	default:
		return Heavy, "default"
	}
	return Heavy, "repository_unverified"
}

func caseLawRepo(dir, name string) bool {
	if !git.IsRepoRoot(dir) {
		return false
	}
	project, err := git.Repo(dir).ForgeProject()
	return err == nil && project.Host == "gitlab.com" && project.Path() == "caselaw-group/"+name
}

// Return the wrapped command and fixed diagnostic labels. Unknown assignments
// still reveal the underlying target but prevent light classification.
func commandEnv(argv []string, shell bool) (command, labels []string, safe bool) {
	wrapped := len(argv) > 0 && slices.Contains([]string{"env", "/usr/bin/env", "/bin/env"}, argv[0])
	assignments := wrapped || shell
	if wrapped {
		argv = argv[1:]
	}
	if !assignments {
		return argv, nil, true
	}
	safe = true
	seen := map[string]bool{}
	for len(argv) > 0 {
		arg := argv[0]
		if wrapped && len(seen) == 0 {
			switch {
			case arg == "--":
				argv = argv[1:]
				wrapped = false
				continue
			case arg == "-u" || arg == "--unset":
				if len(argv) < 2 {
					return nil, labels, false
				}
				safe = safe && argv[1] == "HOST_PROJECT_PATH"
				argv = argv[2:]
				continue
			case strings.HasPrefix(arg, "--unset="):
				safe = safe && arg == "--unset=HOST_PROJECT_PATH"
				argv = argv[1:]
				continue
			case strings.HasPrefix(arg, "-"):
				return nil, labels, false
			}
		}
		key, value, assignment := strings.Cut(arg, "=")
		if !assignment || !envName.MatchString(key) {
			break
		}
		if seen[key] {
			safe = false
		}
		seen[key] = true
		switch {
		case arg == "SYNCKIT_TIMEOUT=60000", arg == "CI=true", arg == "NO_COLOR=1", arg == "FORCE_COLOR=0", arg == "NX_TASKS_RUNNER_DYNAMIC_OUTPUT=false", arg == "NX_DAEMON=false", arg == "pnpm_config_verify_deps_before_run=false":
		case key == "PATH" && runtimePath(value):
		case key == "PGTAP_FILES" || key == "PGTAP_TEST_PATHS":
			labels = append(labels, "pgtap-filter")
			safe = false
		case key == "TEST_RUN_BASE_SERIAL":
			labels = append(labels, "base-serial-option")
			safe = false
		default:
			safe = false
		}
		argv = argv[1:]
	}
	return argv, labels, safe
}

var batsFile = regexp.MustCompile(`^scripts/ci/[a-z0-9][a-z0-9-]*\.bats$`)
var envName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func runtimePath(value string) bool {
	paths := filepath.SplitList(value)
	runtime := append(filepath.SplitList(os.Getenv("PATH")), "/home/user/workspaces/bin", "/opt/go/bin", "/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin")
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(path string) bool {
		return !filepath.IsAbs(path) || filepath.Clean(path) != path || !slices.Contains(runtime, path)
	})
}

func pnpmNx(args []string) ([]string, bool) {
	if len(args) > 0 && args[0] == "exec" {
		args = args[1:]
	}
	if len(args) == 0 || args[0] != "nx" {
		return nil, false
	}
	return args[1:], true
}

// Normalize selector spelling without changing the command sent to the worker.
func nxSelectors(args []string) []string {
	if len(args) == 0 || args[0] != "run-many" {
		return args
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		key, v, set := strings.Cut(a, "=")
		if set && (key == "--projects" || key == "--targets") {
			out = append(out, key, v)
		} else {
			out = append(out, a)
		}
	}
	return out
}

// Manage lint runs at most two named frontend projects, one at a time.
func manageLint(args []string) bool {
	if len(args) < 6 || args[0] != "run-many" || (args[1] != "-t" && args[1] != "--targets") || args[2] != "lint" || (args[3] != "-p" && args[3] != "--projects") {
		return false
	}
	names := strings.Split(args[4], ",")
	if len(names) > 2 {
		return false
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "manage-") || !projectName.MatchString(n) || serviceScope(n) {
			return false
		}
	}
	serial := false
	for _, f := range args[5:] {
		switch f {
		case "--parallel=1":
			serial = true
		case "--output-style=static", "--outputStyle=static", "--output-style=stream", "--outputStyle=stream":
		default:
			return false
		}
	}
	return serial
}

func focusedNx(args []string) bool {
	var positional []string
	parallel := ""
	for i, arg := range args {
		switch arg {
		case "-p", "--projects", "-t", "--targets":
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
				return false
			}
		}
		if arg == "--" {
			positional = append(positional, args[i:]...)
			break
		}
		switch arg {
		case "--outputStyle=stream", "--outputStyle=static", "--output-style=stream", "--output-style=static", "--skip-nx-cache", "--no-cloud", "--verbose":
			continue
		case "--parallel=1", "--parallel=2":
			if parallel != "" {
				return false
			}
			parallel = arg
		default:
			positional = append(positional, arg)
		}
	}
	if len(positional) < 2 {
		return false
	}
	op, project := positional[0], positional[1]
	targets := []string{op}
	switch op {
	case "run-many":
		i := slices.Index(positional, "-p")
		if i < 0 {
			i = slices.Index(positional, "--projects")
		}
		if i < 3 || i+2 != len(positional) || (project != "-t" && project != "--targets") {
			return false
		}
		project = positional[i+1]
		targets = strings.Split(strings.Join(positional[2:i], ","), ",")
	case "run":
		var ok bool
		project, op, ok = strings.Cut(project, ":")
		if !ok {
			return false
		}
		targets = []string{op}
	}
	if positional[0] != "run-many" && len(positional) > 2 {
		return op == "test" && project == "caselaw-web-app" && len(positional) == 4 && positional[2] == "--" && webSpec(positional[3])
	}
	if !projectName.MatchString(project) || serviceScope(project) || project == "caddy" || project == "clusters" || project == "scripts" || project == "all" || len(targets) > 4 {
		return false
	}
	for i, target := range targets {
		if slices.Contains(targets[:i], target) {
			return false
		}
		switch target {
		case "lint", "typecheck", "type-check", "compile":
		case "test", "test-race":
			// A single Nx test can still start a service or a complete browser suite.
			if project != "billing-quota-gate" && project != "alert-hygiene" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func nxOutputFlags(flags []string, serial bool) bool {
	for i, flag := range flags {
		allowed := flag == "--outputStyle=stream" || flag == "--skip-nx-cache" || serial && flag == "--parallel=1"
		if !allowed || slices.Contains(flags[:i], flag) {
			return false
		}
	}
	return true
}

var specFile = regexp.MustCompile(`^[a-zA-Z0-9_./-]+\.(spec|test)\.[cm]?[jt]sx?$`)

func serviceScope(name string) bool {
	name = strings.ToLower(name)
	return strings.Contains(name, "integration") || strings.Contains(name, "e2e")
}

func webSpec(path string) bool {
	return (strings.HasPrefix(path, "src/") || strings.HasPrefix(path, "tests/")) &&
		filepath.Clean(path) == path && specFile.MatchString(path) && !serviceScope(path)
}

var comparisonBase = regexp.MustCompile("^(origin|checkpoint|chart|effort)/[a-zA-Z0-9_][a-zA-Z0-9_./-]*$")

func focusedProjectHelper(argv []string, dir string) bool {
	const script = "tools/dev-helpers/test-run.sh"
	i, err := testHelperIndex(argv)
	if err == nil && i >= 0 && len(argv) == i+6 && argv[i+4] == "--base" {
		ref := argv[i+5]
		if baseSHA.MatchString(ref) || (comparisonBase.MatchString(ref) && filepath.Clean(ref) == ref && !strings.Contains(ref, "..")) {
			argv = argv[:i+4]
		}
	}
	if err != nil || i < 0 || len(argv) != i+4 {
		return false
	}
	path := filepath.Clean(argv[i])
	if path != script && path != filepath.Join(dir, script) {
		return false
	}
	if i > 0 && argv[0] != "bash" && argv[0] != "/bin/bash" {
		return false
	}
	checkout, flag, file := argv[i+1], argv[i+2], argv[i+3]
	if checkout != "." && checkout != dir || flag != "--files" {
		return false
	}
	if path, ok := strings.CutPrefix(file, "apps/caselaw-web-app/"); ok {
		return webSpec(path)
	}
	return strings.HasPrefix(file, "tools/alert-hygiene/src/") && filepath.Clean(file) == file && specFile.MatchString(file) && !serviceScope(file)
}

// commandSignature describes scope without storing free-form arguments in
// diagnostics. Use a fixed vocabulary even for paths, flags and env values.
func commandSignature(argv []string) string {
	if gateLauncher(argv) {
		if strings.Contains(argv[2], " -race ") {
			return "go billing-quota-gate integration -race"
		}
		return "go billing-quota-gate integration"
	}
	argv, labels, _ := commandEnv(argv, false)
	if commands := literalShellCommands(argv); len(commands) > 0 {
		var parts []string
		known := false
		for _, args := range commands {
			if args[0] == "cd" || args[0] == "set" {
				continue
			}
			if args[0] == "exec" {
				args = args[1:]
			}
			command, childLabels, _ := commandEnv(args, true)
			part := directCommandSignature(command, childLabels)
			if part == "other" {
				part = "<other>"
			} else {
				known = true
			}
			parts = append(parts, part)
		}
		if known {
			return strings.Join(append(labels, strings.Join(parts, " + ")), " ")
		}
	}
	if script, _ := shellCommandText(argv); script != "" {
		if hints := opaqueShellHints(script); len(hints) > 0 {
			return strings.Join(append(labels, "shell:", strings.Join(hints, " + ")), " ")
		}
	}
	return directCommandSignature(argv, labels)
}

func directCommandSignature(argv, labels []string) string {
	if managePlans(argv) {
		return "pnpm manage-web vitest plans"
	}
	var parts []string
	add := func(s string) {
		if !slices.Contains(parts, s) {
			parts = append(parts, s)
		}
	}
	if len(argv) == 0 {
		return "other"
	}
	tool := filepath.Base(argv[0])
	args := argv[1:]
	if tool == "pnpm" {
		if nx, ok := pnpmNx(args); ok {
			tool, args = "nx", nx
		}
	}
	if tool == "bash" || tool == "sh" {
		if i := shellScriptIndex(argv); i < len(argv) && filepath.Base(argv[i]) == "test-run.sh" {
			tool, args = "test-run.sh", argv[i+1:]
		} else {
			return SuiteLabel(argv)
		}
	}
	for _, label := range labels {
		add(label)
	}
	switch tool {
	case "test-shell":
		if argv[0] == "scripts/ci/bin/test-shell" {
			return "project bats"
		}
		return "other"
	case "go", "make", "test-run.sh", "nx":
		add(tool)
	case "docker":
		if len(args) > 0 && args[0] == "compose" {
			return "docker compose"
		}
		return "docker"
	case "pg_prove":
		return "pgtap"
	default:
		return "other"
	}
	for _, arg := range args {
		if tool == "make" && focusedCorpusTarget(arg) && !namedCorpusCheck(arg) {
			add("<check>")
			continue
		}
		if tool == "test-run.sh" && strings.HasSuffix(arg, ".sql") {
			add("<sql>")
			continue
		}
		if tool == "go" && strings.HasSuffix(arg, "/apps/billing-quota-gate") {
			add("billing-quota-gate")
			continue
		}
		if tool == "nx" && strings.HasPrefix(arg, "--output-style=") {
			continue
		}
		if tool == "make" && namedCorpusCheck(arg) {
			add(arg)
			continue
		}
		switch arg {
		case "test", "check", "build-sql", "build-corpus", "build-go", "test-db", "test-api", "test-corpus-go",
			"check-filings-boundary", "check-go-offline", "check-pgtap-plans",
			"run", "run-many", "affected", "compile", "lint", "test-race",
			"billing-quota-gate", "alert-hygiene", "billing-provisioner", "clusters",
			"billing-quota-gate:test", "alert-hygiene:test", "caselaw-web-app:test",
			"--parallel=1", "--parallel=2", "--skip-nx-cache", "--base", "--files", "--full", "--background", "-run", "-race":
			add(arg)
		case "compile,lint,test", "compile,lint,test,test-race":
			for _, target := range strings.Split(arg, ",") {
				add(target)
			}
		case "-t", "-p", "--projects", "--", "--outputStyle=stream":
			continue
		default:
			switch {
			case specFile.MatchString(arg):
				add("<spec>")
			case strings.HasPrefix(arg, "PGTAP_FILES="), strings.HasPrefix(arg, "PGTAP_TEST_PATHS="):
				add("pgtap-filter")
			default:
				add("<other>")
			}
		}
	}
	return strings.Join(parts, " ")
}

// SQLFluff may be installed in an isolated target directory. Keep this
// exception local to serial lint of the two database projects.
func focusedDBLint(a []string) bool {
	if len(a) > 2 && a[0] == "env" {
		dir, ok := strings.CutPrefix(a[1], "PYTHONPATH=")
		if !ok || !strings.HasPrefix(dir, "/tmp/amw-") || filepath.Clean(dir) != dir || strings.Contains(dir, ":") {
			return false
		}
		a = a[2:]
		if len(a) == 4 && slices.Equal(a[:3], []string{"pnpm", "nx", "run"}) {
			return a[3] == "caselaw-billing-db:lint" || a[3] == "caselaw-platform-api-db:lint" || a[3] == "caselaw-platform-api-db-e2e:lint"
		}
	}
	if len(a) < 8 || !slices.Equal(a[:6], []string{"pnpm", "nx", "run-many", "-t", "lint", "-p"}) {
		return false
	}
	serial := false
	projects := 0
	for i, arg := range a[6:] {
		switch arg {
		case "--parallel=1":
			serial = true
		case "--skip-nx-cache", "--output-style=static", "--outputStyle=stream":
		case "caselaw-billing-db", "caselaw-platform-api-db-e2e", "caselaw-platform-api-db":
			if i != projects {
				return false
			}
			projects++
		default:
			return false
		}
	}
	return serial && projects > 0 && projects <= 2
}

// The Manage web package maps test to vitest run. Accept only the observed
// local Plans slice, with an explicit worker bound and no extra targets.
func managePlans(a []string) bool {
	if len(a) < 6 || !slices.Equal(a[:5], []string{"pnpm", "--filter", "@caselaw-manage/web", "test", "src/app/plans"}) {
		return false
	}
	bounded := false
	for _, arg := range a[5:] {
		switch arg {
		case "--maxWorkers=1", "--maxWorkers=2":
			if bounded {
				return false
			}
			bounded = true
		case "--testTimeout=30000", "--reporter=dot":
		default:
			return false
		}
	}
	return bounded
}
