package testqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ToolPreflight only probes known prerequisites. It never runs checkout code or
// the queued command, and unknown tool or runtime states leave the test queued.
func ToolPreflight(r Request, verifyRuntime func(string) error) Rejection {
	tool := requiredTool(r)
	if tool == "" || verifyRuntime == nil || verifyRuntime(r.Runtime) != nil {
		return Rejection{}
	}
	if os.Getenv("PYTHONPATH") != "" || os.Getenv("PYTHONHOME") != "" {
		return Rejection{}
	}
	if slices.ContainsFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool { return !filepath.IsAbs(dir) }) {
		return Rejection{}
	}
	name, args := "sqlfluff", []string{"--version"}
	if tool == "jsonschema" {
		name, args = "python3", []string{"-P", "-m", "jsonschema", "--version"}
	}
	path, err := exec.LookPath(name)
	if errors.Is(err, exec.ErrNotFound) {
		return missingTool(r.Runtime, name+" is unavailable on PATH")
	}
	if err != nil || !filepath.IsAbs(path) {
		return Rejection{}
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || underCheckout(r.Root, path) || underCheckout(r.Root, real) {
		return Rejection{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, path, args...)
	probe.Dir = string(filepath.Separator)
	probe.Env = append(os.Environ(), "PYTHON_COLORS=0")
	probe.WaitDelay = time.Second
	out, err := probe.CombinedOutput()
	if err != nil && ctx.Err() == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if tool == "sqlfluff" && strings.TrimSpace(line) == "ModuleNotFoundError: No module named 'sqlfluff'" ||
				tool == "jsonschema" && strings.HasSuffix(strings.TrimSpace(line), ": No module named jsonschema") {
				return missingTool(r.Runtime, "the "+tool+" Python package is unavailable")
			}
		}
	}
	return Rejection{}
}

func missingTool(runtime, detail string) Rejection {
	return Rejection{Cause: "missing_dependency", Message: fmt.Sprintf("%s in %s. Restore the dependency in the approved runtime and resubmit verification.", detail, runtime)}
}

func underCheckout(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

var makeJobs = regexp.MustCompile(`^-j[0-9]*$`)

func requiredTool(r Request) string {
	argv := r.Argv
	if len(argv) < 2 {
		return ""
	}
	if argv[0] == "make" && os.Getenv("MAKEFLAGS") == "" && os.Getenv("GNUMAKEFLAGS") == "" && os.Getenv("MAKEFILES") == "" {
		targets := argv[1:]
		if makeJobs.MatchString(targets[0]) {
			targets = targets[1:]
		}
		if len(targets) > 0 && (targets[0] == "check" || targets[0] == "check-adapters") &&
			!slices.ContainsFunc(targets, func(arg string) bool { return strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") }) &&
			caseLawRepo(r.Dir, "caselaw-corpus") && corpusAdapterCheck(r.Dir, targets[0]) {
			return "jsonschema"
		}
	}
	projects := nxLintProjects(argv)
	if len(projects) > 0 && caseLawRepo(r.Dir, "caselaw-project") &&
		slices.ContainsFunc(projects, func(project string) bool { return sqlfluffLint(r.Dir, project) }) {
		return "sqlfluff"
	}
	return ""
}

func corpusAdapterCheck(dir, target string) bool {
	const script = "libs/source-adapter-contracts/tools/validate-contracts.py"
	entries, err := os.ReadDir(dir)
	if err != nil || slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		return entry.Name() == "GNUmakefile" || entry.Name() == "makefile"
	}) {
		return false
	}
	makefile := localFile(dir, "Makefile")
	if !strings.Contains(makefile, "\ncheck-adapters:\n\tpython3 "+script+"\n") ||
		!strings.Contains(localFile(dir, script), "\nfrom jsonschema import Draft202012Validator, FormatChecker\n") {
		return false
	}
	// The actual validator can also import modules beside its script.
	if files, err := filepath.Glob(filepath.Join(dir, filepath.Dir(script), "jsonschema*")); err != nil || len(files) > 0 {
		return false
	}
	if target == "check-adapters" {
		return true
	}
	for _, line := range strings.Split(makefile, "\n") {
		if deps, ok := strings.CutPrefix(line, "check:"); ok && slices.Contains(strings.Fields(deps), "check-adapters") {
			return true
		}
	}
	return false
}

func nxLintProjects(argv []string) []string {
	// A cache hit needs no SQLFluff executable.
	if !slices.Contains(argv, "--skip-nx-cache") {
		return nil
	}
	if len(argv) < 4 || argv[0] != "pnpm" || argv[1] != "nx" {
		return nil
	}
	args := argv[2:]
	if len(args) >= 5 && slices.Equal(args[:4], []string{"run-many", "-t", "lint", "-p"}) {
		projects := args[4:]
		if i := slices.IndexFunc(projects, func(arg string) bool { return strings.HasPrefix(arg, "-") }); i >= 0 {
			if !nxOutputFlags(projects[i:], true) {
				return nil
			}
			projects = projects[:i]
		}
		return projects
	}
	if args[0] == "run" && nxOutputFlags(args[2:], false) {
		if project, ok := strings.CutSuffix(args[1], ":lint"); ok {
			return []string{project}
		}
	}
	return nil
}

func sqlfluffLint(dir, project string) bool {
	if project != "caselaw-billing-db" && project != "caselaw-platform-api-db" {
		return false
	}
	const script = "scripts/sqlfluff-lint-migrations.sh"
	projectDir := filepath.Join("apps", project)
	var config struct {
		Targets map[string]struct {
			Executor string
			Options  map[string]json.RawMessage
		}
	}
	if json.Unmarshal([]byte(localFile(dir, filepath.Join(projectDir, "project.json"))), &config) != nil {
		return false
	}
	lint := config.Targets["lint"]
	if lint.Executor != "nx:run-commands" || len(lint.Options) != 2 ||
		string(lint.Options["forwardAllArgs"]) != "false" ||
		string(lint.Options["command"]) != `"bash `+script+` {projectRoot}/src"` {
		return false
	}
	linter := localFile(dir, script)
	if !strings.Contains(linter, "mutable_globs=('R__*.sql'") || !strings.Contains(linter, `exec sqlfluff lint "${targets[@]}"`) {
		return false
	}
	for parent := filepath.Join(dir, projectDir); ; parent = filepath.Dir(parent) {
		if _, err := os.Lstat(filepath.Join(parent, "node_modules", ".bin", "sqlfluff")); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		if parent == filepath.Dir(parent) {
			break
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, projectDir, "src", "R__*.sql"))
	return err == nil && slices.ContainsFunc(files, func(file string) bool {
		info, err := os.Stat(file)
		return err == nil && info.Mode().IsRegular()
	})
}

func localFile(dir, path string) string {
	path = filepath.Join(dir, path)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return ""
	}
	return string(data)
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
