package codex

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
)

const includeClaude = "<!-- mugicrew:include ./CLAUDE.md -->\n"

// Stub the Codex sandbox at the process boundary. The parent fixture can read
// the files. Only the child sees the simulated denial.
const fixtureSandboxRead = `
while [ "$1" = -c ]; do
	shift 2
done
if [ "$1" = sandbox ]; then
	shift
	if [ -n "$MUGI_TEST_LEGACY_SANDBOX" ]; then
		if [ "$1" = --help ]; then
			printf '%s\n' 'Usage: codex sandbox <COMMAND>'
			exit 0
		fi
		[ "$1" = "$MUGI_TEST_LEGACY_SANDBOX" ] || exit 2
		shift
	fi
	[ "$1" = -- ] && [ "$2" = /bin/sh ] && [ "$5" = mugicrew-instruction ] || exit 2
	case "$6" in
		*/denied/CLAUDE.md|*/denied/AGENTS.md) exit 1 ;;
	esac
	shift
	exec "$@"
fi
`

func instructionWorktrees(t *testing.T) (primary, linked string) {
	t.Helper()
	primary = t.TempDir()
	linked = filepath.Join(t.TempDir(), "linked")
	projecttest.Git(t, primary, "init", "-q", "--template=")
	projecttest.Git(t, primary, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Fixture", "--allow-empty")
	projecttest.Git(t, primary, "worktree", "add", "-q", "--detach", linked)
	return primary, linked
}

func TestInstructionWorktreesIgnoreCallerGitDir(t *testing.T) {
	callerGitDir := filepath.Join(t.TempDir(), "caller.git")
	t.Setenv("GIT_DIR", callerGitDir)

	primary, linked := instructionWorktrees(t)

	if _, err := os.Stat(callerGitDir); !os.IsNotExist(err) {
		t.Fatalf("Git touched the caller's metadata path (stat error: %v)", err)
	}
	for _, checkout := range []string{primary, linked} {
		if _, err := os.Stat(filepath.Join(checkout, ".git")); err != nil {
			t.Fatalf("fixture checkout has no Git metadata: %v", err)
		}
	}
}

func recordCodexPrompt(t *testing.T, cwd string, docs ...string) string {
	t.Helper()
	bin := t.TempDir()
	record := filepath.Join(bin, "prompt")
	snapshot := filepath.Join(bin, "snapshot")
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	project := "# AGENTS.md instructions for " + cwd + "\n\n<INSTRUCTIONS>\n" + strings.Join(docs, "\n\n") + "\n</INSTRUCTIONS>"
	body, err := json.Marshal([]any{map[string]any{
		"type": "message", "role": "user",
		"content": []any{map[string]string{"type": "input_text", "text": project}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, snapshot, string(body))
	projecttest.WriteFile(t, filepath.Join(bin, "codex"), `#!/bin/sh
if [ "$1" = debug ]; then
	exec /bin/cat "$MUGI_TEST_SNAPSHOT"
fi
`+fixtureSandboxRead+`
if [ "$1" = exec ]; then
	/bin/cat > "$MUGI_TEST_PROMPT"
else
	for prompt do :; done
	printf '%s' "$prompt" > "$MUGI_TEST_PROMPT"
fi
printf '%s\n' '{"type":"turn.completed"}'
`)
	if err := os.Chmod(filepath.Join(bin, "codex"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MUGI_TEST_PROMPT", record)
	t.Setenv("MUGI_TEST_SNAPSHOT", snapshot)
	return record
}

// Use the installed CLI for its native instruction discovery and record the
// launch at the process boundary, without starting an authenticated turn.
func nativeInstructionPolicies(t *testing.T, check func(*testing.T, string, *Backend, string)) {
	t.Helper()
	native, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("requires native Codex CLI")
	}
	help := exec.Command(native, "debug", "prompt-input", "--help")
	help.Env = []string{"PATH=" + os.Getenv("PATH"), "CODEX_HOME=" + t.TempDir()}
	if err := help.Run(); err != nil {
		t.Skip("requires the native Codex prompt-input diagnostic")
	}
	for _, policy := range []string{"trusted", "untrusted", "disabled"} {
		t.Run(policy, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			projecttest.Git(t, dir, "init", "-q", "--template=")
			source := includeClaude
			want := ""
			if policy == "trusted" {
				want = "PROFILE_SHARED_RULE"
			} else {
				source += "\n<!-- mugicrew:include missing/CLAUDE.md -->\n"
			}
			projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.md"), source)
			projecttest.WriteFile(t, filepath.Join(dir, "CLAUDE.md"), "PROFILE_SHARED_RULE")
			home := t.TempDir()
			config := "project_doc_max_bytes = 0\n"
			if policy != "disabled" {
				config = "[projects." + strconv.Quote(dir) + "]\ntrust_level = " + strconv.Quote(policy) + "\n"
			}
			projecttest.WriteFile(t, filepath.Join(home, "config.toml"), config)
			projecttest.WriteFile(t, filepath.Join(home, "AGENTS.md"), "GLOBAL_RULE\n")
			bin := t.TempDir()
			projecttest.WriteFile(t, filepath.Join(bin, "codex"), `#!/bin/sh
if [ "$1" = debug ]; then
	exec /usr/bin/env -i PATH="$PATH" HOME="$CODEX_HOME" CODEX_HOME="$CODEX_HOME" "$MUGI_NATIVE_CODEX" "$@"
fi
`+fixtureSandboxRead+`
/bin/cat > "$MUGI_TEST_PROMPT"
printf '%s\n' '{"type":"turn.completed"}'
`)
			if err := os.Chmod(filepath.Join(bin, "codex"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			defaultHome := t.TempDir()
			projecttest.WriteFile(t, filepath.Join(defaultHome, "config.toml"), "project_doc_max_bytes = 0\n")
			t.Setenv("CODEX_HOME", defaultHome)
			check(t, dir, &Backend{Env: map[string]string{
				"CODEX_HOME": home, "MUGI_NATIVE_CODEX": native,
				"MUGI_TEST_PROMPT": filepath.Join(bin, "prompt"),
			}}, want)
		})
	}
}

func TestAFKHonorsNativeInstructionPolicy(t *testing.T) {
	nativeInstructionPolicies(t, func(t *testing.T, dir string, backend *Backend, want string) {
		t.Chdir(dir)
		if _, err := backend.Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true}); err != nil {
			t.Fatal(err)
		}
		prompt, err := os.ReadFile(backend.Env["MUGI_TEST_PROMPT"])
		if err != nil {
			t.Fatal(err)
		}
		checkPolicyPrompt(t, string(prompt), want)
	})
}

func TestNewHITLHonorsNativeInstructionPolicy(t *testing.T) {
	nativeInstructionPolicies(t, func(t *testing.T, dir string, backend *Backend, want string) {
		launch, err := backend.LaunchCommand(contract.Invocation{Prompt: "crew prompt", ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		args, err := launch.(contract.AgentCommand).ArgvIn(dir)
		if err != nil {
			t.Fatal(err)
		}
		checkPolicyPrompt(t, args[len(args)-1], want)
	})
}

func TestHITLIncludesInstructionsThroughNativeSandbox(t *testing.T) {
	native, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("requires native Codex CLI")
	}
	_, linked := instructionWorktrees(t)
	dir, err := filepath.EvalSymlinks(linked)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	projecttest.WriteFile(t, filepath.Join(home, "config.toml"),
		"[projects."+strconv.Quote(dir)+"]\ntrust_level = \"trusted\"\n")
	const marker = "NATIVE_SANDBOX_SHARED_RULE"
	projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(dir, "CLAUDE.md"), marker)

	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, native, args...)
		cmd.Dir = dir
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	version, err := run("--version")
	if err != nil {
		t.Fatalf("Codex version: %v\n%s", err, version)
	}
	help, err := run("sandbox", "--help")
	if err != nil {
		t.Fatalf("Codex sandbox help: %v\n%s", err, help)
	}
	sandbox := []string{"-c", "sandbox_mode=\"read-only\"", "sandbox"}
	switch {
	case strings.Contains(help, "Usage: codex sandbox [OPTIONS] [COMMAND]"):
	case strings.Contains(help, "Usage: codex sandbox <COMMAND>"):
		sandbox = append(sandbox, legacySandboxPlatform())
	default:
		t.Skipf("%s does not advertise a supported sandbox command", strings.TrimSpace(version))
	}
	// Require native discovery in both cases: a missing project instruction
	// must not accidentally satisfy the denied-read assertion.
	loader := instructionLoader{cwd: dir, exe: native, env: os.Environ()}
	if !strings.Contains(loader.nativeProjectInstructions(), strings.TrimSpace(includeClaude)) {
		t.Fatal("native Codex did not discover the fixture include")
	}
	out, err := run(append(sandbox, "--", "/bin/cat", "CLAUDE.md")...)
	hostDenied := err != nil && (runtime.GOOS == "linux" && strings.Contains(out, "bwrap: No permissions to create a new namespace") ||
		runtime.GOOS == "darwin" && strings.Contains(out, "sandbox-exec: sandbox_apply: Operation not permitted"))
	if !hostDenied && (err != nil || !strings.Contains(out, marker)) {
		t.Fatalf("native sandbox preflight: %v\n%s", err, out)
	}

	launch, err := (&Backend{}).LaunchCommand(contract.Invocation{Prompt: "crew prompt", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	args, err := launch.(contract.AgentCommand).ArgvIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	prompt := args[len(args)-1]
	if hostDenied {
		if prompt != "crew prompt"+notes {
			t.Fatal("launch imported unverified instructions after the host denied the sandbox read")
		}
		t.Log("verified denied sandbox read; positive native read requires a host that permits the sandbox")
	} else if !strings.Contains(prompt, marker) {
		t.Fatal("launch prompt omitted the marker from the native sandbox")
	}
}

func legacySandboxPlatform() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func checkPolicyPrompt(t *testing.T, got, want string) {
	t.Helper()
	if want == "" && got != "crew prompt"+notes ||
		want != "" && (!strings.Contains(got, want) || strings.Contains(got, "GLOBAL_RULE")) {
		t.Fatal("the launch prompt does not reflect the native instruction policy")
	}
}

func TestAFKIncludesSharedInstructionsFromLinkedCheckout(t *testing.T) {
	t.Run("host-selected sandbox", checkAFKIncludesSharedInstructionsFromLinkedCheckout)
	t.Run("legacy platform sandbox", func(t *testing.T) {
		t.Setenv("MUGI_TEST_LEGACY_SANDBOX", legacySandboxPlatform())
		checkAFKIncludesSharedInstructionsFromLinkedCheckout(t)
	})
}

func checkAFKIncludesSharedInstructionsFromLinkedCheckout(t *testing.T) {
	t.Helper()
	primary, linked := instructionWorktrees(t)
	projecttest.WriteFile(t, filepath.Join(primary, "CLAUDE.md"), "PRIMARY_CHECKOUT")
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), "LINKED_CHECKOUT")
	t.Chdir(linked)
	record := recordCodexPrompt(t, linked, includeClaude)

	backend := &Backend{Env: map[string]string{
		"PATH": t.TempDir() + string(os.PathListSeparator) + os.Getenv("PATH"),
	}}
	if _, err := backend.Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "LINKED_CHECKOUT") || strings.Contains(string(prompt), "PRIMARY_CHECKOUT") {
		t.Fatalf("wrong checkout supplied shared instructions: %q", prompt)
	}
}

func TestAFKPromptStatesSameScopeIncludePrecedence(t *testing.T) {
	_, linked := instructionWorktrees(t)
	source := includeClaude + "<!-- mugicrew:include rules/CLAUDE.md -->\n"
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), source)
	const first = "Use FIRST as the verification word."
	const last = "Use LAST as the verification word."
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), first)
	projecttest.WriteFile(t, filepath.Join(linked, "rules/CLAUDE.md"), last)
	t.Chdir(linked)
	record := recordCodexPrompt(t, linked, source)

	if _, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	const precedence = "Within a scope, later included files in the order shown take precedence over earlier ones."
	_, guidance, hasPrecedence := strings.Cut(string(prompt), precedence)
	_, later, hasFirst := strings.Cut(guidance, first)
	if !hasPrecedence || !hasFirst || !strings.Contains(later, last) {
		t.Fatalf("want explicit same-scope precedence followed by the first and last included rules in directive order, got %q", prompt)
	}
}

