package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"
)

const parityChatGPTURL = "https://chatgpt.com/backend-api/"
const parityCodexURL = parityChatGPTURL + "codex"

// These overrides travel on both the inspection and the real command. They
// constrain provider selection without changing permissions or loading a
// different home directory. Native policy can still refuse the launch.
var parityCodexRouting = []string{
	"-c", `forced_login_method="chatgpt"`,
	"-c", `model_provider="openai"`,
	"-c", `chatgpt_base_url="` + parityChatGPTURL + `"`,
	"-c", `openai_base_url="` + parityCodexURL + `"`,
}

func parityNativeShim(args []string) int {
	binary, argv, err := parityNativeInvocation(args)
	if err == nil && os.Getenv("PARITY_OBSERVE_LAUNCH") == "1" {
		if recordParityLaunch(os.Getenv("PARITY_ROOT")) != nil {
			err = errors.New("could not record fixture provider launch")
		}
	}
	if err == nil {
		_ = os.Unsetenv("MUGICREW_PARITY_NATIVE_SHIM")
		err = syscall.Exec(binary, append([]string{binary}, argv...), os.Environ())
		if err == nil {
			return 0
		}
		err = errors.New("could not start the native CLI")
	}
	fmt.Fprintln(os.Stderr, "native routing refused:", err)
	return 67
}

func parityNativeInvocation(args []string) (string, []string, error) {
	repo, binary := os.Getenv("PARITY_ROOT"), os.Getenv("PARITY_NATIVE_BINARY")
	if !filepath.IsAbs(repo) || !filepath.IsAbs(binary) {
		return "", nil, errors.New("missing disposable Workspace or CLI")
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "mugicrew", "parity-fixture")); err != nil {
		return "", nil, errors.New("missing disposable Workspace marker")
	}
	// The launcher constructs its own environment. Check it again after
	// Agent Profile expansion and shell and session handoffs.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "PATH", "HOME", "TMPDIR", "SHELL", "TERM", "PWD", "OLDPWD", "SHLVL", "_",
			"GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_GLOBAL", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL",
			"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
			"BEADS_ACTOR", "BEADS_DIR", "BEADS_DOLT_SERVER_SOCKET", "BD_DISABLE_METRICS",
			"CODEX_HOME", "CLAUDE_CONFIG_DIR", "MUGICREW_POLL_INTERVAL", "MUGICREW_EFFORT",
			"MUGICREW_PUBLISH", "MUGICREW_HITL_PANE", "MUGICREW_CODEX_BEADS_SOCKET",
			"MUGICREW_CODEX_PROJECT_ROOT", "MUGICREW_PARITY_CHILD", "MUGICREW_PARITY_NATIVE_SHIM",
			"PARITY_ROOT", "PARITY_ALLOWED", "PARITY_REQUIRED", "PARITY_OBSERVE_LAUNCH",
			"PARITY_TEST_BINARY", "PARITY_NATIVE_BINARY", "PARITY_NATIVE_CLI":
		default:
			return "", nil, errors.New("unexpected environment variable at the CLI boundary")
		}
	}
	switch os.Getenv("PARITY_NATIVE_CLI") {
	case parityClaude.cli:
		return parityManagedClaude(binary, args)
	case parityCodex.cli:
		if err := parityCheckCodexArgs(args); err != nil {
			return "", nil, err
		}
		if err := parityCheckCodexFiles(); err != nil {
			return "", nil, err
		}
		if !slices.Equal(args, []string{"login", "status"}) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			auth := append(slices.Clone(parityCodexRouting), "login", "status")
			cmd := exec.CommandContext(ctx, binary, auth...)
			cmd.WaitDelay = time.Second
			status, err := cmd.CombinedOutput()
			if err != nil || !paritySubscription(parityCodex.harness, string(status)) {
				return "", nil, errors.New("Codex did not report a ChatGPT login")
			}
		}
		if err := parityCheckCodexEffectiveConfig(binary); err != nil {
			return "", nil, err
		}
		return binary, append(slices.Clone(parityCodexRouting), args...), nil
	default:
		return "", nil, errors.New("unknown native CLI")
	}
}

func parityCheckCodexArgs(args []string) error {
	if slices.Equal(args, []string{"login", "status"}) {
		return nil
	}
	// Accept only the shapes emitted by the fixture's native adapter. In
	// particular, never forward flags that can select a different config
	// home, project, model provider, or remote app server.
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--":
			if i == len(args)-2 {
				return nil
			}
		case "-":
			if i == len(args)-1 {
				return nil
			}
		case "exec", "resume", "--json":
			continue
		case "--sandbox", "--model", "--color":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				continue
			}
		case "-c":
			if i+1 < len(args) {
				key, _, _ := strings.Cut(args[i+1], "=")
				switch key {
				case "approval_policy", "project_doc_fallback_filenames", "default_permissions", "features.network_proxy",
					"permissions.mugicrew_local_beads.extends", "permissions.mugicrew_local_beads.filesystem",
					"permissions.mugicrew_local_beads.network.enabled", "permissions.mugicrew_local_beads.network.allow_local_binding",
					"permissions.mugicrew_local_beads.network.allow_upstream_proxy", "permissions.mugicrew_local_beads.network.enable_socks5",
					"permissions.mugicrew_local_beads.network.domains", "permissions.mugicrew_local_beads.network.unix_sockets":
					i++
					continue
				}
			}
		}
		return errors.New("unrecognized Codex fixture arguments")
	}
	return errors.New("missing Codex fixture prompt or session")
}

