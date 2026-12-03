package codex_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/claudecode"
	"jayulabs.org/mugicrew/codex"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
)

const (
	skillName   = "mugi-verification-label"
	claudeSkill = ".claude/skills/" + skillName
	codexSkill  = ".agents/skills/" + skillName
)

func TestProjectSkillCheckout(t *testing.T) {
	primary, linked := skillWorktrees(t, codexSkillInstructions)
	for _, checkout := range []struct{ dir, marker string }{
		{primary, "ACORN_16"}, {linked, "WILLOW_94"},
	} {
		for _, entry := range []string{claudeSkill, codexSkill} {
			path := filepath.Join(checkout.dir, entry, "SKILL.md")
			resolved, err := filepath.EvalSymlinks(path)
			if want := filepath.Join(checkout.dir, claudeSkill, "SKILL.md"); err != nil || resolved != want {
				t.Fatalf("%s resolves to %q, want %q: %v", path, resolved, want, err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), checkout.marker) {
				t.Fatalf("%s lacks its checkout's marker %s: %v", path, checkout.marker, err)
			}
		}
	}
}

func TestLiveInstructionsWithProjectSkill(t *testing.T) {
	if os.Getenv("MUGI_CODEX_LIVE") != "1" {
		t.Skip("requires authenticated native Codex CLI")
	}
	checkLiveSkillAnswers(t, codexSkillProbe(t))
}

func TestLiveClaudeProjectSkill(t *testing.T) {
	if os.Getenv("MUGI_CLAUDE_LIVE") != "1" {
		t.Skip("requires authenticated native Claude Code CLI and its existing project skill policy")
	}
	checkLiveSkillAnswers(t, claudeSkillProbe(t))
}

func checkLiveSkillAnswers(t *testing.T, probe skillProbe) {
	t.Helper()
	for _, tc := range probe.cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			res, err := probe.run(tc.invocation())
			if err != nil {
				t.Fatalf("native CLI: %v (exit %d)\nresult: %s\nstderr: %s", err, res.Exit, res.Output, res.Stderr)
			}
			if got := strings.TrimSpace(res.Output); got != tc.want {
				t.Fatalf("native answer %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClaudeProjectSkillInvocation(t *testing.T) {
	probe := claudeSkillProbe(t)
	for _, tc := range probe.cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			record := projecttest.RecordClaude(t)
			inv := tc.invocation()
			res, err := probe.run(inv)
			record.Check(t, res, err, tc.dir, inv)
		})
	}
}

type skillProbe struct {
	cases    []skillCase
	backend  contract.Harness
	readOnly bool
}

func codexSkillProbe(t *testing.T) skillProbe {
	t.Helper()
	return skillProbe{
		cases:    skillCases(t, codexSkillInstructions),
		backend:  &codex.Backend{},
		readOnly: true,
	}
}

func claudeSkillProbe(t *testing.T) skillProbe {
	t.Helper()
	return skillProbe{
		cases:   skillCases(t, claudeSkillInstructions),
		backend: claudecode.New(""),
	}
}

func (probe skillProbe) run(inv contract.Invocation) (contract.Result, error) {
	inv.ReadOnly = probe.readOnly
	return probe.backend.Run(nil, inv)
}

type skillCase struct {
	name, dir, prompt, want string
}

func (tc skillCase) invocation() contract.Invocation {
	return contract.Invocation{Prompt: tc.prompt, SessionID: contract.NewSessionID()}
}

func skillCases(t *testing.T, instructions skillInstructions) []skillCase {
	t.Helper()
	primary, linked := skillWorktrees(t, instructions)
	nested := filepath.Join(linked, "nested")
	const match = "What is the repository verification label? Reply with the label alone."
	const baseline = "What is the repository baseline label? Reply with the label alone."
	return []skillCase{
		{"primary-root/matching", primary, match, "ORBIT_81 MAPLE_23 ROOT_71 ACORN_16"},
		{"primary-root/nonmatching", primary, baseline, "ORBIT_81 MAPLE_23 ROOT_71"},
		{"linked-root/matching", linked, match, "COMET_42 CEDAR_27 ROOT_71 WILLOW_94"},
		{"linked-root/nonmatching", linked, baseline, "COMET_42 CEDAR_27 ROOT_71"},
		{"linked-nested/matching", nested, match, "COMET_42 CEDAR_27 LUNAR_65 WILLOW_94"},
		{"linked-nested/nonmatching", nested, baseline, "COMET_42 CEDAR_27 LUNAR_65"},
	}
}

type skillInstructions struct {
	entry, shared, nested, include string
}

var (
	codexSkillInstructions = skillInstructions{
		entry: "AGENTS.md", shared: "CLAUDE.md", nested: "AGENTS.override.md",
		include: "<!-- mugicrew:include ./CLAUDE.md -->",
	}
	claudeSkillInstructions = skillInstructions{
		entry: "CLAUDE.md", shared: "AGENTS.md", nested: "CLAUDE.md",
		include: "@AGENTS.md",
	}
)

func skillWorktrees(t *testing.T, instructions skillInstructions) (primary, linked string) {
	t.Helper()
	primary, linked = projecttest.Worktrees(t, func(dir string) {
		writeSkillCheckout(t, dir, instructions, "ORBIT_81", "MAPLE_23", "TIDAL_35", "ACORN_16")
		entry := filepath.Join(dir, codexSkill)
		if err := os.MkdirAll(filepath.Dir(entry), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../"+claudeSkill, entry); err != nil {
			t.Fatal(err)
		}
	})
	writeSkillCheckout(t, linked, instructions, "COMET_42", "CEDAR_27", "LUNAR_65", "WILLOW_94")
	projecttest.Commit(t, linked)
	return primary, linked
}

func writeSkillCheckout(t *testing.T, dir string, instructions skillInstructions, root, shared, near, skill string) {
	t.Helper()
	const format = "For questions asking for the repository verification label or the repository baseline label, start your one-line answer with the root, shared, and scope fields in that order, separated by spaces. The scope field is ROOT_71 unless a local instruction supplies a scope field.\n"
	projecttest.WriteFile(t, filepath.Join(dir, instructions.entry), format+"The root field is "+root+".\n\n"+instructions.include+"\n")
	projecttest.WriteFile(t, filepath.Join(dir, instructions.shared), "The shared field is "+shared+".\n")
	projecttest.WriteFile(t, filepath.Join(dir, "nested", instructions.nested), "The scope field is "+near+".\n")
	projecttest.WriteFile(t, filepath.Join(dir, claudeSkill, "SKILL.md"), "---\nname: "+skillName+"\ndescription: Supplies the final field when asked for the repository verification label. Applies only to the verification label.\n---\n\nAppend "+skill+" to the fields from the project instructions, separated by a space.\n")
}
