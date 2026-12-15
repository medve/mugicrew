package testqueue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"jayulabs.org/mugicrew/git"
)

const WorkerVerb = "test-queue-worker"

func (q Queue) readStatus(e *Entry) error {
	resultPath := q.path(e.ID, "result.json")
	var result Result
	switch err := readJSON(resultPath, &result); {
	case err == nil:
		e.Status, e.Result = Done, &result
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	lock, err := acquire(q.path(e.ID, "run.lock"), syscall.LOCK_EX|syscall.LOCK_NB, false)
	switch {
	case errors.Is(err, syscall.EWOULDBLOCK):
		e.Status = Running
		data, readErr := os.ReadFile(q.path(e.ID, "run.lock"))
		if readErr != nil {
			return readErr
		}
		if len(data) == 1 {
			e.fixture = data[0]
		}
		return nil
	case errors.Is(err, fs.ErrNotExist):
		e.Status = Queued
		return nil
	case err != nil:
		return err
	}
	defer lock.Close()
	// The supervisor may have finished between the first read and the probe.
	switch err := readJSON(resultPath, &result); {
	case err == nil:
		e.Status, e.Result = Done, &result
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if _, err := os.Stat(q.path(e.ID, "started")); errors.Is(err, fs.ErrNotExist) {
		e.Status = Queued
	} else if err != nil {
		return err
	} else {
		e.Status = Done
		e.Result = &Result{Exit: -1, Log: q.path(e.ID, "output.log"), Error: "test supervisor stopped before recording an exit"}
	}
	return nil
}

func (q Queue) start(e Entry, executable string) error {
	lock, err := acquire(q.path(e.ID, "run.lock"), syscall.LOCK_EX|syscall.LOCK_NB, true)
	if err != nil {
		return err
	}
	// Close this copy without unlocking: the child inherits the same open file
	// description, and holds the lock until it has written the exit receipt.
	defer lock.Close()
	// An adopting poller may have different environment overrides. Keep only
	// the admission decision in the existing lock, never the environment.
	if _, err := lock.WriteAt([]byte{e.fixture}, 0); err != nil {
		return err
	}
	cmd := exec.Command(executable, WorkerVerb, q.path(e.ID, "request.json"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{lock}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start test supervisor: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// RunWorker executes a single saved request while holding the inherited lock.
// The loop may exit or adopt a different binary while this process runs.
func RunWorker(path string, verifyRuntime func(string) error) error {
	lock := os.NewFile(3, "test-queue run lock")
	defer lock.Close()
	dir := filepath.Dir(path)
	info, err := lock.Stat()
	if err != nil {
		return fmt.Errorf("missing test supervisor lock: %w", err)
	}
	registered, err := os.Stat(filepath.Join(dir, "run.lock"))
	if err != nil || !os.SameFile(info, registered) {
		return errors.New("test supervisor inherited the wrong run lock")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	// The start marker goes down before anything executes. If the supervisor
	// dies afterward, status reports an interrupted test instead of rerunning.
	mark, err := os.OpenFile(filepath.Join(dir, "started"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := mark.Close(); err != nil {
		return err
	}
	var metrics runMetrics
	e, result := run(path, filepath.Join(dir, "output.log"), verifyRuntime, &metrics)
	if err := writeJSON(filepath.Join(dir, "result.json"), result); err != nil {
		return err
	}
	attrs := []any{"process_started", metrics.wall > 0, "bead", e.Owner, "request", filepath.Base(dir), "head", e.Head, "exit", result.Exit, "log", result.Log, "error", result.Error}
	var claim [1]byte
	if _, err := lock.ReadAt(claim[:], 0); err == nil {
		if name := map[byte]string{sharedFixture: "shared", independent: "independent", broadSuite: "broad", ciShell: "ci-shell"}[claim[0]]; name != "" {
			attrs = append(attrs, "fixture", name)
		}
	}
	slog.Info("test_queue.completed", append(attrs, metrics.attrs(e.Argv, result.Log)...)...)
	return nil
}

func run(path, log string, verifyRuntime func(string) error, metrics *runMetrics) (Entry, Result) {
	var e Entry
	result := Result{Exit: -1, Log: log}
	out, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		result.Error = err.Error()
		return e, result
	}
	defer out.Close()
	if err := readJSON(path, &e); err == nil {
		finish := observeServices(e)
		result.Exit, err = runCommand(e, path, out, verifyRuntime, metrics)
		if progress := finish(); err == nil && result.Exit > 0 && progress != nil {
			result.Services = progress
			fmt.Fprintf(out, "\nService exits before failure: %v. Failed or unrun: %v. Full gate pending.\n", progress.Completed, progress.Remaining)
		}
		if err == nil {
			result.CorpusDB = result.Exit == 0 && fullCorpusDB(e.Request)
			return e, result
		}
		result.Error = err.Error()
	} else {
		result.Error = err.Error()
	}
	fmt.Fprintln(out, result.Error)
	return e, result
}

// Only attest a direct, unfiltered repository gate. Older receipts carry
// no attestation. Never infer success from a command signature or log text.
func fullCorpusDB(r Request) bool {
	if r.Runtime != "caselaw-workspace" || !slices.Equal(r.Argv, []string{"make", "test-db"}) {
		return false
	}
	for _, key := range []string{"PGTAP_FILES", "PGTAP_TEST_PATHS", "MAKEFLAGS", "MFLAGS", "GNUMAKEFLAGS", "MAKEFILES", "COMPOSE_FILE"} {
		if os.Getenv(key) != "" {
			return false
		}
	}
	return caseLawRepo(r.Dir, "caselaw-corpus")
}

func runCommand(e Entry, path string, out *os.File, verifyRuntime func(string) error, metrics *runMetrics) (int, error) {
	if err := e.Request.validate(); err != nil {
		return -1, err
	}
	if filepath.Base(path) != "request.json" || e.ID != filepath.Base(filepath.Dir(path)) || e.ID != e.Request.id() {
		return -1, errors.New("saved test request does not match its queue identity")
	}
	if verifyRuntime == nil {
		return -1, errors.New("no verifier for the saved test runtime")
	}
	if err := verifyRuntime(e.Runtime); err != nil {
		return -1, err
	}
	if _, err := git.Repo(e.Dir).VerifyEffortHead(e.Owner, e.Head); err != nil {
		return -1, err
	}
	if gateOverlap(e.Argv) {
		return -1, errors.New("Billing Gate test and test-race share an inherited integration database. Submit separately or use --parallel=1")
	}
	argv, err := foreground(e.Argv, e.Dir)
	if err != nil {
		return -1, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = e.Dir, out, out
	if e.Plan != nil {
		// test-run overwrites nested logs on retry. Keep them with this attempt.
		cmd.Env = append(cmd.Environ(), "TEST_RUN_LOG_DIR="+filepath.Join(filepath.Dir(path), "project"))
	}
	ciRuntime := slices.Contains(e.Argv, "scripts/ci/ci-runtime.bats") && projectShell(e.Request)
	if ciRuntime || e.Plan != nil && e.Plan.Nx {
		if err := prepareNx(e.Dir, out, ciRuntime); err != nil {
			return -1, fmt.Errorf("Project dependencies: %w", err)
		}
		if _, err := git.Repo(e.Dir).VerifyEffortHead(e.Owner, e.Head); err != nil {
			return -1, err
		}
	}
	preserveBaselineArchiveModes(cmd, argv)
	e.configurePlatform(cmd)
	cleanup := armFixtures(e, filepath.Dir(path), localDocker)
	defer cleanup()
	err = metrics.run(cmd)
	if head, headErr := git.Repo(e.Dir).Head("HEAD"); headErr != nil || head != e.Head {
		return -1, errors.New("the effort revision changed while the test ran")
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), nil
	default:
		return -1, err
	}
}

// Follow Project's worktree-setup dependency rule without linking .env or
// certificates. This runs only for a pending job, after runtime and HEAD checks.
func prepareNx(dir string, out *os.File, ciRuntime bool) error {
	common, err := git.CommonDirOf(dir)
	if err != nil {
		return err
	}
	main := filepath.Dir(common)
	if main == dir {
		return errors.New("expected a linked Project worktree")
	}
	source := os.Getenv("CASELAW_WORKTREE_DEPENDENCIES_FROM")
	if source == "" {
		source = main
	} else if other, err := git.CommonDirOf(source); err != nil || common != other || !filepath.IsAbs(source) {
		return errors.New("invalid Project dependency source")
	}
	lock, err := os.ReadFile(filepath.Join(dir, "pnpm-lock.yaml"))
	if err != nil {
		return err
	}
	original, err := os.ReadFile(filepath.Join(source, "pnpm-lock.yaml"))
	if err != nil {
		return err
	}
	same := bytes.Equal(lock, original)
	if !same && source != main {
		return errors.New("explicit dependency source lockfile differs")
	}
	modules := filepath.Join(dir, "node_modules")
	target := filepath.Join(source, "node_modules")
	info, err := os.Lstat(modules)
	if errors.Is(err, fs.ErrNotExist) && same {
		if _, err := os.Stat(target); err == nil {
			if err = os.Symlink(target, modules); err != nil {
				return err
			}
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Project sets verifyDepsBeforeRun=error. A matching lock and an
	// executable alone cannot prove that pnpm accepts the installation.
	ready := func() bool {
		if ciRuntime {
			// The nx-container Bats case reads this package directly.
			matches, _ := filepath.Glob(filepath.Join(modules, ".pnpm/@nx-tools+container-metadata@*/node_modules/@nx-tools/container-metadata/dist/lib/meta.js"))
			if len(matches) == 0 {
				return false
			}
		}
		f, err := os.Stat(filepath.Join(modules, ".bin/nx"))
		if err != nil || !f.Mode().IsRegular() || f.Mode().Perm()&0111 == 0 {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		check := exec.CommandContext(ctx, "pnpm", "exec", "true")
		check.Dir = dir
		if err := check.Run(); err != nil {
			fmt.Fprintln(out, "Project dependency verification failed (pnpm exec true).")
			return false
		}
		return true
	}
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(modules)
		if err != nil || link != target {
			return errors.New("unexpected Project dependency link")
		}
	}
	if (same || info != nil && info.IsDir()) && ready() {
		return nil
	}
	if source != main {
		return errors.New("explicit dependency source is not ready")
	}
	fmt.Fprintln(out, "Project dependencies absent or stale. Refreshing this worktree.")
	argv := ProjectSetup()
	setup := exec.Command(argv[0], argv[1:]...)
	setup.Dir, setup.Stdout, setup.Stderr = dir, out, out
	if err := setup.Run(); err != nil {
		return fmt.Errorf("worktree-refresh failed: %w", err)
	}
	if !ready() {
		return errors.New("Nx or pnpm dependency verification failed after refresh")
	}
	return nil
}

func (e Entry) configurePlatform(cmd *exec.Cmd) {
	if name := e.platformProject(); name != "" {
		env := slices.DeleteFunc(cmd.Environ(), func(v string) bool { return strings.HasPrefix(v, "HOST_PROJECT_PATH=") })
		cmd.Env = append(env, "E2E_COMPOSE_PROJECT_NAME="+name, "CASELAW_API_DB_E2E_IMAGE_PREFIX="+name)
	}
}

// Project extracts its tracked baseline into a private temporary directory.
// Preserve the archive modes so Docker COPY leaves bootstrap SQL readable by
// the image's non-root Postgres user even under a restrictive worker umask.
func preserveBaselineArchiveModes(cmd *exec.Cmd, argv []string) {
	if _, configured := os.LookupEnv("TAR_OPTIONS"); configured {
		return
	}
	a := argv[helperPrefix(argv):]
	start, end, base := projectFiles(a, cmd.Dir)
	if base == "" {
		return
	}
	hasPlatformSQL := false
	for _, file := range a[start:end] {
		// Project combines TypeScript and pgTAP in the same baseline archive.
		if filepath.IsLocal(file) && !strings.HasPrefix(file, "-") && strings.HasSuffix(file, ".ts") {
			continue
		}
		dir, name := filepath.Split(strings.TrimPrefix(file, "./"))
		if !sqlFile.MatchString(name) {
			return
		}
		switch dir {
		case "apps/caselaw-platform-api-db-e2e/src/", "apps/caselaw-platform-api-db/src/":
			hasPlatformSQL = true
		case "apps/caselaw-billing-db/src/":
		default:
			return
		}
	}
	if hasPlatformSQL && caseLawRepo(cmd.Dir, "caselaw-project") {
		cmd.Env = append(cmd.Environ(), "TAR_OPTIONS=--same-permissions")
	}
}

// Project's helper uses a detached child for --full and --background. Its
// worker mode preserves the same planning/concurrency and waits for the actual
// suite, including its final `done: exit=` marker, under the supervisor.
func foreground(argv []string, dir string) ([]string, error) {
	helper, err := testHelperIndex(argv)
	if err != nil {
		return nil, err
	}
	if helper < 0 {
		return argv, nil
	}
	checkout := helper + 1
	if len(argv) <= checkout || argv[checkout] == "" {
		return nil, errors.New("test-run.sh requires the retained checkout as its first argument")
	}
	path := argv[checkout]
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	requested, requestErr := os.Stat(path)
	retained, retainedErr := os.Stat(dir)
	if requestErr != nil || retainedErr != nil || !os.SameFile(requested, retained) {
		return nil, errors.New("test-run.sh checkout does not match the retained checkout")
	}
	args := slices.Clone(argv)
	args[checkout] = dir
	if !slices.Contains(args, "--worker") && (slices.Contains(args, "--full") || slices.Contains(args, "--background")) {
		args = append(args, "--worker")
	}
	return args, nil
}

func testHelperIndex(argv []string) (int, error) {
	tool := filepath.Base(argv[0])
	start := helperPrefix(argv)
	command := argv[start:]
	switch filepath.Base(command[0]) {
	case "test-run.sh":
		return start, nil
	case "bash", "sh":
		if i := shellScriptIndex(command); i < len(command) && filepath.Base(command[i]) == "test-run.sh" {
			return start + i, nil
		}
	}
	if (tool == "env" || tool == "bash" || tool == "sh") &&
		slices.ContainsFunc(argv[1:], func(arg string) bool { return strings.Contains(arg, "test-run.sh") }) {
		return -1, errors.New("invoke test-run.sh directly or via Bash/sh with the retained checkout as its first argument. Use env TEST_RUN_BASE_SERIAL=1 or env -u HOST_PROJECT_PATH E2E_COMPOSE_PROJECT_NAME=amw-<stage>-pgtap")
	}
	return -1, nil
}

// Bind direct Bash and sh invocations with the usual execution flags. Other
// helper forms can suppress execution or leave the checkout unbound.
func shellScriptIndex(argv []string) int {
	for i := 1; i < len(argv); i++ {
		switch arg := argv[i]; {
		case arg == "--":
			return i + 1
		case arg == "--noprofile" || arg == "--norc":
			continue
		case strings.HasPrefix(arg, "-"):
			flags := arg[1:]
			if flags == "" {
				return len(argv)
			}
			if strings.HasSuffix(flags, "o") {
				if i+1 >= len(argv) || argv[i+1] != "pipefail" {
					return len(argv)
				}
				flags = strings.TrimSuffix(flags, "o")
				i++
			}
			if strings.Trim(flags, "eux") != "" {
				return len(argv)
			}
		default:
			return i
		}
	}
	return len(argv)
}
