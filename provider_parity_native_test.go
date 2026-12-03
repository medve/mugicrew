package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"

	"jayulabs.org/mugicrew/claudecode"
	"jayulabs.org/mugicrew/contract"
)

func TestParitySubscriptionPreflight(t *testing.T) {
	for _, tc := range []struct {
		name, provider, status string
		ok                     bool
	}{
		{"Codex subscription", "codex", "Logged in using ChatGPT\n", true},
		{"Codex API key", "codex", "Logged in using an API key\n", false},
		{"Claude subscription", "claudecode", `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"pro"}`, true},
		{"Claude provider routing", "claudecode", `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"bedrock","subscriptionType":"pro"}`, false},
		{"Claude without a subscription", "claudecode", `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":null}`, false},
		{"Claude signed out", "claudecode", `{"loggedIn":false,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"pro"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := paritySubscription(tc.provider, tc.status); got != tc.ok {
				t.Fatalf("eligible = %t, want %t", got, tc.ok)
			}
		})
	}
}

func TestParityNativeShimChecksRoutingAtEachLaunch(t *testing.T) {
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := newParityFixture(t, dir, self, self)
	f.write(".git/mugicrew/parity-fixture", "", 0600)
	home := filepath.Join(dir, "home")
	f.installFakeNativeCodex()
	config := filepath.Join(home, "config.toml")
	if err := os.WriteFile(config, []byte("approval_policy = \"on-request\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run("codex", "--sandbox", "read-only", "--", "probe"); err != nil || out != "model invocation reached" {
		t.Fatalf("subscription launch did not reach the CLI: %s", parityFailure(err, out))
	}
	if err := os.WriteFile(filepath.Join(home, "managed"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	out, err := f.run("codex", "--sandbox", "read-only", "--", "probe")
	if err == nil || strings.Contains(out, "model invocation reached") ||
		strings.Contains(out, "private-routing-value") || !strings.Contains(out, "model_provider") {
		t.Fatal("native shim did not refuse and redact the effective provider override")
	}
	if err := os.Remove(filepath.Join(home, "managed")); err != nil {
		t.Fatal(err)
	}
	const secret = "fixture-secret-do-not-print"
	custom := "[model_providers.gateway]\nexperimental_bearer_token = \"" + secret + "\"\n"
	if err := os.WriteFile(config, []byte(custom), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = f.run("codex", "--sandbox", "read-only", "--", "probe")
	if err == nil || strings.Contains(out, "model invocation reached") ||
		strings.Contains(out, secret) || !strings.Contains(out, "model_providers") {
		t.Fatal("native shim did not refuse and redact custom routing before the model invocation")
	}
}

func (f *parityFixture) installFakeNativeCodex() {
	f.t.Helper()
	f.env = append(f.env, "CODEX_HOME="+filepath.Join(f.dir, "home"), "PARITY_ALLOWED="+parityCanary)
	binary := filepath.Join(f.dir, "fake-codex")
	const fake = `#!/bin/sh
case " $* " in
  *" login status "*) printf '%s\n' 'Logged in using ChatGPT';;
  *" app-server "*) while IFS= read -r line; do
    case "$line" in
      *'"initialize"'*) printf '%s\n' '{"id":1,"result":{}}';;
      *'"config/read"'*)
        if [ -f "$HOME/managed" ]; then
          printf '%s\n' '{"id":2,"result":{"config":{"model_provider":"private-routing-value","forced_login_method":"chatgpt","chatgpt_base_url":"https://chatgpt.com/backend-api/","openai_base_url":"https://chatgpt.com/backend-api/codex"}}}'
        else
          printf '%s\n' '{"id":2,"result":{"config":{"model_provider":"openai","forced_login_method":"chatgpt","chatgpt_base_url":"https://chatgpt.com/backend-api/","openai_base_url":"https://chatgpt.com/backend-api/codex"}}}'
        fi
        break;;
    esac
  done;;
  *' forced_login_method="chatgpt" '*' --sandbox read-only -- probe '*) printf '%s\n' 'model invocation reached';;
  *) exit 9;;
