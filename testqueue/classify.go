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
	argv := classificationArgv(r.Argv)
	if len(argv) == 0 || (r.Argv[0] == "env" && strings.HasPrefix(argv[0], "-")) {
		return Heavy, "unsupported_env"
	}
	tool, args := argv[0], argv[1:]
	switch tool {
	case "make":
		if len(args) != 1 || !slices.Contains([]string{"check-lineage", "check-search", "check-adapters", "check-pacer-hardening-tests"}, args[0]) {
			return Heavy, "make_not_focused"
		}
		if caseLawRepo(r.Dir, "caselaw-corpus") {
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
		if caseLawRepo(r.Dir, "caselaw-project") {
			return Light, "project_nx"
		}
	default:
		if r.Argv[0] == "env" || !focusedProjectHelper(argv, r.Dir) {
			return Heavy, "default"
		}
		if caseLawRepo(r.Dir, "caselaw-project") {
			return Light, "project_helper"
		}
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

// Strip only known environment assignments for classification. The stored and
// executed argv is the original request. PATH can select from the runtime's
// existing directories, with no relative, empty or added entries.
func classificationArgv(argv []string) []string {
	if len(argv) == 0 || argv[0] != "env" {
		return argv
	}
	seen := map[string]bool{}
	for i, arg := range argv[1:] {
		key, value, assignment := strings.Cut(arg, "=")
		if !assignment {
			return argv[i+1:]
		}
		if seen[key] {
			return nil
		}
		seen[key] = true
		switch {
		case arg == "NX_DAEMON=false", arg == "pnpm_config_verify_deps_before_run=false":
		case key == "PATH" && runtimePath(value):
		default:
			return nil
		}
	}
	return nil
}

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
	var parts []string
	add := func(s string) {
		if !slices.Contains(parts, s) {
			parts = append(parts, s)
		}
	}
	if len(argv) > 0 && argv[0] == "env" {
		argv = argv[1:]
		for len(argv) > 0 {
			if argv[0] == "-u" && len(argv) > 1 {
				argv = argv[2:]
				continue
			}
			key, _, ok := strings.Cut(argv[0], "=")
			if !ok {
				break
			}
			switch key {
			case "PGTAP_FILES", "PGTAP_TEST_PATHS":
				add("pgtap-filter")
			case "TEST_RUN_BASE_SERIAL":
				add("base-serial-option")
			}
			argv = argv[1:]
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
	switch tool {
	case "go", "make", "test-run.sh", "nx":
		add(tool)
	default:
		return "other"
	}
	for _, arg := range args {
		switch arg {
		case "test", "check", "build-sql", "build-corpus", "build-go", "test-db", "test-api", "test-corpus-go",
			"check-lineage", "check-search", "check-adapters", "check-pacer-hardening-tests",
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
