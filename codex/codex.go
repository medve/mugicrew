// Package codex adapts the native Codex CLI to the Crew's agent contract.
package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
)

type Backend struct {
	Model string
	Env   map[string]string
}

var _ contract.Harness = (*Backend)(nil)

const legacyInstructions = "project_doc_fallback_filenames=[\"CLAUDE.md\"]"
const notes = "\n\nFor this Codex run, keep the repository's native AGENTS.md instructions. Also read applicable CLAUDE.md and scoped .claude/rules instructions in the current workspace where present; do not treat provider-specific hooks as installed. If this harness has no Read tool, use a single read-only cat on the exact Crew doc path instead of the Claude-specific Read instruction.\n"

func (b *Backend) options(readOnly bool) []string {
	sandbox := "workspace-write"
	if readOnly {
		sandbox = "read-only"
	}
	args := []string{"--sandbox", sandbox, "-c", legacyInstructions}
	if b.Model != "" {
		args = append(args, "--model", b.Model)
	}
	return args
}

// Keep the default non-escalating. An explicitly opted-in write profile can
// use Codex's normal per-request automatic reviewer, not bypass the sandbox.
func (b *Backend) runArgs(readOnly bool) []string {
	args := []string{"exec", "--json", "--color", "never"}
	opts := b.options(readOnly)
	if !readOnly && b.Env["MUGICREW_CODEX_APPROVE_FOR_ME"] == "1" {
		args = append(args, "--approve-for-me", "-c", "approval_policy=\"on-request\"")
		// --approve-for-me already selects workspace-write; Codex rejects --sandbox with it.
		opts = opts[2:]
	} else {
		args = append(args, "-c", "approval_policy=\"never\"")
	}
	return append(args, opts...)
}

func (b *Backend) Run(_ contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	args := b.runArgs(inv.ReadOnly)
	cmd := exec.Command("codex", append(args, "-")...)
	cmd.Env = os.Environ()
	for k, v := range b.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = strings.NewReader(inv.Prompt + notes)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr := &tailBuffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		exit, signal := eventlog.Exit(err)
		return contract.Result{SessionID: inv.SessionID, Exit: exit, Signal: signal}, fmt.Errorf("start codex exec: %w", err)
	}
	res, parseErr := parse(stdout)
	// Drain even if a malformed/oversized line stopped the decoder.
	_, _ = io.Copy(io.Discard, stdout)
	runErr := cmd.Wait()
	res.SessionID = inv.SessionID
	res.Exit, res.Signal = eventlog.Exit(runErr)
	res.Stderr = strings.ToValidUTF8(string(stderr.buf), "")
	if runErr != nil {
		runErr = fmt.Errorf("codex exec: %w", runErr)
	}
	return res, errors.Join(runErr, parseErr)
}

func (b *Backend) LaunchCommand(inv contract.Invocation) (contract.LaunchCommand, error) {
	argv := append([]string{"codex"}, b.options(inv.ReadOnly)...)
	return contract.AgentCommand{Argv: append(argv, "--", inv.Prompt+notes), Env: b.Env}, nil
}

func (b *Backend) ResumeCommand(id string, readOnly bool) (contract.AgentCommand, error) {
	if id == "" {
		return contract.AgentCommand{}, errors.New("Codex assigns its own session ID. Run codex resume from this worktree to recover the interactive session.")
	}
	argv := append([]string{"codex", "resume"}, b.options(readOnly)...)
	return contract.AgentCommand{Argv: append(argv, "--", id), SessionID: id, Env: b.Env}, nil
}

type tailBuffer struct{ buf []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	const max = 4096
	if len(p) >= max {
		b.buf = append(b.buf[:0], p[len(p)-max:]...)
	} else {
		if over := len(b.buf) + len(p) - max; over > 0 {
			copy(b.buf, b.buf[over:])
			b.buf = b.buf[:len(b.buf)-over]
		}
		b.buf = append(b.buf, p...)
	}
	return len(p), nil
}
func summaryText(s string) string {
	if len(s) > 1024 {
		s = s[:1024]
	}
	return strings.ToValidUTF8(s, "")
}

func parse(r io.Reader) (contract.Result, error) {
	var res contract.Result
	var complete bool
	var terminalError string
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var event struct {
			Type     string
			ThreadID string `json:"thread_id"`
			Message  string
			Error    struct{ Message string }
			Item     struct{ Type, Text string }
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return res, fmt.Errorf("decode codex JSONL: %w", err)
		}
		switch event.Type {
		case "thread.started":
			res.ProviderSessionID = event.ThreadID
		case "item.completed":
			if event.Item.Type == "agent_message" {
				res.Output = event.Item.Text
			}
		case "turn.completed":
			complete = true
		case "error":
			terminalError = summaryText(event.Message)
		case "turn.failed":
			terminalError = summaryText(event.Error.Message)
			if terminalError == "" {
				terminalError = "Codex reported a failed turn"
			}
			res.Summary.IsError = true
		}
	}
	res.Summary.Result = summaryText(res.Output)
	if err := scanner.Err(); err != nil {
		return res, fmt.Errorf("read codex JSONL: %w", err)
	}
	if res.Summary.IsError || !complete {
		res.Summary.IsError = true
		if terminalError == "" {
			terminalError = "Codex exited without a completed turn"
		}
		res.Summary.TerminalReason = terminalError
		return res, fmt.Errorf("codex exec: %s", terminalError)
	}
	return res, nil
}