func TestAFKDoesNotAttributeIdenticalNativeTextToCheckout(t *testing.T) {
	for _, placement := range []string{"ancestor outside checkout", "unresolvable nested override"} {
		t.Run(placement, func(t *testing.T) {
			outer := t.TempDir()
			checkout := filepath.Join(outer, "checkout")
			projecttest.WriteFile(t, filepath.Join(checkout, "AGENTS.md"), includeClaude)
			projecttest.Git(t, checkout, "init", "-q", "--template=")
			projecttest.WriteFile(t, filepath.Join(checkout, "CLAUDE.md"), "CHECKOUT_RULE")

			cwd := checkout
			if placement == "ancestor outside checkout" {
				// A native root above the checkout can exhaust its budget on
				// the outer document before it reaches the checkout.
				projecttest.WriteFile(t, filepath.Join(outer, "AGENTS.md"), includeClaude)
			} else {
				// With the nested directory as native root, the override is
				// the only document. Its target is outside the checkout.
				outside := filepath.Join(outer, "external", "AGENTS.override.md")
				projecttest.WriteFile(t, outside, includeClaude)
				cwd = filepath.Join(checkout, "nested")
				if err := os.Mkdir(cwd, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(cwd, "AGENTS.override.md")); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(cwd)
			record := recordCodexPrompt(t, cwd, includeClaude)

			if _, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true}); err != nil {
				t.Fatal(err)
			}
			prompt, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(prompt), "CHECKOUT_RULE") {
				t.Fatal("a matching body from an ambiguous discovery root activated a checkout include")
			}
		})
	}
}

