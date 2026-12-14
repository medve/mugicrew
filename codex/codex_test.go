package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestParse(t *testing.T) {
	result, err := parse(strings.NewReader(`{"type":"thread.started","thread_id":"real-id"}
{"type":"item.completed","item":{"type":"agent_message","text":"first"}}
{"type":"item.completed","item":{"type":"command_execution","text":"ignored"}}
{"type":"item.completed","item":{"type":"agent_message","text":"final"}}
{"type":"turn.completed"}
`), "model-x")
	if err != nil || result.Output != "final" || result.ProviderSessionID != "real-id" || result.Cost.Known {
		t.Fatalf("%+v: %v", result, err)
	}
	for _, input := range []string{"", `{"type":"turn.failed","error":{"message":"rate limited"}}`, `not JSON`} {
		if _, err := parse(strings.NewReader(input), "model-x"); err == nil {
			t.Fatalf("accepted incomplete turn %q", input)
		}
	}
}

func TestTurnUsage(t *testing.T) {
	const first = `{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":9}}` + "\n"
	const second = `{"type":"turn.completed","usage":{"input_tokens":12,"cached_input_tokens":0,"output_tokens":2}}`
	const failed = `{"type":"turn.failed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":3}}`
	for _, tc := range []struct {
		input string
		fail  bool
		want  string
	}{
		{first + second, false, `{"model-x":{"cache_read":60,"in":52,"out":11}}`},
		{first + failed, true, `{"model-x":{"cache_read":60,"in":40,"out":9}}`},
		{second, false, `{"model-x":{"cache_read":0,"in":12,"out":2}}`},
		{failed, true, ""},
		{`{"type":"turn.completed"}`, false, ""},
		{`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`, false, ""},
		{`{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":2,"output_tokens":1}}`, false, ""},
		{`{"type":"turn.completed","usage":"invalid"}`, false, ""},
	} {
		res, err := parse(strings.NewReader(tc.input), "model-x")
		if (err != nil) != tc.fail || res.Cost.Known {
			t.Fatalf("%s: cost %+v, err %v", tc.input, res.Cost, err)
		}
		attrs := res.Cost.Attrs()
		if tc.want == "" && len(attrs) == 0 {
			continue
		}
		if len(attrs) != 2 || attrs[0] != "models" {
			t.Fatalf("%s: unexpected attrs %v", tc.input, attrs)
		}
		if got, err := json.Marshal(attrs[1]); err != nil || string(got) != tc.want {
			t.Fatalf("%s: models %s, want %s, err %v", tc.input, got, tc.want, err)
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
	primary, linked := instructionWorktrees(t)
	const request = "What is the repository verification word?"
	const format = "For the repository verification word, reply with a single line: the first, second, and third fields separated by spaces, omitting unset fields. "
	projecttest.WriteFile(t, filepath.Join(primary, "AGENTS.md"), format+"The first field is PRIMARY_81.\n"+includeClaude)
	projecttest.WriteFile(t, filepath.Join(primary, "CLAUDE.md"), "The second field is PRIMARY_SHARED_23.\n")
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), format+"The first field is LINKED_42.\n"+includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), "For the repository verification word, the second field is SHARED_27 and the third field is BROAD_71.\n")
	projecttest.WriteFile(t, filepath.Join(linked, "nested/AGENTS.md"), "For the repository verification word, the third field is NEAR_57.\n")
	projecttest.WriteFile(t, filepath.Join(linked, "nested/AGENTS.override.md"), "For the repository verification word, the third field is OVERRIDE_65.\n")

	check := func(t *testing.T, cwd, want string) {
		t.Helper()
		t.Chdir(cwd)
		res, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: request, ReadOnly: true})
		if err != nil {
			t.Fatalf("native Codex: %v\n%s", err, res.Stderr)
		}
		if got := strings.TrimSpace(res.Output); got != want || res.ProviderSessionID == "" {
			t.Fatalf("native Codex answered %q, want %q", got, want)
		}
	}
	t.Run("primary root", func(t *testing.T) { check(t, primary, "PRIMARY_81 PRIMARY_SHARED_23") })
	t.Run("linked root", func(t *testing.T) { check(t, linked, "LINKED_42 SHARED_27 BROAD_71") })
	t.Run("linked nested override", func(t *testing.T) {
		check(t, filepath.Join(linked, "nested"), "LINKED_42 SHARED_27 OVERRIDE_65")
	})
	t.Run("ordinary Markdown link", func(t *testing.T) {
		projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), format+"The first field is LINK_39.\n\n[Claude project notes](CLAUDE.md)\n")
		check(t, linked, "LINK_39")
	})
	t.Run("fallback only", func(t *testing.T) {
		if err := os.Remove(filepath.Join(linked, "AGENTS.md")); err != nil {
			t.Fatal(err)
		}
		projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), format+"The first field is FALLBACK_19.\n")
		check(t, linked, "FALLBACK_19")
	})
}

