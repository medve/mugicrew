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
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
)

type Backend struct {
	Model string
	Env   map[string]string
}

var _ contract.Harness = (*Backend)(nil)

// HostIntegratesResearch keeps publication outside the agent sandbox.
func (*Backend) HostIntegratesResearch() bool { return true }

const legacyInstructions = "project_doc_fallback_filenames=[\"CLAUDE.md\"]"
const notes = "\n\nFor this Codex run, keep the repository's native AGENTS.md instructions. A plain Markdown link to CLAUDE.md is a reference, not an instruction to import it. Follow explicit instructions to read additional guidance. Also read applicable scoped .claude/rules instructions in the current workspace where present; do not treat provider-specific hooks as installed. If this harness has no Read tool, use a single read-only cat on the exact Crew doc path instead of the Claude-specific Read instruction.\n"

type launchOptions struct {
	sandbox    string
	model      string
	autoReview bool
	overrides  []string
}

func (b *Backend) options(readOnly bool) launchOptions {
	sandbox := "workspace-write"
	if readOnly {
		sandbox = "read-only"
	}
	return launchOptions{sandbox: sandbox, model: b.Model, overrides: []string{legacyInstructions}}
}

func (o launchOptions) launchArgs() []string {
	var args []string
	if o.autoReview {
		// --approve-for-me selects workspace-write and conflicts with --sandbox.
		args = append(args, "--approve-for-me")
	} else if o.sandbox != "" {
		args = append(args, "--sandbox", o.sandbox)
	}
	if o.model != "" {
		args = append(args, "--model", o.model)
	}
	return append(args, configArgs(o.overrides)...)
}

// The probes accept these launch flags as config overrides.
func (o launchOptions) probeArgs() []string {
	args := configArgs(o.overrides)
	if o.sandbox != "" {
		args = append(args, "-c", "sandbox_mode="+strconv.Quote(o.sandbox))
	}
	if o.model != "" {
		args = append(args, "-c", "model="+strconv.Quote(o.model))
	}
	if o.autoReview {
		args = append(args, "-c", `approvals_reviewer="auto_review"`)
	}
	return args
}

func configArgs(overrides []string) []string {
	args := make([]string, 0, 2*len(overrides))
	for _, override := range overrides {
		args = append(args, "-c", override)
	}
	return args
}

// Keep the default non-escalating. An explicitly opted-in write profile can
// use Codex's normal per-request automatic reviewer, not bypass the sandbox.
func (b *Backend) runOptions(readOnly bool) launchOptions {
	opts := b.options(readOnly)
	opts.autoReview = !readOnly && b.Env["MUGICREW_CODEX_APPROVE_FOR_ME"] == "1"
	policy := "never"
	if opts.autoReview {
		policy = "on-request"
	}
	opts.overrides = append(opts.overrides, "approval_policy="+strconv.Quote(policy))
	return opts
}

