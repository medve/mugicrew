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