func TestAFKInstructionProbesUseAutomaticReviewPolicy(t *testing.T) {
	_, linked := instructionWorktrees(t)
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), "REVIEW_POLICY_RULE")
	t.Chdir(linked)
	record := recordCodexPrompt(t, linked, includeClaude)

	// Stand in for a Codex installation that only supplies these instructions
	// to the selected policy. Check both the native and sandbox probes.
	bin := filepath.Dir(record)
	exe := filepath.Join(bin, "codex")
	if err := os.Rename(exe, filepath.Join(bin, "codex-fixture")); err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, exe, `#!/bin/sh
if [ "$1" = exec ]; then
	case " $* " in *' --approve-for-me '*) ;; *) exit 2 ;; esac
else
	case " $* " in *' -c approvals_reviewer="auto_review" '*) ;; *) exit 2 ;; esac
fi
exec "${0%/*}/codex-fixture" "$@"
`)
	if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	backend := &Backend{Env: map[string]string{"MUGICREW_CODEX_APPROVE_FOR_ME": "1"}}
	if _, err := backend.Run(nil, contract.Invocation{Prompt: "crew prompt"}); err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "REVIEW_POLICY_RULE") {
		t.Fatal("the instruction probes missed the launch's automatic review policy")
	}
}

func TestAFKKeepsRootIncludeWithBlankNestedOverride(t *testing.T) {
	_, linked := instructionWorktrees(t)
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), "ROOT_RULE")
	projecttest.WriteFile(t, filepath.Join(linked, "nested/AGENTS.override.md"), "\n \t\u00a0\n")
	projecttest.WriteFile(t, filepath.Join(linked, "nested/AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "nested/CLAUDE.md"), "NESTED_RULE")
	nested := filepath.Join(linked, "nested")
	t.Chdir(nested)
	record := recordCodexPrompt(t, nested, includeClaude)

	if _, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "ROOT_RULE") || strings.Contains(string(prompt), "NESTED_RULE") {
		t.Fatalf("want only the root include with a blank nested override, got %q", prompt)
	}
}