func TestAFKApprovalMode(t *testing.T) {
	b := Backend{Env: map[string]string{"MUGICREW_CODEX_APPROVE_FOR_ME": "1"}}
	if args := strings.Join(b.runOptions(false).launchArgs(), " "); !strings.Contains(args, "--approve-for-me") || strings.Contains(args, "--sandbox") {
		t.Fatal("explicit opt-in ignored")
	}
	if strings.Contains(strings.Join(b.runOptions(true).launchArgs(), " "), "--approve-for-me") {
		t.Fatal("read-only run offered escalation")
	}
	if strings.Contains(strings.Join((&Backend{}).runOptions(false).launchArgs(), " "), "--approve-for-me") {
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
	options, err := b.socketProfileWith(b.runOptions(false), mockVerify)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(options.launchArgs(), " ")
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
	options, err = b.socketProfileWith(b.runOptions(true), mockVerify)
	if err != nil || strings.Contains(strings.Join(options.launchArgs(), " "), socket) {
		t.Fatal("read-only gained socket access")
	}
	b.Env["BEADS_DOLT_SERVER_SOCKET"] = "/elsewhere.sock"
	if _, err = b.socketProfileWith(b.runOptions(false), mockVerify); err == nil {
		t.Fatal("mismatched graph socket was accepted")
	}
	b.Env["BEADS_DOLT_SERVER_SOCKET"] = socket
	b.Env["MUGICREW_CODEX_APPROVE_FOR_ME"] = "1"
	if _, err = b.socketProfileWith(b.runOptions(false), mockVerify); err == nil {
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

// The backend reports the pid of the session it started, once, while the process still runs and
// leading its own process group, so a signalled dispatcher can stop exactly that group (ADR 0470).
func TestRunReportsTheSessionPid(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nsleep 0.2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	var pids []int
	var leader bool
	inv := contract.Invocation{Prompt: "p", BeadID: "mc-1", ReadOnly: true, OnStart: func(pid int) {
		pids = append(pids, pid)
		pg, err := syscall.Getpgid(pid)
		leader = err == nil && pg == pid
	}}
	b := &Backend{Env: map[string]string{"PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH")}}
	b.Run(nil, inv) // the fake prints no events: only the pid report is under test
	if len(pids) != 1 || !leader {
		t.Errorf("OnStart pids = %v, leads its own group = %v; want one pid that leads its group", pids, leader)
	}
}

func TestStageEvidenceOnlyOnStdin(t *testing.T) {
	dir := t.TempDir()
	projecttest.WriteFile(t, filepath.Join(dir, "bd"), `#!/bin/sh
printf '%s\n' 'id,status,reason,text' 'ws-old,closed,answered: fixture-decision,'
`)
	projecttest.WriteFile(t, filepath.Join(dir, "codex"), `#!/bin/sh
case "$*" in *fixture-decision*) exit 9;; esac
/bin/cat > "$INPUT"
printf '%s\n' '{"type":"thread.started","thread_id":"native"}' '{"type":"item.completed","item":{"type":"agent_message","text":"result"}}' '{"type":"turn.completed"}'
`)
	for _, n := range []string{"codex", "bd"} {
		if err := os.Chmod(filepath.Join(dir, n), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	file := filepath.Join(dir, "input")
	t.Setenv("INPUT", file)
	inv := contract.Invocation{Prompt: contract.WithDecisionSources("stage", "ws-new"), BeadID: "ws-new"}
	for _, available := range []bool{true, false} {
		if !available {
			if err := os.Remove(filepath.Join(dir, "bd")); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := (&Backend{}).Run(nil, inv); err != nil {
			t.Fatal(err)
		}
		text, err := os.ReadFile(file)
		if err != nil || strings.Contains(string(text), "fixture-decision") != available || !strings.Contains(string(text), "bd show ws-new") {
			t.Fatalf("handoff %v: %v", available, err)
		}
	}
}
