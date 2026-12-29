// Package projecttest supplies disposable fixtures for native project guidance tests.
package projecttest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/contract"
)

// ClaudeRecording captures the native CLI boundary for one invocation.
type ClaudeRecording string

// RecordClaude puts a recording Claude executable on PATH for this subtest.
func RecordClaude(t *testing.T) ClaudeRecording {
	t.Helper()
	bin := t.TempDir()
	record := filepath.Join(bin, "invocation")
	script := `#!/bin/sh
set -eu
printf '%s\000' "$(pwd -P)" "$@" > "$MUGI_TEST_CLAUDE_INVOCATION"
printf '%s\n' '{"result":"fixture recorded invocation"}'
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("MUGI_TEST_CLAUDE_INVOCATION", record)
	return ClaudeRecording(record)
}

// Check verifies the standard AFK arguments followed by any test-specific flags.
func (record ClaudeRecording) Check(t *testing.T, result contract.Result, err error, dir string, inv contract.Invocation, extraArgs ...string) {
	t.Helper()
	if err != nil || result.Output != "fixture recorded invocation" {
		t.Fatalf("recording Claude fixture: result %q, error %v", result.Output, err)
	}
	data, err := os.ReadFile(string(record))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		dir, "-p", inv.Prompt, "--output-format", "json",
		"--permission-mode", "acceptEdits",
		"--allowedTools", "Read,Grep,Glob,Bash,Write,Edit", "--settings", `{"crossSessionInbound":"accept"}`,
		"--session-id", inv.SessionID,
	}
	want = append(want, extraArgs...)
	if got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"); !slices.Equal(got, want) {
		t.Fatalf("fixture recorded cwd and arguments %q, want %q", got, want)
	}
}