func TestInstructionIncludesHonorSandboxReads(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-q", "--template=")
	source := "<!-- mugicrew:include denied/CLAUDE.md -->\n" +
		"<!-- mugicrew:include alias/CLAUDE.md -->\n" +
		"<!-- mugicrew:include allowed/CLAUDE.md -->\n"
	projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.md"), source)
	projecttest.WriteFile(t, filepath.Join(dir, "denied/CLAUDE.md"), "DENIED_RULE")
	projecttest.WriteFile(t, filepath.Join(dir, "allowed/CLAUDE.md"), "ALLOWED_RULE")
	if err := os.Symlink("denied", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	record := recordCodexPrompt(t, dir, source)

	for _, run := range []string{"AFK", "HITL"} {
		t.Run(run, func(t *testing.T) {
			backend := &Backend{}
			inv := contract.Invocation{Prompt: "crew prompt", ReadOnly: true}
			var prompt string
			if run == "AFK" {
				if _, err := backend.Run(nil, inv); err != nil {
					t.Fatal(err)
				}
				body, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				prompt = string(body)
			} else {
				launch, err := backend.LaunchCommand(inv)
				if err != nil {
					t.Fatal(err)
				}
				args, err := launch.(contract.AgentCommand).ArgvIn(dir)
				if err != nil {
					t.Fatal(err)
				}
				prompt = args[len(args)-1]
			}
			if !strings.Contains(prompt, "ALLOWED_RULE") || strings.Contains(prompt, "DENIED_RULE") {
				t.Fatal("the prompt must include the allowed rule and omit the denied rule")
			}
		})
	}
}

func TestAFKMatchesNativeSnapshotAgainstSandboxSource(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-q", "--template=")
	projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.md"), "Earlier source contents\n")
	projecttest.WriteFile(t, filepath.Join(dir, "CLAUDE.md"), "SHARED_RULE")
	projecttest.WriteFile(t, filepath.Join(dir, "source-snapshot"), includeClaude)
	t.Chdir(dir)
	record := recordCodexPrompt(t, dir, includeClaude)

	// Make the source match the diagnostic again by the time the sandbox
	// opens it, without changing its identity.
	exe := filepath.Join(filepath.Dir(record), "codex")
	if err := os.Rename(exe, exe+"-fixture"); err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, exe, `#!/bin/sh
case " $* " in
	*' sandbox --help '*) /bin/cat source-snapshot > AGENTS.md || exit 1 ;;
esac
exec "$0-fixture" "$@"
`)
	if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "SHARED_RULE") {
		t.Fatal("the sandbox source matched the native snapshot but its include was inactive")
	}
}

