package testqueue

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"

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
	var e Entry
	if err := readJSON(path, &e); err != nil {
		return err
	}
	if err := e.Request.validate(); err != nil {
		return err
	}
	// The start marker goes down before anything executes. If the supervisor
	// dies afterward, status reports an interrupted test instead of rerunning.
	if err := os.WriteFile(filepath.Join(dir, "started"), nil, 0600); err != nil {
		return err
	}
	result := run(e, filepath.Join(dir, "output.log"), verifyRuntime)
	if err := writeJSON(filepath.Join(dir, "result.json"), result); err != nil {
		return err
	}
	slog.Info("test_queue.completed", "bead", e.Owner, "request", e.ID, "head", e.Head, "exit", result.Exit, "log", result.Log, "error", result.Error)
	return nil
}

func run(e Entry, log string, verifyRuntime func(string) error) Result {
	result := Result{Exit: -1, Log: log}
	out, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer out.Close()
	if e.Runtime != "" {
		if verifyRuntime == nil {
			result.Error = "no verifier for the saved test runtime"
			fmt.Fprintln(out, result.Error)
			return result
		}
		if err := verifyRuntime(e.Runtime); err != nil {
			result.Error = err.Error()
			fmt.Fprintln(out, err)
			return result
		}
	}
	if _, err := git.Repo(e.Dir).VerifyEffortHead(e.Owner, e.Head); err != nil {
		result.Error = err.Error()
		fmt.Fprintln(out, err)
		return result
	}
	argv := foreground(e.Argv)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = e.Dir, out, out
	err = cmd.Run()
	if head, headErr := git.Repo(e.Dir).Head("HEAD"); headErr != nil || head != e.Head {
		result.Error = "the effort revision changed while the test ran"
		fmt.Fprintln(out, result.Error)
		return result
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		result.Exit = 0
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		result.Exit = exit.ExitCode()
	default:
		result.Error = err.Error()
		fmt.Fprintln(out, err)
	}
	return result
}

// Project's helper uses a detached child for --full and --background. Its
// worker mode preserves the same planning/concurrency and waits for the actual
// suite, including its final `done: exit=` marker, under the supervisor.
func foreground(argv []string) []string {
	helper := argv[0]
	if len(argv) > 1 && (helper == "bash" || helper == "sh") {
		helper = argv[1]
	}
	if filepath.Base(helper) == "test-run.sh" && !slices.Contains(argv, "--worker") && (slices.Contains(argv, "--full") || slices.Contains(argv, "--background")) {
		return append(slices.Clone(argv), "--worker")
	}
	return argv
}