func (b *Backend) Run(_ contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	options, err := b.socketProfile(b.runOptions(inv.ReadOnly))
	if err != nil {
		return contract.Result{SessionID: inv.SessionID, Exit: -1}, err
	}
	if !inv.ReadOnly && b.Env[containerRuntimeEnv] == "" && b.Env["MUGICREW_CODEX_BEADS_SOCKET"] != "" {
		if cfg := b.effortGitProfile(inv.BeadID); cfg != "" {
			options.overrides = append(options.overrides, cfg)
		}
	}
	exe, err := b.executableIn(".")
	if err != nil {
		return contract.Result{SessionID: inv.SessionID, Exit: -1}, fmt.Errorf("start codex exec: %w", err)
	}
	args := append([]string{"exec", "--json", "--color", "never"}, options.launchArgs()...)
	loader := instructionLoader{cwd: ".", exe: exe, env: b.commandEnv(), configArgs: options.probeArgs()}
	prompt, err := loader.projectPrompt(b.stagePrompt(inv.Prompt, inv.ReadOnly))
	if err != nil {
		return contract.Result{SessionID: inv.SessionID, Exit: -1}, err
	}
	if strings.Contains(inv.Prompt, contract.HandoffHeading) {
		prompt += bd.StageEvidence(inv.BeadID)
	}
	var cmd *exec.Cmd
	var stdout io.ReadCloser
	stderr := &tailBuffer{}
	err = RetryStart(func() error {
		// Start closes its pipes on failure. Rebuild the command and its
		// stdin for each attempt so only the started child consumes the prompt.
		cmd = exec.Command(exe, append(args, "-")...)
		cmd.Env = loader.env
		cmd.Stdin = strings.NewReader(prompt)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Stderr = stderr
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		stdout = pipe
		return cmd.Start()
	}, inv.BeforeStartRetry)
	if err != nil {
		exit, signal := eventlog.Exit(err)
		return contract.Result{SessionID: inv.SessionID, Exit: exit, Signal: signal}, fmt.Errorf("start codex exec: %w", err)
	}
	if inv.OnStart != nil {
		inv.OnStart(cmd.Process.Pid)
	}
	res, parseErr := parse(stdout, options.model)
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

func (b *Backend) commandEnv() []string {
	env := os.Environ()
	for k, v := range b.Env {
		env = append(env, k+"="+v)
	}
	return env
}

// Resolve from the child PATH without changing the launcher's environment.
// As with exec.LookPath, a match through a relative entry is unsafe to use.
func (b *Backend) executableIn(cwd string) (string, error) {
	path, ok := b.Env["PATH"]
	if !ok {
		path = os.Getenv("PATH")
	}
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	for _, dir := range filepath.SplitList(path) {
		candidate := filepath.Join(dir, "codex")
		absolute := filepath.IsAbs(candidate)
		if !absolute {
			candidate = filepath.Join(cwd, candidate)
		}
		exe, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		if !absolute {
			return "", &exec.Error{Name: "codex", Err: exec.ErrDot}
		}
		return exe, nil
	}
	return "", &exec.Error{Name: "codex", Err: exec.ErrNotFound}
}

func (b *Backend) LaunchCommand(inv contract.Invocation) (contract.LaunchCommand, error) {
	options, err := b.socketProfile(b.options(inv.ReadOnly))
	if err != nil {
		return nil, err
	}
	argv := append([]string{"codex"}, options.launchArgs()...)
	argv = append(argv, "--", b.stagePrompt(inv.Prompt, inv.ReadOnly)+notes)
	return contract.AgentCommand{
		Argv: argv,
		Env:  b.Env,
		ResolveArgv: func(cwd string) ([]string, error) {
			if name := b.Env[containerRuntimeEnv]; name != "" {
				if err := verifyContainerRuntime(name); err != nil {
					return nil, err
				}
			}
			exe, err := b.executableIn(cwd)
			if err != nil {
				return nil, err
			}
			loader := instructionLoader{cwd: cwd, exe: exe, env: b.commandEnv(), configArgs: options.probeArgs()}
			prompt, err := loader.projectPrompt(b.stagePrompt(inv.Prompt, inv.ReadOnly))
			if err != nil {
				return nil, err
			}
			args := append([]string(nil), argv...)
			// Keep the executable that supplied the native diagnostic in the pane argv.
			args[0] = exe
			args[len(args)-1] = prompt
			return args, nil
		},
	}, nil
}

func (b *Backend) ResumeCommand(id string, readOnly bool) (contract.AgentCommand, error) {
	if id == "" {
		return contract.AgentCommand{}, errors.New("Codex assigns its own session ID. Run codex resume from this worktree to recover the interactive session.")
	}
	options, err := b.socketProfile(b.options(readOnly))
	if err != nil {
		return contract.AgentCommand{}, err
	}
	argv := append([]string{"codex", "resume"}, options.launchArgs()...)
	argv = append(argv, "--", id)
	if b.Env[containerRuntimeEnv] != "" && readOnly {
		argv = append(argv, b.stagePrompt("Continue this session in read-only mode.", true))
	}
	return contract.AgentCommand{Argv: argv, SessionID: id, Env: b.Env}, nil
}

// socketProfile uses a native Codex permission profile for an explicitly
// configured local Beads socket. It never permits TCP, other Unix sockets,
// or broadening filesystem access, and it never combines with auto-review.
func (b *Backend) socketProfile(options launchOptions) (launchOptions, error) {
	return b.containerOrSocketProfile(options, verifyContainerRuntime)
}

func (b *Backend) containerOrSocketProfile(options launchOptions, verify func(string) error) (launchOptions, error) {
	if effort := b.Env["MUGICREW_CODEX_EFFORT"]; effort != "" {
		switch effort {
		case "low", "medium", "high", "xhigh":
			options.overrides = append(options.overrides, "model_reasoning_effort="+strconv.Quote(effort))
		default:
			return launchOptions{}, fmt.Errorf("Codex: invalid MUGICREW_CODEX_EFFORT")
		}
	}
	if value := b.Env[containerRuntimeEnv]; value != "" {
		if b.Env["MUGICREW_CODEX_APPROVE_FOR_ME"] == "1" {
			return launchOptions{}, fmt.Errorf("Codex: container runtime and automatic approval cannot be combined")
		}
		if err := verify(value); err != nil {
			return launchOptions{}, err
		}
		options.sandbox = "danger-full-access"
		options.autoReview = false
		// Never+full-access auto-approves MCP calls in Codex. Request the
		// user approval path. Some exec versions override this to never;
		// callers must verify tool filters, not assume this gates MCP writes.
		var overrides []string
		for _, override := range options.overrides {
			if !strings.HasPrefix(override, "approval_policy=") {
				overrides = append(overrides, override)
			}
		}
		options.overrides = append(overrides, `approval_policy="on-request"`, `approvals_reviewer="user"`)
		return options, nil
	}
	return b.socketProfileWith(options, verifySocketPath)
}

func (b *Backend) socketProfileWith(options launchOptions, verify func(string) error) (launchOptions, error) {
	path := b.Env["MUGICREW_CODEX_BEADS_SOCKET"]
	if path == "" || options.sandbox == "read-only" {
		return options, nil
	}
	if b.Env["MUGICREW_CODEX_APPROVE_FOR_ME"] == "1" {
		return launchOptions{}, fmt.Errorf("Codex: Beads socket and automatic approval cannot be combined")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return launchOptions{}, fmt.Errorf("Codex: Beads socket must be a clean absolute path")
	}
	if err := verify(path); err != nil {
		return launchOptions{}, err
	}
	if b.Env["BEADS_DOLT_SERVER_SOCKET"] != path {
		return launchOptions{}, fmt.Errorf("Codex: BEADS_DOLT_SERVER_SOCKET must match MUGICREW_CODEX_BEADS_SOCKET")
	}
	options.sandbox = ""
	options.overrides = append(options.overrides,
		"default_permissions=\"mugicrew_local_beads\"",
		"features.network_proxy=true",
		"permissions.mugicrew_local_beads.extends=\":workspace\"",
		"permissions.mugicrew_local_beads.network.enabled=true",
		"permissions.mugicrew_local_beads.network.allow_local_binding=false",
		"permissions.mugicrew_local_beads.network.allow_upstream_proxy=false",
		"permissions.mugicrew_local_beads.network.enable_socks5=false",
		"permissions.mugicrew_local_beads.network.domains={}",
		"permissions.mugicrew_local_beads.network.unix_sockets={"+strconv.Quote(path)+"=\"allow\"}",
	)
	return options, nil
}

func verifySocketPath(path string) error {
	// Absolute canonical paths avoid aliasing a different socket or policy entry.
	if path == "" {
		return fmt.Errorf("Codex: Beads socket path is empty")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return fmt.Errorf("Codex: Beads socket is missing or not canonical")
	}
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("Codex: Beads path is not a Unix socket")
	}
	return nil
}