func TestAFKDisablesIncludesWhenSelectedSourceIsDenied(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-q", "--template=")
	projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(dir, "CLAUDE.md"), "SHARED_RULE")
	const nestedDoc = "Nearest scope rules\n"
	for _, scope := range []string{"allowed", "denied"} {
		t.Run(scope, func(t *testing.T) {
			nested := filepath.Join(dir, scope)
			projecttest.WriteFile(t, filepath.Join(nested, "AGENTS.md"), nestedDoc)
			t.Chdir(nested)
			record := recordCodexPrompt(t, nested, includeClaude, nestedDoc)

			if _, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true}); err != nil {
				t.Fatal(err)
			}
			prompt, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(prompt), "SHARED_RULE") != (scope == "allowed") {
				t.Fatalf("the root include did not reflect sandbox access to the %s source", scope)
			}
		})
	}
}

func TestAFKInstructionIncludes(t *testing.T) {
	for _, tc := range []struct {
		name, source, override, shared, rules, nestedFile, wantError string
		alias, aliasOf                                               string
		count                                                        int
	}{
		{name: "duplicate and normalized path", source: includeClaude + "\n<!-- mugicrew:include rules/../CLAUDE.md -->\n", shared: "SHARED_RULE", rules: "UNUSED_RULE", count: 1},
		{name: "same file included twice", source: includeClaude + "<!-- mugicrew:include rules/CLAUDE.md -->\n", shared: "SHARED_RULE", alias: "rules/CLAUDE.md", aliasOf: "CLAUDE.md", count: 1},
		{name: "missing", source: includeClaude, wantError: "CLAUDE.md"},
		{name: "transitive", source: includeClaude, shared: "<!-- mugicrew:include rules/CLAUDE.md -->\n", rules: "SHARED_RULE", count: 1},
		{name: "cycle", source: includeClaude, shared: "<!-- mugicrew:include rules/CLAUDE.md -->\n", rules: "<!-- mugicrew:include ../CLAUDE.md -->\n", wantError: "cycle"},
		{name: "cycle through an alias", source: includeClaude, shared: "<!-- mugicrew:include rules/CLAUDE.md -->\n", alias: "rules/CLAUDE.md", aliasOf: "CLAUDE.md", wantError: "cycle"},
		{name: "override", source: includeClaude, override: "Use the override.\n", shared: "SHARED_RULE"},
		{name: "override includes", source: "Use the standard file.\n", override: includeClaude, shared: "SHARED_RULE", count: 1},
		{name: "Markdown link", source: "[Shared rules](CLAUDE.md)\n", shared: "SHARED_RULE"},
		{name: "code fence", source: "```md\n" + includeClaude + "```\n", shared: "SHARED_RULE"},
		{name: "lexical escape", source: "<!-- mugicrew:include ../CLAUDE.md -->\n", wantError: "repository-local"},
		{name: "symlink escape", source: "<!-- mugicrew:include outside/CLAUDE.md -->\n", wantError: "repository-local"},
		{name: "parent segment after symlink escape", source: "<!-- mugicrew:include outside/../CLAUDE.md -->\n", shared: "SHARED_RULE", wantError: "repository-local"},
		{name: "global config", source: "<!-- mugicrew:include .codex/CLAUDE.md -->\n", wantError: "repository-local"},
		{name: "non-policy file", source: "<!-- mugicrew:include .env -->\n", wantError: "CLAUDE.md"},
		{name: "binary content", source: includeClaude, shared: "invalid\x00content", wantError: "UTF-8 text"},
		{name: "two scopes", source: includeClaude, shared: "SHARED_RULE", nestedFile: "AGENTS.md", wantError: "multiple scopes"},
		{name: "same file included at two scopes", source: "<!-- mugicrew:include rules/CLAUDE.md -->\n", shared: "SHARED_RULE", nestedFile: "AGENTS.md", alias: "rules/CLAUDE.md", aliasOf: "CLAUDE.md", wantError: "multiple scopes"},
		{name: "already native in a nearer scope", source: "<!-- mugicrew:include nested/CLAUDE.md -->\n", nestedFile: "CLAUDE.md", wantError: "also supplies native instructions"},
		{name: "alias already native in a nearer scope", source: "<!-- mugicrew:include rules/CLAUDE.md -->\n", nestedFile: "CLAUDE.md", alias: "rules/CLAUDE.md", aliasOf: "nested/CLAUDE.md", wantError: "also supplies native instructions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			projecttest.Git(t, dir, "init", "-q", "--template=")
			projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.md"), tc.source)
			if tc.rules != "" {
				projecttest.WriteFile(t, filepath.Join(dir, "rules/CLAUDE.md"), tc.rules)
			}
			projecttest.WriteFile(t, filepath.Join(dir, ".codex/CLAUDE.md"), "GLOBAL_RULE")
			outside := t.TempDir()
			projecttest.WriteFile(t, filepath.Join(outside, "CLAUDE.md"), "OUTSIDE_RULE")
			if err := os.Symlink(outside, filepath.Join(dir, "outside")); err != nil {
				t.Fatal(err)
			}
			if tc.shared != "" {
				projecttest.WriteFile(t, filepath.Join(dir, "CLAUDE.md"), tc.shared)
			}
			if tc.override != "" {
				projecttest.WriteFile(t, filepath.Join(dir, "AGENTS.override.md"), tc.override)
			}
			if tc.nestedFile != "" {
				projecttest.WriteFile(t, filepath.Join(dir, "nested", tc.nestedFile), "<!-- mugicrew:include ../CLAUDE.md -->\n")
			}
			if tc.alias != "" {
				alias := filepath.Join(dir, tc.alias)
				if err := os.MkdirAll(filepath.Dir(alias), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(filepath.Join(dir, tc.aliasOf), alias); err != nil {
					t.Fatal(err)
				}
			}
			if tc.nestedFile != "" {
				dir = filepath.Join(dir, "nested")
			}
			t.Chdir(dir)
			source := tc.source
			if tc.override != "" {
				source = tc.override
			}
			docs := []string{source}
			if tc.nestedFile != "" {
				docs = append(docs, "<!-- mugicrew:include ../CLAUDE.md -->\n")
			}
			record := recordCodexPrompt(t, dir, docs...)
			_, err := (&Backend{}).Run(nil, contract.Invocation{Prompt: "crew prompt", ReadOnly: true})
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("want error containing %q, got %v", tc.wantError, err)
				}
				if _, err := os.Stat(record); !os.IsNotExist(err) {
					t.Fatalf("Codex launched with an invalid reference: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			prompt, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if count := strings.Count(string(prompt), "SHARED_RULE"); count != tc.count {
				t.Fatalf("got %d copies of the shared rule, want %d", count, tc.count)
			}
		})
	}
}