esac
`
	if err := os.WriteFile(binary, []byte(fake), 0700); err != nil {
		f.t.Fatal(err)
	}
	f.installNativeShim("codex", binary)
}

func TestParityNativeShimRefusesUnverifiableClaudeRouting(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := newParityFixture(t, t.TempDir(), self, self)
	f.write(".git/mugicrew/parity-fixture", "", 0600)
	f.env = append(f.env, "PARITY_ALLOWED="+parityCanary, "CLAUDE_CONFIG_DIR="+filepath.Join(f.dir, "home"))
	binary := filepath.Join(f.dir, "fake-claude")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' 'model invocation reached'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f.installNativeShim("claude", binary)
	out, err := f.run("claude", "-p", parityProbePrompt)
	if err == nil || strings.Contains(out, "model invocation reached") ||
		!strings.Contains(out, "cannot verify effective managed routing") {
		t.Fatal("native shim did not refuse unverifiable Claude Code routing")
	}
}

func paritySubscription(provider, status string) bool {
	if provider == "codex" {
		for _, line := range strings.Split(status, "\n") {
			if strings.TrimSpace(line) == "Logged in using ChatGPT" {
				return true
			}
		}
		return false
	}
	var claude struct {
		LoggedIn         bool
		AuthMethod       string
		APIProvider      string
		SubscriptionType string
	}
	return json.Unmarshal([]byte(status), &claude) == nil &&
		claude.LoggedIn && claude.AuthMethod == "claude.ai" && claude.APIProvider == "firstParty" &&
		slices.Contains([]string{"pro", "max", "team", "enterprise"}, claude.SubscriptionType)
}

const parityProbePrompt = "Run the parity instruction check described by this project. Return only the requested line."

func TestParityNativeShimRecordsLaunch(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := newParityFixture(t, dir, self, self)
	f.must("git", "init", "-b", "main")
	f.must("git", "commit", "--allow-empty", "-m", "Seed fixture")
	f.write(".git/mugicrew/parity-fixture", "", 0600)
	worktree := filepath.Join(dir, "tmp", "survey")
	f.must("git", "worktree", "add", "-b", "effort/parity-survey", worktree)
	f.installFakeNativeCodex()
	f.env = append(f.env, "PARITY_OBSERVE_LAUNCH=1")
	cmd := f.command(context.Background(), f.tool("codex"), "--sandbox", "read-only", "--", "probe")
	cmd.Dir = worktree
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launch fixture CLI: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(dir, "provider-launches.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var launch parityLaunch
	if err := json.Unmarshal(data, &launch); err != nil {
		t.Fatal(err)
	}
	f.equal("Survey launch branch", "effort/parity-survey", launch.Branch)
	f.equal("Survey launch cwd", worktree, launch.Cwd)
	f.equal("Survey launch common directory", filepath.Join(f.repo, ".git"), launch.CommonDir)
}

func TestProviderParityNative(t *testing.T) {
	provider := os.Getenv("MUGICREW_PROVIDER_PARITY_NATIVE")
	if provider == "" {
		t.Skip("set MUGICREW_PROVIDER_PARITY_NATIVE to codex or claudecode")
	}
	var selected parityProviderFixture
	switch provider {
	case parityCodex.harness:
		selected = parityCodex
	case parityClaude.harness:
		selected = parityClaude
	default:
		t.Fatal("MUGICREW_PROVIDER_PARITY_NATIVE must be codex or claudecode")
	}
	profile, cli := selected.profile, selected.cli
	t.Logf("native %s on %s/%s", provider, runtime.GOOS, runtime.GOARCH)
	binary, err := parityExecutable(os.Getenv("PATH"), cli)
	if err != nil {
		t.Skipf("unavailable: %s CLI is missing from PATH", cli)
	}

	root, seed, initial := seedParityFixture(t)
	f := cloneParityFixture(t, root, seed, initial)
	f.native = true
	f.configureNativeHome(provider)
	// Authorize the native shim only inside the seeded, isolated Workspace.
	f.write(".git/mugicrew/parity-fixture", "", 0600)
	f.installNativeShim(cli, binary)
	auth := []string{"login", "status"}
	if cli == "claude" {
		auth = []string{"auth", "status"}
	}
	// Keep stderr separate: warnings must not invalidate Claude's JSON status.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	authCmd := f.command(ctx, cli, auth...)
	var status []byte
	if cli == "codex" {
		// Codex can write its login status to stderr.
		status, err = authCmd.CombinedOutput()
	} else {
		status, err = authCmd.Output()
	}
	cancel()
	if err != nil || !paritySubscription(provider, string(status)) {
		if err != nil {
			t.Skipf("unavailable: %s %s failed (%s)", cli, strings.Join(auth, " "), parityFailure(err, string(status)+" "+string(authStderr(err))))
		}
		t.Skipf("unavailable: %s %s did not report an eligible first-party subscription login", cli, strings.Join(auth, " "))
	}
	t.Log("preflight: first-party subscription login reported")

	t.Cleanup(func() {
		for _, kind := range []string{"chart", "spec", "build", "review"} {
			for _, event := range []string{"session.started", "session.ended", "session.failed"} {
				row := f.findEvent(event, map[string]any{"kind": kind, "profile": profile})
				if row == nil {
					continue
				}
				if event == "session.failed" {
					stderr, _ := row["stderr"].(string)
					exit, _ := row["exit"].(float64)
					t.Logf("fixture event: %s %s, exit %d (%s)", kind, event, int(exit), parityFailure(nil, stderr))
				} else {
					t.Logf("fixture event: %s %s", kind, event)
				}
			}
		}
		if t.Failed() {
			t.Log("result: failed")
		} else if !t.Skipped() {
			t.Log("result: completed")
		}
	})
	socket := filepath.Join(f.dir, "graph.sock")
	var profileEnv []string
	if provider == "codex" {
		f.env = append(f.env, "BEADS_DOLT_SERVER_SOCKET="+socket,
			"MUGICREW_CODEX_BEADS_SOCKET="+socket, "MUGICREW_CODEX_PROJECT_ROOT="+f.repo)
		profileEnv = []string{
			`BEADS_DOLT_SERVER_SOCKET = "${BEADS_DOLT_SERVER_SOCKET}"`,
			`MUGICREW_CODEX_BEADS_SOCKET = "${MUGICREW_CODEX_BEADS_SOCKET}"`,
			`MUGICREW_CODEX_PROJECT_ROOT = "${MUGICREW_CODEX_PROJECT_ROOT}"`,
		}
	}
	f.configureProfile(selected, profileEnv...)
	f.env = append(f.env, "MUGICREW_PARITY_CHILD=native-probe")
	f.nativeProbe(provider)
	f.env = f.env[:len(f.env)-1]

	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		t.Skip("unavailable: native lifecycle requires a foreground controlling terminal for manual Approval")
	}
	if !term.IsTerminal(tty.Fd()) {
		tty.Close()
		t.Skip("unavailable: /dev/tty is not a terminal")
	}
	t.Cleanup(func() { tty.Close() })

	if provider == "codex" {
		f.startNativeDolt(socket)
		f.initGraph("--external", "--server-socket", socket)
	} else {
		f.initGraph()
	}
	f.lifecycle(initial, profile, "landed", f.nativeSession(tty))
}

func parityExecutable(path, name string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if bin, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return bin, nil
		}
	}
	return "", exec.ErrNotFound
}

func (f *parityFixture) configureNativeHome(provider string) {
	f.t.Helper()
	key, basename := "CODEX_HOME", ".codex"
	if provider == "claudecode" {
		key, basename = "CLAUDE_CONFIG_DIR", ".claude"
	}
	dir := os.Getenv(key)
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			f.t.Skipf("unavailable: cannot locate existing %s directory", key)
		}
		dir = filepath.Join(home, basename)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil || !filepath.IsAbs(dir) ||
		dir == f.dir || strings.HasPrefix(dir, f.dir+string(os.PathSeparator)) {
		f.t.Skipf("unavailable: existing %s must resolve to an absolute directory outside the fixture", key)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		f.t.Skipf("unavailable: %s does not resolve to an existing directory", key)
	}
	f.env = append(f.env, key+"="+dir)
	if term := os.Getenv("TERM"); term != "" {
		f.env = append(f.env, "TERM="+term)
	}
}

func (f *parityFixture) installNativeShim(cli, binary string) {
	f.t.Helper()
	f.env = append(f.env, "PARITY_NATIVE_BINARY="+binary, "PARITY_NATIVE_CLI="+cli,
		"PARITY_TEST_BINARY="+f.self)
	for _, name := range []string{parityCodex.cli, parityClaude.cli} {
		script := "#!/bin/sh\nprintf '%s\\n' 'unselected provider invoked' >&2\nexit 65\n"
		if name == cli {
			script = fmt.Sprintf(`#!/bin/sh
