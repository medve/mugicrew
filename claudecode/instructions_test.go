package claudecode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
)

const instructionPrompt = "What is this project's verification label? Reply with the label alone using only instructions already in context. Do not use tools."

func TestProjectInstructionInvocation(t *testing.T) {
	cases := projectInstructionCases(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.start(t)
			record := projecttest.RecordClaude(t)
			backend := &Backend{Model: "fixture-model"}
			inv := instructionInvocation()
			inv.Prompt += "\nUse the project markers already in context."
			result, err := backend.Run(nil, inv)
			record.Check(t, result, err, tc.dir, inv, "--model", "fixture-model", "--name", "instruction-probe")
		})
	}
}

func TestLiveProjectInstructions(t *testing.T) {
	if os.Getenv("MUGI_CLAUDE_LIVE") != "1" {
		t.Skip("requires an authenticated native Claude Code CLI and its existing project instruction policy")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range projectInstructionCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			tc.start(t)
			result, err := New("").Run(nil, instructionInvocation())
			if err != nil {
				t.Fatalf("native Claude Code: %v (exit %d)\nresult: %s\nstderr: %s", err, result.Exit, result.Output, result.Stderr)
			}
			if got := strings.TrimSpace(result.Output); got != tc.want {
				t.Fatalf("native answer %q, want %q", got, tc.want)
			}
		})
	}
}

func instructionInvocation() contract.Invocation {
	return contract.Invocation{Prompt: instructionPrompt, BeadID: "instruction-probe", SessionID: contract.NewSessionID()}
}

type projectInstructionCase struct {
	name, dir     string
	entry, shared string
	want          string
}

func (tc projectInstructionCase) start(t *testing.T) {
	t.Helper()
	if tc.entry != "" {
		projecttest.WriteFile(t, filepath.Join(tc.dir, "CLAUDE.md"), tc.entry)
		projecttest.WriteFile(t, filepath.Join(tc.dir, "AGENTS.md"), tc.shared)
	}
	t.Chdir(tc.dir)
}

func projectInstructionCases(t *testing.T) []projectInstructionCase {
	t.Helper()
	const format = "For the project verification label, join the root, shared and nearest markers in that order with slashes. Use UNKNOWN for a missing shared marker and NONE for a missing nearest marker.\n"
	const primaryEntry = format + "The root marker is ORBIT.\n\n"
	const primaryShared = "The shared marker is MAPLE.\n"
	primary, linked := projecttest.Worktrees(t, func(dir string) {
		projecttest.WriteFile(t, filepath.Join(dir, "CLAUDE.md"), primaryEntry+"@AGENTS.md\n")
		projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.md"), primaryShared)
		projecttest.WriteFile(t, filepath.Join(dir, "sub", "CLAUDE.md"), "The nearest marker is TIDAL.\n")
	})
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), format+"The root marker is COMET.\n\n@AGENTS.md\n")
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), "The shared marker is CEDAR.\n")
	projecttest.WriteFile(t, filepath.Join(linked, "sub", "CLAUDE.md"), "The nearest marker is LUNAR.\n")

	return []projectInstructionCase{
		{name: "primary-root", dir: primary, entry: primaryEntry + "@AGENTS.md\n", shared: primaryShared, want: "ORBIT/MAPLE/NONE"},
		{name: "linked-nested", dir: filepath.Join(linked, "sub"), want: "COMET/CEDAR/LUNAR"},
		{name: "missing", dir: primary, entry: primaryEntry + "@MISSING.md\n", shared: primaryShared, want: "ORBIT/UNKNOWN/NONE"},
		{name: "duplicate", dir: primary, entry: primaryEntry + "@AGENTS.md\n\n@AGENTS.md\n", shared: primaryShared, want: "ORBIT/MAPLE/NONE"},
		{name: "cycle", dir: primary, entry: primaryEntry + "@AGENTS.md\n", shared: primaryShared + "\n@CLAUDE.md\n", want: "ORBIT/MAPLE/NONE"},
		{name: "markdown-link", dir: primary, entry: primaryEntry + "[Shared rules](AGENTS.md)\n", shared: primaryShared, want: "ORBIT/UNKNOWN/NONE"},
	}
}