func TestNewHITLIncludesInstructionsFromSessionPlacement(t *testing.T) {
	primary, linked := instructionWorktrees(t)
	projecttest.WriteFile(t, filepath.Join(primary, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(primary, "CLAUDE.md"), "PRIMARY_RULE")
	projecttest.WriteFile(t, filepath.Join(linked, "AGENTS.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "CLAUDE.md"), "LINKED_RULE")
	projecttest.WriteFile(t, filepath.Join(linked, "nested/AGENTS.override.md"), includeClaude)
	projecttest.WriteFile(t, filepath.Join(linked, "nested/CLAUDE.md"), "NEAR_RULE")
	t.Chdir(primary)
	nested := filepath.Join(linked, "nested")
	hostPATH := os.Getenv("PATH")
	record := recordCodexPrompt(t, nested, includeClaude, includeClaude)
	backend := &Backend{Env: map[string]string{"PATH": os.Getenv("PATH")}}
	decoy := t.TempDir()
	decoyPath := filepath.Join(decoy, "codex")
	projecttest.WriteFile(t, decoyPath, "#!/bin/sh\nexit 42\n")
	if err := os.Chmod(decoyPath, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", decoy+string(os.PathListSeparator)+hostPATH)

	launch, err := backend.LaunchCommand(contract.Invocation{Prompt: "crew prompt", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	agent := launch.(contract.AgentCommand)
	args, err := agent.ArgvIn(nested)
	if err != nil {
		t.Fatal(err)
	}
	// The pane resolves bare commands only after applying the profile env.
	t.Setenv("PATH", agent.Env["PATH"])
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = nested
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(data)
	root := strings.Index(prompt, "LINKED_RULE")
	near := strings.Index(prompt, "NEAR_RULE")
	if root < 0 || near <= root || strings.Contains(prompt, "PRIMARY_RULE") {
		t.Fatalf("wrong scopes in the HITL prompt: %q", prompt)
	}
}
