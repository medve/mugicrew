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
