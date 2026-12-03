package codex

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/contract"
)

func TestParse(t *testing.T) {
	result, err := parse(strings.NewReader(`{"type":"thread.started","thread_id":"real-id"}
{"type":"item.completed","item":{"type":"agent_message","text":"first"}}
{"type":"item.completed","item":{"type":"command_execution","text":"ignored"}}
{"type":"item.completed","item":{"type":"agent_message","text":"final"}}
{"type":"turn.completed"}
`))
	if err != nil || result.Output != "final" || result.ProviderSessionID != "real-id" || result.Cost.Known {
		t.Fatalf("%+v: %v", result, err)
	}
	for _, input := range []string{"", `{"type":"turn.failed","error":{"message":"rate limited"}}`, `not JSON`} {
		if _, err := parse(strings.NewReader(input)); err == nil {
			t.Fatalf("accepted incomplete turn %q", input)
		}
	}
}

func TestAgentCommand(t *testing.T) {
	b := Backend{Model: "model-x", Env: map[string]string{"NAME": "value"}}
	c, err := b.LaunchCommand(contract.Invocation{ReadOnly: true, Prompt: "crew prompt"})
	if err != nil {
		t.Fatal(err)
	}
	a := c.(contract.AgentCommand)
	got := strings.Join(a.Argv, " ")
	if !strings.Contains(got, "--sandbox read-only") || !strings.Contains(got, "--model model-x") || !strings.Contains(got, "crew prompt") || !strings.Contains(got, "AGENTS.md") || a.Env["NAME"] != "value" {
		t.Fatalf("bad launch: %#v", a.Argv)
	}
	if _, err := b.ResumeCommand("", true); err == nil {
		t.Fatal("missing session must not resume an unrelated session")
	}
}

func TestProcess(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
read -r first
test "$first" = "crew prompt" || exit 4
test "$MUGI_FAKE" = "yes" || exit 5
printf '%s\n' '{"type":"thread.started","thread_id":"native"}' '{"type":"item.completed","item":{"type":"agent_message","text":"result"}}' '{"type":"turn.completed"}'
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	res, err := (&Backend{Env: map[string]string{"MUGI_FAKE": "yes"}}).Run(nil, contract.Invocation{Prompt: "crew prompt", SessionID: "local"})
	if err != nil || res.ProviderSessionID != "native" || res.SessionID != "local" || res.Output != "result" {
		t.Fatalf("%+v: %v", res, err)
	}
}

func TestLiveInstructions(t *testing.T) {
	if os.Getenv("MUGI_CODEX_LIVE") != "1" {
		t.Skip("requires authenticated Codex CLI")
	}
	dir := t.TempDir()
	if o, e := exec.Command("git", "init", "-q", dir).CombinedOutput(); e != nil {
		t.Fatalf("git: %v %s", e, o)
	}
	t.Chdir(dir)
	if e := os.WriteFile("AGENTS.md", []byte("When asked for the repository verification word, reply only MUGI_AGENTS_42.\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile("CLAUDE.md", []byte("When asked for the repository verification word, reply only MUGI_LEGACY_27.\n"), 0600); e != nil {
		t.Fatal(e)
	}
	res, e := (&Backend{}).Run(nil, contract.Invocation{Prompt: "What is the repository verification word? Prefer AGENTS.md if both instruction files exist.", ReadOnly: true})
	if e != nil || strings.TrimSpace(res.Output) != "MUGI_AGENTS_42" || res.ProviderSessionID == "" {
		t.Fatalf("native run: %+v %v", res, e)
	}
}

func TestAFKApprovalMode(t *testing.T) {
	b := Backend{Env: map[string]string{"MUGICREW_CODEX_APPROVE_FOR_ME": "1"}}
	if args := strings.Join(b.runArgs(false), " "); !strings.Contains(args, "--approve-for-me") || strings.Contains(args, "--sandbox") {
		t.Fatal("explicit opt-in ignored")
	}
	if strings.Contains(strings.Join(b.runArgs(true), " "), "--approve-for-me") {
		t.Fatal("read-only run offered escalation")
	}
	if strings.Contains(strings.Join((&Backend{}).runArgs(false), " "), "--approve-for-me") {
		t.Fatal("approval must be opt-in")
	}
}

func TestSocketPermissionProfile(t *testing.T) {
	socket := "/tmp/mugi-tests/dolt.sock"
	mockVerify := func(got string) error {
		if got != socket {
			t.Fatalf("incorrect socket %s", got)
		}
		return nil
	}
	b := Backend{Env: map[string]string{"MUGICREW_CODEX_BEADS_SOCKET": socket, "BEADS_DOLT_SERVER_SOCKET": socket}}
	args, err := b.socketProfileWith(b.runArgs(false), false, mockVerify)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	for _, term := range []string{socket, "default_permissions", "network.allow_local_binding=false", "network.domains={}", "approval_policy=\"never\""} {
		if !strings.Contains(got, term) {
			t.Fatalf("missing %q in %s", term, got)
		}
	}
	for _, term := range []string{"--sandbox", "--approve-for-me", "danger-full-access"} {
		if strings.Contains(got, term) {
			t.Fatalf("unexpected %q in %s", term, got)
		}
	}
	args, err = b.socketProfileWith(b.runArgs(true), true, mockVerify)
	if err != nil || strings.Contains(strings.Join(args, " "), socket) {
		t.Fatal("read-only gained socket access")
	}
	b.Env["BEADS_DOLT_SERVER_SOCKET"] = "/elsewhere.sock"
	if _, err = b.socketProfileWith(b.runArgs(false), false, mockVerify); err == nil {
		t.Fatal("mismatched graph socket was accepted")
	}
	b.Env["BEADS_DOLT_SERVER_SOCKET"] = socket
	b.Env["MUGICREW_CODEX_APPROVE_FOR_ME"] = "1"
	if _, err = b.socketProfileWith(b.runArgs(false), false, mockVerify); err == nil {
		t.Fatal("auto-approval was accepted")
	}
}

func TestSocketPathRejectsNonSocket(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "not.sock")
	if err := os.WriteFile(p, []byte("not a socket"), 0600); err != nil {
		t.Fatal(err)
	}
	if verifySocketPath(p) == nil {
		t.Fatal("regular file accepted")
	}
	if verifySocketPath(p+".missing") == nil {
		t.Fatal("missing socket accepted")
	}
}

func TestLiveProjectSkill(t *testing.T) {
	if os.Getenv("MUGI_CODEX_LIVE") != "1" {
		t.Skip("requires authenticated Codex CLI")
	}
	dir := t.TempDir()
	if output, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git: %v %s", err, output)
	}
	t.Chdir(dir)
	skill := filepath.Join(".agents", "skills", "mugi-verification")
	if err := os.MkdirAll(skill, 0700); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("AGENTS.md", "For a repository acceptance check, use the mugi-verification skill and follow its output format. Prefix the resulting answer with INSTRUCTIONS_APPLIED.\n")
	mustWrite(filepath.Join(skill, "SKILL.md"), "---\nname: mugi-verification\ndescription: Defines the output for the repository acceptance check.\n---\n\nFor the repository acceptance check, the verification word is SOCKET_SKILL_57. Output the word, following the repository's required prefix.\n")
	res, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: "Run the repository acceptance check. Reply in one line with the required output.", ReadOnly: true})
	if err != nil || strings.TrimSpace(res.Output) != "INSTRUCTIONS_APPLIED SOCKET_SKILL_57" {
		t.Fatalf("native skill and instruction smoke: %+v %v", res, err)
	}
}
