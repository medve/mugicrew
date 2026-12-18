package codex

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"jayulabs.org/mugicrew/contract"
)

func TestRetryStart(t *testing.T) {
	orig := waitBeforeStartRetry
	t.Cleanup(func() { waitBeforeStartRetry = orig })
	startErr := &os.PathError{Op: "fork/exec", Path: "codex", Err: syscall.EAGAIN}
	holdErr := errors.New("claim paused during backoff")
	for _, tc := range []struct {
		name    string
		fail    error
		guard   error
		calls   int
		retries int
	}{
		{"exhaustion", startErr, nil, 3, 2},
		{"guard stops", startErr, holdErr, 1, 1},
		{"generic exit", &exec.ExitError{}, nil, 1, 0},
		{"routing timeout text", errors.New("account/read failed: workspace routing discovery timed out (code -32603)"), nil, 1, 0},
		{"permanent launch error", &os.PathError{Op: "fork/exec", Path: "codex", Err: syscall.EACCES}, nil, 1, 0},
		{"unrelated operation", &os.PathError{Op: "read", Path: "codex", Err: syscall.EAGAIN}, nil, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts, waits, guards := 0, 0, 0
			waitBeforeStartRetry = func(time.Duration) { waits++ }
			err := RetryStart(func() error {
				attempts++
				return tc.fail
			}, func() error {
				guards++
				return tc.guard
			})
			if attempts != tc.calls || waits != tc.retries || guards != tc.retries ||
				!errors.Is(err, tc.fail) || (tc.guard != nil && !errors.Is(err, tc.guard)) {
				t.Fatalf("attempts=%d waits=%d guards=%d err=%v", attempts, waits, guards, err)
			}
		})
	}
}

func TestRetryInteractiveStartRequiresNewBootstrapFailure(t *testing.T) {
	const warning = "Warning: -c/--config is deprecated for approvals_reviewer, model_reasoning_effort. Save defaults in config.toml.\n"
	const diagnostic = "Error: account/read failed: account/read failed: workspace routing discovery timed out (code -32603)\n"
	const priorDiagnostic = "Error: account/read failed during TUI bootstrap: account/read failed: workspace routing discovery timed out (code -32603)\n"
	exit := exec.Command("sh", "-c", "exit 1").Run()
	otherExit := exec.Command("sh", "-c", "exit 2").Run()
	originalWait := waitBeforeStartRetry
	t.Cleanup(func() { waitBeforeStartRetry = originalWait })
	for _, tc := range []struct {
		name, before, output         string
		unavailable, changed, failed bool
		exit                         error
		calls, guards                int
	}{
		{name: "current release", output: diagnostic, exit: exit, calls: 2, guards: 1},
		{name: "CLI 0.179.0", output: warning + diagnostic, exit: exit, calls: 2, guards: 1},
		{name: "CLI 0.179.0 exhausted", output: warning + diagnostic, exit: exit, failed: true, calls: 3, guards: 2},
		{name: "unknown warning", output: "Warning: different config\n" + diagnostic, exit: exit, calls: 1},
		{name: "extra output", output: warning + diagnostic + "turn started\n", exit: exit, calls: 1},
		{name: "stale warning and timeout", before: warning + diagnostic, exit: exit, calls: 1},
		{name: "previous release", output: priorDiagnostic, exit: exit, calls: 2, guards: 1},
		{name: "exhaustion", output: diagnostic, exit: exit, failed: true, calls: 3, guards: 2},
		{name: "stale diagnostic", before: diagnostic, exit: exit, calls: 1},
		{name: "post-start output", output: "turn started\n" + diagnostic, exit: exit, calls: 1},
		{name: "changed during guard", output: diagnostic, exit: exit, calls: 1, guards: 1},
		{name: "other exit status", output: diagnostic, exit: otherExit, calls: 1},
		{name: "missing pane", output: diagnostic, exit: exit, unavailable: true, calls: 1},
		{name: "pane changed during wait", output: diagnostic, exit: exit, changed: true, calls: 1},
		{name: "unrelated account error", output: "Error: account/read failed: authorization was declined (code -32603)", exit: exit, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane, calls, guards := tc.before, 0, 0
			waitBeforeStartRetry = func(time.Duration) {
				if tc.changed {
					pane += "opened by human\n"
				}
			}
			result := RetryInteractiveStart(func() error {
				calls++
				if calls == 1 || tc.failed {
					pane += tc.output
					return tc.exit
				}
				return nil
			}, func() error {
				guards++
				if tc.name == "changed during guard" {
					pane += "new activity\n"
				}
				return nil
			}, func() (string, bool) { return pane, !tc.unavailable })
			if calls != tc.calls || guards != tc.guards || (result == nil) != (tc.calls == 2) {
				t.Fatalf("calls=%d guards=%d err=%v, want %d and %d", calls, guards, result, tc.calls, tc.guards)
			}
		})
	}
}

func TestRunRetriesBusyExecutableBeforeSendingPrompt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux ETXTBSY for a script kept open for writing")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	script := `#!/bin/sh
read -r prompt
test "$prompt" = "original prompt" || exit 4
printf '%s\n' '{"type":"thread.started","thread_id":"native"}' '{"type":"turn.completed"}'
`
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	orig := waitBeforeStartRetry
	t.Cleanup(func() { waitBeforeStartRetry = orig })
	waitBeforeStartRetry = func(time.Duration) { _ = f.Close() }
	t.Chdir(t.TempDir()) // no instruction probes before the test launch
	started, guarded := 0, 0
	b := Backend{Env: map[string]string{"PATH": dir}}
	res, err := b.Run(nil, contract.Invocation{
		Prompt:  "original prompt",
		OnStart: func(int) { started++ },
		BeforeStartRetry: func() error {
			guarded++
			return nil
		},
	})
	if err != nil || res.ProviderSessionID != "native" || started != 1 || guarded != 1 {
		t.Fatalf("result=%+v err=%v started=%d guarded=%d", res, err, started, guarded)
	}
}
