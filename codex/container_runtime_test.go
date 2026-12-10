package codex

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestContainerRuntimeIdentity(t *testing.T) {
	id := strings.Repeat("a", 64)
	mounts := "1185 1174 8:16 /docker/containers/" + id + "/hostname /etc/hostname rw - ext4 /dev/disk rw\n"
	for _, tc := range []struct {
		name, expected, id, actual, mounts string
		running, want                      bool
	}{
		{"named container", "worker", id, "/worker", mounts, true, true},
		{"other container", "worker", id, "/sibling", mounts, true, false},
		{"stopped", "worker", id, "/worker", mounts, false, false},
		{"host namespace", "worker", id, "/worker", "", true, false},
		{"sibling namespace", "worker", strings.Repeat("b", 64), "/worker", mounts, true, false},
		{"partial id", "worker", "a", "/worker", mounts, true, false},
		{"not hostname mount", "worker", id, "/worker", strings.ReplaceAll(mounts, "/etc/hostname", "/tmp/hostname"), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesContainerMount(tc.expected, tc.id, tc.actual, tc.running, tc.mounts); got != tc.want {
				t.Fatalf("accepted=%v, want %v", got, tc.want)
			}
		})
	}
}

// Exercises real runtime identity and actual subprocess argv without a model call.
func TestContainerRuntimeNativeCommands(t *testing.T) {
	name := os.Getenv("MUGI_TEST_CONTAINER_RUNTIME")
	if name == "" {
		t.Skip("requires an explicitly named running Docker container")
	}
	if err := verifyContainerRuntime(name); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	script := `#!/bin/sh
printf '%s\n' "$@" > "$MUGI_ARGV"
cat > "$MUGI_PROMPT"
printf '%s\n' '{"type":"thread.started","thread_id":"native-test"}' '{"type":"item.completed","item":{"type":"agent_message","text":"result"}}' '{"type":"turn.completed"}'
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	b := Backend{Env: map[string]string{containerRuntimeEnv: name, "PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH"), "MUGI_ARGV": filepath.Join(dir, "argv"), "MUGI_PROMPT": filepath.Join(dir, "prompt")}}
	inv := contract.Invocation{Prompt: "inspect only", ReadOnly: true}
	res, err := b.Run(nil, inv)
	if err != nil || res.Output != "result" {
		t.Fatalf("%+v: %v", res, err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "argv"))
	if !strings.Contains(string(args), "--sandbox\ndanger-full-access") || !strings.Contains(string(args), `approval_policy="on-request"`) {
		t.Fatal(string(args))
	}
	prompt, _ := os.ReadFile(filepath.Join(dir, "prompt"))
	if !strings.Contains(string(prompt), "This is a read-only stage") {
		t.Fatal(string(prompt))
	}
	c, err := b.LaunchCommand(inv)
	if err != nil {
		t.Fatal(err)
	}
	argv, err := c.(contract.AgentCommand).ArgvIn(dir)
	if err != nil || !strings.Contains(strings.Join(argv, " "), "--sandbox danger-full-access") {
		t.Fatalf("%v: %v", argv, err)
	}
	resume, err := b.ResumeCommand("native-test", true)
	if err != nil || !strings.Contains(strings.Join(resume.Argv, " "), "This is a read-only stage") {
		t.Fatalf("%v: %v", resume.Argv, err)
	}
	b.Env[containerRuntimeEnv] = "mugicrew-nonexistent-container-negative-control"
	if _, err := b.Run(nil, inv); err == nil {
		t.Fatal("Run accepted wrong container")
	}
	if _, err := b.LaunchCommand(inv); err == nil {
		t.Fatal("Launch accepted wrong container")
	}
	if _, err := b.ResumeCommand("native-test", true); err == nil {
		t.Fatal("Resume accepted wrong container")
	}
}

func TestContainerRuntimeNativeIncludes(t *testing.T) {
	name := os.Getenv("MUGI_TEST_CONTAINER_RUNTIME")
	if name == "" {
		t.Skip("requires an explicitly named running Docker container")
	}
	_, linked := instructionWorktrees(t)
	configDir := t.TempDir()
	projecttest.WriteFile(t, filepath.Join(configDir, "config.toml"), "[projects."+strconv.Quote(linked)+"]\ntrust_level = \"trusted\"\n")
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), "CONTAINER_INCLUDE_VERIFIED")
	b := Backend{Env: map[string]string{containerRuntimeEnv: name, "CODEX_HOME": configDir}}
	launch, err := b.LaunchCommand(contract.Invocation{Prompt: "inspect", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	argv, err := launch.(contract.AgentCommand).ArgvIn(linked)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(argv[len(argv)-1], "CONTAINER_INCLUDE_VERIFIED") {
		t.Fatal("native full-access instruction probe omitted included guidance")
	}
}

func TestContainerRuntimeOptions(t *testing.T) {
	b := Backend{Model: "test-model", Env: map[string]string{
		containerRuntimeEnv:           "worker",
		"MUGICREW_CODEX_BEADS_SOCKET": "/missing/socket",
		"MUGICREW_CODEX_PROJECT_ROOT": "/unrelated",
	}}
	for _, readOnly := range []bool{false, true} {
		for _, afk := range []bool{false, true} {
			opts := b.options(readOnly)
			if afk {
				opts = b.runOptions(readOnly)
			}
			called := false
			got, err := b.containerOrSocketProfile(opts, func(name string) error {
				called = true
				if name != "worker" {
					t.Fatalf("wrong identity %q", name)
				}
				return nil
			})
			if err != nil || !called {
				t.Fatalf("verification missing: %v", err)
			}
			args := strings.Join(got.launchArgs(), " ")
			for _, want := range []string{"--sandbox danger-full-access", "--model test-model", `approval_policy="on-request"`, `approvals_reviewer="user"`} {
				if !strings.Contains(args, want) {
					t.Fatalf("missing %s in %s", want, args)
				}
			}
			if strings.Contains(args, "--approve-for-me") || strings.Contains(args, "permissions.") {
				t.Fatal(args)
			}
			probe := strings.Join(got.probeArgs(), " ")
			if !strings.Contains(probe, `sandbox_mode="danger-full-access"`) || !strings.Contains(probe, `approval_policy="on-request"`) {
				t.Fatal(probe)
			}
			if _, err := b.containerOrSocketProfile(opts, func(string) error { return errors.New("wrong runtime") }); err == nil {
				t.Fatal("failed runtime verification ignored")
			}
		}
	}
	b.Env["MUGICREW_CODEX_APPROVE_FOR_ME"] = "1"
	if _, err := b.containerOrSocketProfile(b.runOptions(false), func(string) error { return nil }); err == nil {
		t.Fatal("automatic approval accepted")
	}
}

func TestContainerRuntimeOptInAndReadOnly(t *testing.T) {
	b := Backend{}
	opts, err := b.containerOrSocketProfile(b.options(true), func(string) error { t.Fatal("default consulted container"); return nil })
	if err != nil || opts.sandbox != "read-only" {
		t.Fatalf("default changed: %+v %v", opts, err)
	}
	b.Env = map[string]string{containerRuntimeEnv: "worker"}
	if got := b.stagePrompt("task", true); !strings.Contains(got, "Do not edit files, commit, modify Beads") {
		t.Fatal(got)
	}
	if got := b.stagePrompt("task", false); got != "task" {
		t.Fatal(got)
	}
	if err := verifyContainerRuntime("--all"); err == nil {
		t.Fatal("invalid container name accepted")
	}
}
