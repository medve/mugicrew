package bd

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"testing"
	"time"
)

const graphReadTimeout = "[mysql] 2026/12/12 11:25:12 packets.go:58 read tcp 127.0.0.1:1234->127.0.0.1:41655: i/o timeout\nError: query error: invalid connection"

// exitErr fakes a failed bd exec whose stderr is folded into the text, as runOnce does.
func exitErr(stderr string) error {
	return fmt.Errorf("bd x: %w: %s", &exec.ExitError{Stderr: []byte(stderr)}, stderr)
}

func TestRunInRetry(t *testing.T) {
	var slept []time.Duration
	sleep = func(d time.Duration) { slept = append(slept, d) }
	orig := runOnce
	defer func() { runOnce, sleep = orig, time.Sleep }()

	tests := []struct {
		name      string
		fail      error // returned for the first failures attempts
		failures  int
		wantCalls int
		wantErr   bool
	}{
		{"1213", exitErr("Error 1213 (40001): serialization failure"), 2, 3, false},
		{"already exists", exitErr("already exists"), 1, 2, false},
		{"connection refused", exitErr("dial: connection refused"), 1, 2, false},
		{"breaker", exitErr("circuit breaker is open"), 2, 3, false},
		{"indeterminate+1213", exitErr("1213 (40001) indeterminate"), 1, 1, true},
		{"stage and commit", exitErr("stage and commit after regular SQL commit"), 1, 1, true},
		{"other exit", exitErr("exit status 13"), 1, 1, true},
		{"non-exit", errors.New("bd: not found"), 1, 1, true},
		{"persistent", exitErr("1213 (40001)"), 99, 3, true},
		{"graph timeout on other command", exitErr(graphReadTimeout), 1, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls, slept = 0, nil
			runOnce = func(string, ...string) (string, error) {
				calls++
				if calls <= tt.failures {
					return "", tt.fail
				}
				return "ok", nil
			}
			out, err := runIn("", "show")
			if calls != tt.wantCalls || (err != nil) != tt.wantErr {
				t.Fatalf("calls=%d err=%v, want calls=%d err=%v", calls, err, tt.wantCalls, tt.wantErr)
			}
			if err != nil && err != tt.fail {
				t.Fatalf("last error changed: %v", err)
			}
			if err == nil && out != "ok" {
				t.Fatalf("out=%q", out)
			}
			if len(slept) != tt.wantCalls-1 {
				t.Fatalf("slept %d times, want %d", len(slept), tt.wantCalls-1)
			}
		})
	}
}

var calls int

func TestGraphIdentityReadStartupRetry(t *testing.T) {
	marker(t, testGraphRoot)
	origRun, origSleep := runOnce, sleep
	t.Cleanup(func() { runOnce, sleep = origRun, origSleep })
	sleep = func(time.Duration) {}
	for _, tc := range []struct {
		name      string
		query     string
		fail      error
		failures  int
		wantCalls int
	}{
		{"transient linear", linearGraphRootSQL(testGraphRoot), exitErr(graphReadTimeout), 1, 2},
		{"persistent linear", linearGraphRootSQL(testGraphRoot), exitErr(graphReadTimeout), 3, 3},
		{"transient all branches", graphRootSQL, exitErr(graphReadTimeout), 1, 2},
		{"persistent all branches", graphRootSQL, exitErr(graphReadTimeout), 3, 3},
		{"ambiguous", linearGraphRootSQL(testGraphRoot), exitErr(graphReadTimeout + "\nindeterminate"), 1, 1},
		{"different error", linearGraphRootSQL(testGraphRoot), exitErr("Error: query error: invalid connection"), 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			runOnce = func(_ string, args ...string) (string, error) {
				if tc.query == graphRootSQL && slices.Equal(args, []string{"sql", "--csv", linearGraphRootSQL(testGraphRoot)}) && calls == 0 {
					return "commit_hash\n", nil
				}
				if !slices.Equal(args, []string{"sql", "--csv", tc.query}) {
					t.Fatalf("unexpected args: %q", args)
				}
				calls++
				if calls <= tc.failures {
					return "", tc.fail
				}
				return "commit_hash\n" + testGraphRoot + "\n", nil
			}
			root, err := readGraphRoot()
			if calls != tc.wantCalls || (err != nil) != (tc.failures >= tc.wantCalls) ||
				(err == nil && root != testGraphRoot) || (err != nil && !errors.Is(err, tc.fail)) {
				t.Fatalf("root=%q err=%v calls=%d, want %d calls", root, err, calls, tc.wantCalls)
			}
		})
	}
}

func TestRunBatchRetry(t *testing.T) {
	sleep = func(time.Duration) {}
	orig := runBatchOnce
	defer func() { runBatchOnce, sleep = orig, time.Sleep }()

	tests := []struct {
		name      string
		fail      error
		failures  int
		wantCalls int
		wantErr   bool
	}{
		{"1213", exitErr("Error 1213 (40001): serialization failure"), 2, 3, false},
		{"already exists", exitErr("already exists"), 1, 2, false},
		{"connection refused", exitErr("dial: connection refused"), 1, 2, false},
		{"breaker", exitErr("circuit breaker is open"), 2, 3, false},
		{"indeterminate+1213", exitErr("1213 (40001) indeterminate"), 1, 1, true},
		{"stage and commit", exitErr("stage and commit after regular SQL commit"), 1, 1, true},
		{"other exit", exitErr("exit status 13"), 1, 1, true},
		{"non-exit", errors.New("bd: not found"), 1, 1, true},
		{"persistent", exitErr("1213 (40001)"), 99, 3, true},
		{"graph timeout on batch", exitErr(graphReadTimeout), 1, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var scripts []string
			runBatchOnce = func(script string) error {
				scripts = append(scripts, script)
				if len(scripts) <= tt.failures {
					return tt.fail
				}
				return nil
			}
			err := runBatch("open mc-a\n")
			if len(scripts) != tt.wantCalls || (err != nil) != tt.wantErr {
				t.Fatalf("calls=%d err=%v, want calls=%d err=%v", len(scripts), err, tt.wantCalls, tt.wantErr)
			}
			if err != nil && err != tt.fail {
				t.Fatalf("last error changed: %v", err)
			}
			for _, s := range scripts {
				if s != "open mc-a\n" {
					t.Fatalf("replayed script %q differs", s)
				}
			}
		})
	}
}
