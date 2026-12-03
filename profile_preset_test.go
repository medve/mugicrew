package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/claudecode"
	"jayulabs.org/mugicrew/codex"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/registry"
)

const presetProfiles = `
[profiles.openai]
harness = "codex"

[profiles.anthropic]
harness = "claudecode"
`

func TestDoctorProfilesSelectsOneProvider(t *testing.T) {
	root := profilePresetRepo(t)
	writePresetFile(t, root, ".mugicrew/config.toml", presetProfiles)
	for _, tc := range []struct {
		name, binary, harness string
	}{
		{"openai", "codex", "codex"},
		{"anthropic", "claude", "claudecode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePresetFile(t, root, ".git/mugicrew/config.toml", "[kind_profiles]\ndefault = \""+tc.name+"\"\n")
			out, err := doctorProfilesIn(t, root, tc.binary)
			if err != nil || !strings.Contains(out, tc.name+" ("+tc.harness+")") {
				t.Fatalf("doctor profiles = %v\n%s", err, out)
			}
		})
	}
}

func TestDoctorProfilesReportsWinningOverrides(t *testing.T) {
	root := profilePresetRepo(t)
	const localDefault = "[kind_profiles]\ndefault = \"openai\"\n"
	const sharedDefault = "[kind_profiles]\ndefault = \"anthropic\"\n"
	const localFile = ".git/mugicrew/config.toml"
	const sharedFile = ".mugicrew/config.toml"
	writePresetFile(t, root, localFile, localDefault+"build = \"local-override\"\n")
	writePresetFile(t, root, sharedFile, sharedDefault+"build = \"shared-override\"\nsignal = \"anthropic\"\n"+presetProfiles)

	out, err := doctorProfilesIn(t, root, "codex")
	if err == nil || !strings.Contains(out, "build: kind_profiles.build in "+localFile+" selects \"local-override\"") ||
		!strings.Contains(out, "signal: kind_profiles.signal in "+sharedFile+" selects \"anthropic\"") ||
		strings.Contains(out, "shared-override") {
		t.Fatalf("doctor profiles = %v\n%s", err, out)
	}

	writePresetFile(t, root, localFile, localDefault)
	out, err = doctorProfilesIn(t, root, "codex")
	if err == nil || !strings.Contains(out, "build: kind_profiles.build in "+sharedFile+" selects \"shared-override\"") {
		t.Fatalf("doctor profiles after clearing local build = %v\n%s", err, out)
	}

	writePresetFile(t, root, sharedFile, sharedDefault+presetProfiles)
	out, err = doctorProfilesIn(t, root, "codex")
	if err != nil {
		t.Fatalf("doctor profiles after clearing shared overrides = %v\n%s", err, out)
	}
}

func TestDoctorProfilesUsesWinningDeclaration(t *testing.T) {
	root := profilePresetRepo(t)
	writePresetFile(t, root, ".mugicrew/config.toml", `
[kind_profiles]
default = "openai"
[profiles.openai]
harness = "claudecode"
`)
	writePresetFile(t, root, ".git/agent-profiles.toml", `
[profiles.openai]
harness = "codex"
`)
	out, err := doctorProfilesIn(t, root, "codex")
	if err != nil || !strings.Contains(out, "openai (codex) from .git/agent-profiles.toml") {
		t.Fatalf("doctor profiles = %v\n%s", err, out)
	}
}

func TestDoctorProfilesRefusesUnrunnableDefault(t *testing.T) {
	for _, tc := range []struct {
		name, local, binary, reason string
	}{
		{"empty", "[kind_profiles]\ndefault = \"\"\n", "claude", "Set kind_profiles.default to an explicit Workspace Agent Profile."},
		{"absent", "[kind_profiles]\ndefault = \"missing\"\n", "claude", `profile "missing": not declared`},
		{"bad table", "[profiles.anthropic]\nmodel = \"sonnet\"\n", "claude", `profile "anthropic": declared unusable:`},
		{"missing binary", "[kind_profiles]\ndefault = \"openai\"\n", "claude", `profile "openai": codex not on PATH (from .mugicrew/config.toml)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := profilePresetRepo(t)
			writePresetFile(t, root, ".mugicrew/config.toml", "[kind_profiles]\ndefault = \"anthropic\"\n"+presetProfiles)
			writePresetFile(t, root, ".git/mugicrew/config.toml", tc.local)
			out, err := doctorProfilesIn(t, root, tc.binary)
			if err == nil || !strings.Contains(out, tc.reason) {
				t.Fatalf("doctor profiles = %v\n%s", err, out)
			}
		})
	}
}

func TestWorkspaceDefaultSwitchRoutesNewSessions(t *testing.T) {
	root := profilePresetRepo(t)
	t.Setenv("OE_ROOT", root)
	writePresetFile(t, root, ".mugicrew/config.toml", presetProfiles)
	codexPath := presetProviderPath(t, "codex")
	claudePath := presetProviderPath(t, "claude")
	for _, tc := range []struct {
		name, path string
		backend    contract.Harness
	}{
		{"openai", codexPath, &codex.Backend{}},
		{"anthropic", claudePath, &claudecode.Backend{}},
	} {
		t.Setenv("PATH", tc.path)
		writePresetFile(t, root, ".git/mugicrew/config.toml", "[kind_profiles]\ndefault = \""+tc.name+"\"\n")
		for _, kind := range registry.SessionKinds() {
			ctx, name, err := ctxForKind(root, kind)
			if err != nil || name != tc.name || !reflect.DeepEqual(ctx.Harness(), tc.backend) {
				t.Fatalf("%s with default %s: ctx %T, name %q, error %v", kind, tc.name, ctx, name, err)
			}
		}
	}

	// A recorded Codex session still needs Codex after switching new launches to Claude.
	if _, err := ctxForProfile(root, "openai"); err == nil || !strings.Contains(err.Error(), "codex not on PATH") {
		t.Fatalf("resolve recorded Codex profile without Codex on PATH: %v", err)
	}
	t.Setenv("PATH", codexPath)
	resumed, err := ctxForProfile(root, "openai")
	if err != nil || !reflect.DeepEqual(resumed.Harness(), &codex.Backend{}) {
		t.Fatalf("resolve recorded Codex profile with Claude as default: %T, %v", resumed, err)
	}
}

func profilePresetRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return root
}

func writePresetFile(t *testing.T, root, relativePath, contents string) {
	t.Helper()
	path := filepath.Join(root, relativePath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func doctorProfilesIn(t *testing.T, root, provider string) (string, error) {
	t.Helper()
	bin := presetProviderPath(t, provider)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "doctor", "profiles")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "MUGICREW_TEST_MAIN=1", "PATH="+bin, "OE_ROOT="+root)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func presetProviderPath(t *testing.T, provider string) string {
	t.Helper()
	bin := t.TempDir()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, provider), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}