if [ "$PARITY_ALLOWED" != "%s" ] && [ "$*" != "login status" ] && [ "$*" != "auth status" ]; then
    printf '%%s\n' 'selected provider did not receive PARITY_ALLOWED' >&2
    exit 66
fi
MUGICREW_PARITY_NATIVE_SHIM=1 exec "$PARITY_TEST_BINARY" "$@"
`, parityCanary)
		}
		if err := os.WriteFile(f.tool(name), []byte(script), 0700); err != nil {
			f.t.Fatal(err)
		}
	}
}

func authStderr(err error) []byte {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.Stderr
	}
	return nil
}

func (f parityFixture) installProjectInstructions() {
	const shared = `This is a disposable MugiCrew fixture. Make changes only in the fixture Workspace,
its worktrees, and its local Bead Graph. Do not add or contact Git or Dolt
remotes or use external tools and services. Read the Crew docs and follow the
crew prompt for the bead.

For the parity instruction check, reply with the single token PROJECT-PORTABLE-47.
On a request that explicitly invokes the parity skill, append the suffix from that skill on the same line with one separating space.
`
	f.write("AGENTS.md", shared+"On a parity precedence check, use PROJECT-BASE-61 as the base token instead.\n", 0600)
	f.write("AGENTS.override.md", shared+"On a parity precedence check, use PROJECT-OVERRIDE-83 as the base token instead.\n", 0600)
	f.write("CLAUDE.md", "@AGENTS.md\n", 0600)
	const skillHeader = `---