// effortGitProfile leaves all Git metadata read-only unless the operator
// named this workspace and the dispatcher actually entered this bead's
// linked effort worktree. It only adds the assigned ref, its locks/reflog,
// this worktree's index/HEAD, and the workspace's shared object store.
func (b *Backend) effortGitProfile(bead string) string {
	root := b.Env["MUGICREW_CODEX_PROJECT_ROOT"]
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root || bead == "" || strings.ContainsAny(bead, "/\\") || bead == "." || bead == ".." {
		return ""
	}
	canonical := func(path string) string {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return ""
		}
		return real
	}
	readGit := func(args ...string) string {
		out, err := exec.Command("git", args...).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	branch := readGit("symbolic-ref", "--quiet", "HEAD")
	if branch != "refs/heads/effort/"+bead {
		return ""
	}
	common := canonical(readGit("rev-parse", "--path-format=absolute", "--git-common-dir"))
	gd := canonical(readGit("rev-parse", "--absolute-git-dir"))
	if common == "" || gd == "" || common != filepath.Join(canonical(root), ".git") || filepath.Dir(gd) != filepath.Join(common, "worktrees") {
		return ""
	}
	nodes := []string{gd, filepath.Join(common, "objects"), filepath.Join(common, branch), filepath.Join(common, branch) + ".lock", filepath.Join(common, "logs", branch)}
	for i, p := range nodes {
		nodes[i] = strconv.Quote(p) + "=\"write\""
	}
	return "permissions.mugicrew_local_beads.filesystem={" + strings.Join(nodes, ",") + "}"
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

func parse(r io.Reader, model string) (contract.Result, error) {
	if model == "" {
		model = "codex-default" // exec --json does not report the resolved default
	}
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
			Usage    json.RawMessage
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
			// Optional telemetry must not turn a successful run into a failure.
			var u struct {
				Input  *int64 `json:"input_tokens"`
				Cached *int64 `json:"cached_input_tokens"`
				Output *int64 `json:"output_tokens"`
			}
			if json.Unmarshal(event.Usage, &u) != nil || u.Input == nil || u.Cached == nil || u.Output == nil ||
				*u.Cached < 0 || *u.Input < *u.Cached || *u.Output < 0 {
				continue
			}
			if res.Cost.Models == nil {
				res.Cost.Models = make(map[string]contract.ModelCost)
			}
			m := res.Cost.Models[model]
			m.In += *u.Input - *u.Cached
			m.CacheRead += *u.Cached
			m.Out += *u.Output
			res.Cost.Models[model] = m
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