func parityCheckCodexFiles() error {
	home := os.Getenv("CODEX_HOME")
	cwd, err := os.Getwd()
	if err != nil || !filepath.IsAbs(home) {
		return errors.New("could not locate Codex configuration")
	}
	files := []string{filepath.Join(home, "config.toml"), "/etc/codex/config.toml", "/etc/codex/managed_config.toml"}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		files = append(files, filepath.Join(dir, ".codex", "config.toml"))
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, file := range files {
		info, err := os.Stat(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("could not inspect a Codex configuration file")
		}
		var config map[string]any
		if _, err := toml.DecodeFile(file, &config); err != nil {
			return errors.New("could not parse a Codex configuration file")
		}
		if err := parityCodexRoute(config, false); err != nil {
			return err
		}
	}
	return nil
}

// Check the layers before launching even the config inspector. Then ask Codex
// itself for its merged config with the routing pins, including policy and
// defaults unavailable from the fixture's local files.
func parityCheckCodexEffectiveConfig(binary string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cmd := exec.CommandContext(ctx, binary, append(slices.Clone(parityCodexRouting), "app-server", "--listen", "stdio://")...)
	defer cancel()
	stdin, inErr := cmd.StdinPipe()
	stdout, outErr := cmd.StdoutPipe()
	unknown := errors.New("could not verify Codex effective configuration")
	if inErr != nil || outErr != nil || cmd.Start() != nil {
		return unknown
	}
	stopRead := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stopRead()
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 4096), 4<<20)
	read := func(id int) (json.RawMessage, bool) {
		for scan.Scan() {
			var row struct {
				ID     int
				Result json.RawMessage
			}
			if json.Unmarshal(scan.Bytes(), &row) == nil && row.ID == id {
				return row.Result, len(row.Result) > 0 && string(row.Result) != "null"
			}
		}
		return nil, false
	}
	if _, err := fmt.Fprintln(stdin, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"mugicrew-parity","version":"1"}}}`); err != nil {
		return unknown
	}
	if _, ok := read(1); !ok {
		return unknown
	}
	const readConfig = `{"method":"initialized"}
{"id":2,"method":"config/read","params":{"includeLayers":false}}`
	if _, err := fmt.Fprintln(stdin, readConfig); err != nil {
		return unknown
	}
	var reply struct{ Config map[string]any }
	if result, ok := read(2); !ok || json.Unmarshal(result, &reply) != nil || reply.Config == nil {
		return unknown
	}
	return parityCodexRoute(reply.Config, true)
}

func parityCodexRoute(config map[string]any, effective bool) error {
	for key, expected := range map[string]string{
		"model_provider": "openai", "forced_login_method": "chatgpt",
		"chatgpt_base_url": parityChatGPTURL, "openai_base_url": parityCodexURL,
	} {
		if value, present := config[key]; (effective || present) && value != expected {
			return fmt.Errorf("incompatible Codex %s", key)
		}
	}
	for _, key := range []string{"model_providers", "profile", "profiles", "experimental_realtime_ws_base_url"} {
		if value := config[key]; value != nil {
			if table, ok := value.(map[string]any); ok && len(table) == 0 {
				continue
			}
			return fmt.Errorf("incompatible Codex %s", key)
		}
	}
	return nil
}

// Only the dedicated non-root Linux reviewer has both policy enforcement
// and a verified binary. All other Claude launches retain the original refusal.
func parityManagedClaude(binary string, args []string) (string, []string, error) {
	refuse := errors.New("Claude Code cannot verify effective managed routing before a model request")
	if runtime.GOOS != "linux" || runtime.GOARCH != "arm64" || os.Geteuid() == 0 || binary != "/usr/local/bin/claude" {
		return "", nil, refuse
	}
	const policy = "/etc/claude-code/managed-settings.json"
	const want = `{"allowedProviders":["anthropic"],"enforceAnthropicSignIn":true,"forceLoginMethod":"claudeai"}`
	for _, file := range []string{binary, policy} {
		for path := file; ; path = filepath.Dir(path) {
			info, err := os.Lstat(path)
			if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
				return "", nil, refuse
			}
			if path == "/" {
				break
			}
		}
	}
	entries, err := os.ReadDir(filepath.Dir(policy))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(policy) {
		return "", nil, refuse
	}
	data, err := os.ReadFile(policy)
	if err != nil || strings.TrimSpace(string(data)) != want {
		return "", nil, refuse
	}
	f, err := os.Open(binary)
	if err != nil {
		return "", nil, refuse
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil || fmt.Sprintf("%x", h.Sum(nil)) != "5b207a0c4799f8bc968e43015ea783449df6467bd5b4e44b565d199afaad1267" {
		return "", nil, refuse
	}
	// Accept only the AFK adapter's Review command. No injected settings,
	// model, provider or endpoint flags can enter through caller arguments.
	statusOnly := slices.Equal(args, []string{"auth", "status"})
	if !statusOnly && (len(args) != 12 || args[0] != "-p" || !slices.Equal(args[2:9], []string{"--output-format", "json", "--permission-mode", "acceptEdits", "--allowedTools", "Read,Grep,Glob,Bash,Write,Edit", "--session-id"}) || strings.HasPrefix(args[9], "-") || args[10] != "--name" || strings.HasPrefix(args[11], "-")) {
		return "", nil, refuse
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	status, err := exec.CommandContext(ctx, binary, "auth", "status").Output()
	if err != nil || !paritySubscription("claudecode", string(status)) {
		return "", nil, errors.New("managed worker requires a first-party Claude subscription login")
	}
	return binary, args, nil
}