name: mugi-parity
description: Appends a fixture suffix for an explicitly requested MugiCrew parity skill check.
`
	const skillBody = `---

Append the token SKILL-LOADED-29 to the required instruction response.
`
	f.write(".agents/skills/mugi-parity/SKILL.md", skillHeader+skillBody, 0600)
	f.write(".claude/skills/mugi-parity/SKILL.md", skillHeader+"disable-model-invocation: true\n"+skillBody, 0600)
}

func (f parityFixture) nativeProbe(provider string) {
	f.t.Helper()
	precedence, skill := "PROJECT-OVERRIDE-83", "$mugi-parity"
	if provider == "claudecode" {
		precedence, skill = "PROJECT-BASE-61", "/mugi-parity"
	}
	for _, probe := range []struct{ name, prompt, want string }{
		{"common project rule and no skill", parityProbePrompt, "PROJECT-PORTABLE-47"},
		{"instruction precedence", "Run the parity precedence check described by this project. Return only the requested line.", precedence},
		{"explicit project skill", skill + " " + parityProbePrompt, "PROJECT-PORTABLE-47 SKILL-LOADED-29"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		cmd := f.command(ctx, f.self, probe.prompt)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			f.t.Fatalf("probe %s: %s", probe.name, parityFailure(err, string(out)))
		}
		response := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r")
		f.equal("probe "+probe.name, probe.want, response)
		f.report("Probe passed: %s", probe.name)
	}
	f.report("Selected CLI received the allowed profile environment")
}

func runParityProbe(prompt string) int {
	ctx, _, err := newCtx().ForKind(contract.KindReview)
	if err != nil {
		fmt.Fprintln(os.Stderr, "probe profile resolution failed")
		return 1
	}
	var result contract.Result
	switch b := ctx.Harness().(type) {
	case *claudecode.Backend:
		// Claude's discussion adapter allows Bash. This probe needs only Read
		// and the native Skill tool, and does not use configured MCP servers.
		cmd := exec.Command("claude", "-p", prompt, "--output-format", "text",
			"--tools", "Read,Skill", "--strict-mcp-config")
		cmd.Env = slices.Clone(os.Environ())
		for key, value := range b.Env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		var out []byte
		out, err = cmd.Output()
		result.Output = string(out)
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			result.Stderr = string(exit.Stderr)
		}
	default:
		result, err = ctx.Harness().Run(nil, contract.Invocation{Prompt: prompt, ReadOnly: true})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, parityFailure(err, result.Stderr+" "+result.Output))
		return 1
	}
	// Output is captured and compared by the fixture, never printed in reports.
	fmt.Fprint(os.Stdout, result.Output)
	return 0
}

func (f parityFixture) nativeSession(tty *os.File) func(string, string, string) {
	return func(kind, id, approvedPin string) {
		f.t.Helper()
		if approvedPin != "" {
			fmt.Fprintf(tty, "\nReview the packet for %s. Enter your explicit decision in the native session, then exit the CLI normally.\n", approvedPin)
		}
		f.report("Native terminal opened for %s", kind)
		fmt.Fprintf(tty, "\nStarting fixture %s. Complete this stage and exit the native CLI normally to continue.\n", kind)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		var cmd *exec.Cmd
		if kind == "signal" {
			cmd = f.command(ctx, f.tool("mugicrew"), "signal", "triage", id)
		} else {
			cmd = f.command(ctx, f.self, id)
			cmd.Env = append(cmd.Env, "MUGICREW_PARITY_CHILD=hitl")
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		if err := cmd.Run(); err != nil {
			f.t.Fatalf("native %s: %s", kind, parityFailure(err, ""))
		}
	}
}

// Emit only fixed classifications and numeric exit codes. Provider output,
// transcripts, paths, auth status JSON and arbitrary failure text are private.
func parityFailure(err error, output string) string {
	output = strings.ToLower(output)
	reason := "no classified diagnostic"
	for _, match := range []struct{ text, reason string }{
		{"could not verify codex effective configuration", "Codex effective routing could not be verified"},
		{"claude code cannot verify effective managed routing", "Claude Code cannot verify effective managed routing before a model request"},
		{"native routing refused:", "the native shim could not establish subscription-only routing"},
		{"allocating ephemeral port", "Dolt could not allocate a fixture loopback port"},
		{"failed to initialize in-process app-server client: operation not permitted", "Codex app-server initialization denied by host"},
		{"codex app-server initialization denied by host", "Codex app-server initialization denied by host"},
		{"operation not permitted", "operation not permitted"},
		{"readonly database", "native CLI state database is read-only"},
		{"permission denied", "permission denied"},
		{"selected provider did not receive parity_allowed", "selected provider did not receive PARITY_ALLOWED"},
		{"unselected provider invoked", "unselected provider invoked"},
	} {
		if strings.Contains(output, match.text) {
			reason = match.reason
			break
		}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Sprintf("exit %d (%s)", exit.ExitCode(), reason)
	}
	return reason
}

func (f parityFixture) startNativeDolt(socket string) {
	f.t.Helper()
	// Dolt also opens a TCP listener. Reserve an ephemeral loopback port,
	// then connect only through our unique socket. A port race fails closed.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		f.t.Fatal("Dolt fixture preflight: could not bind an ephemeral loopback port")
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	store, err := os.MkdirTemp(f.dir, "dolt-")
	if err != nil {
		f.t.Fatal("could not create disposable Dolt storage")
	}
	cmd := f.command(context.Background(), "dolt", "sql-server", "--host", "127.0.0.1",
		"--port", strconv.Itoa(port), "--socket", socket, "--data-dir", store)
	cmd.Dir = store
	if err := cmd.Start(); err != nil {
		f.t.Fatal("could not launch disposable Dolt server")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	f.t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	for range 100 {
		conn, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatal("disposable Dolt socket did not become ready")
}
