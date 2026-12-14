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
	if gateFixtureTest(r.Argv, r.Dir) {
		if caseLawRepo(r.Dir, "caselaw-project") {
			return Light, "gate_fixture"
		}
		return Heavy, "repository_unverified"
	}
	argv, _, safe := commandEnv(r.Argv, false)
	if !safe || len(argv) == 0 {
		return Heavy, "unsupported_env"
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
	if focusedProjectHelper(r.Argv, r.Dir) {
		if caseLawRepo(r.Dir, "caselaw-project") {
			return Light, "project_helper"
		}
		return Heavy, "repository_unverified"
	}
	return classifyDirect(r.Dir, argv)
}

func focusedCorpusTarget(target string) bool {
	switch target {
	case "check-lineage", "check-search", "check-adapters", "check-pacer-hardening-tests",
		"check-uksc-coverage", "check-opinion-text-links", "check-courtlistener-contract":
		return true
	}
	return false
}

func classifyDirect(dir string, argv []string) (Class, string) {
	tool, args := argv[0], argv[1:]
	switch tool {
	case "make":
		if len(args) == 0 {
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
		if tool == "pnpm" && len(args) > 0 && args[0] == "nx" {
			args = args[1:]
		} else if tool == "pnpm" {
			return Heavy, "default"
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
				argv, safe = argv[2:], false
				continue
			case strings.HasPrefix(arg, "--unset="):
				argv, safe = argv[1:], false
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
		case arg == "NX_DAEMON=false", arg == "pnpm_config_verify_deps_before_run=false":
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

var envName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func runtimePath(value string) bool {
	paths := filepath.SplitList(value)
	runtime := filepath.SplitList(os.Getenv("PATH"))
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(path string) bool {
		return !filepath.IsAbs(path) || filepath.Clean(path) != path || !slices.Contains(runtime, path)
	})
}

func focusedNx(args []string) bool {
	if len(args) < 2 {
		return false
	}
	flags := args[2:]
	switch args[0] {
	case "test":
		return (args[1] == "billing-quota-gate" || args[1] == "alert-hygiene") && nxOutputFlags(flags, false)
	case "run":
		switch args[1] {
		case "billing-quota-gate:test", "alert-hygiene:test":
			return nxOutputFlags(flags, false)
		case "caselaw-web-app:test":
			i := slices.Index(flags, "--")
			return i >= 0 && len(flags) == i+2 && nxOutputFlags(flags[:i], false) && webSpec(flags[i+1])
		}
	case "run-many":
		i := slices.Index(args, "-p")
		if args[1] != "-t" || i < 3 || len(args) < i+3 || args[i+1] != "billing-quota-gate" {
			return false
		}
		targets, flags := strings.Join(args[2:i], ","), args[i+2:]
		return (targets == "compile,lint,test" || targets == "compile,lint,test,test-race") &&
			slices.Contains(flags, "--parallel=1") && nxOutputFlags(flags, true)
	}
	return false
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

func focusedProjectHelper(argv []string, dir string) bool {
	const script = "tools/dev-helpers/test-run.sh"
	i, err := testHelperIndex(argv)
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
	if gateFixtureTest(argv, "") {
		return "go billing-quota-gate test local-fixture"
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
	if tool == "pnpm" && len(args) > 0 && args[0] == "nx" {
		tool, args = "nx", args[1:]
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
		if tool == "make" && focusedCorpusTarget(arg) {
			add(arg)
			continue
		}
		switch arg {
		case "test", "check", "build-sql", "build-corpus", "build-go", "test-db", "test-api", "test-corpus-go",
			"check-filings-boundary", "check-go-offline", "check-pgtap-plans",
			"run", "run-many", "affected", "compile", "lint", "test-race",
			"billing-quota-gate", "alert-hygiene", "billing-provisioner", "clusters",
			"billing-quota-gate:test", "alert-hygiene:test", "caselaw-web-app:test",
			"--parallel=1", "--skip-nx-cache", "--base", "--files", "--full", "--background", "-run", "-race":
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

// Only the measured, non-race Gate target on an existing loopback fixture.
// Provisioning, migration and shell wrappers stay on the heavy path.
var gateLoopback = regexp.MustCompile(`^BILLING_QUOTA_GATE_INTEGRATION_DSN=postgres(?:ql)?://(?:[^/@?#[:space:]]+@)?127\.0\.0\.1:[1-9][0-9]{0,4}/[a-zA-Z0-9_-]+(?:\?sslmode=disable)?$`)

func gateFixtureTest(args []string, dir string) bool {
	if len(args) != 13 || !slices.Equal(args[:3], []string{"env", "GOTOOLCHAIN=local", "CGO_ENABLED=0"}) ||
		!gateLoopback.MatchString(args[3]) || args[4] != "go" || args[5] != "-C" {
		return false
	}
	const app = "apps/billing-quota-gate"
	if args[6] != app && (dir == "" && !strings.HasSuffix(args[6], "/"+app) || dir != "" && args[6] != filepath.Join(dir, app)) {
		return false
	}
	return slices.Equal(args[7:], []string{"test", "-mod=vendor", "-timeout=60s", "-count=1", "-v", "./..."})
}
