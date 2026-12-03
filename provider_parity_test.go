package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/loop"
)

const (
	parityGreeting    = "Hello from MugiCrew"
	parityCanary      = "provider-parity-fixture-canary"
	parityPrefix      = "parity"
	paritySignalTitle = "Update the greeting"
)

type parityProviderFixture struct {
	profile string
	harness string
	cli     string
}

var (
	parityCodex    = parityProviderFixture{profile: "openai", harness: "codex", cli: "codex"}
	parityClaude   = parityProviderFixture{profile: "anthropic", harness: "claudecode", cli: "claude"}
	parityProfiles = fmt.Sprintf(`
[profiles.%s]
harness = %q

[profiles.%s]
harness = %q
`, parityCodex.profile, parityCodex.harness, parityClaude.profile, parityClaude.harness)
)

func TestProviderParity(t *testing.T) {
	if os.Getenv("MUGICREW_PROVIDER_PARITY") != "1" {
		t.Skip("set MUGICREW_PROVIDER_PARITY=1 to run the disposable provider fixture")
	}
	root, seed, initial := seedParityFixture(t)

	for _, scenario := range []struct {
		provider parityProviderFixture
		outcome  string
	}{
		{parityCodex, "landed"},
		{parityClaude, "landed"},
		{parityCodex, "gate failure"},
		{parityClaude, "provider failure"},
	} {
		provider := scenario.provider
		t.Run(provider.profile+"/"+scenario.outcome, func(t *testing.T) {
			f := cloneParityFixture(t, root, seed, initial)
			f.installStubs(provider.cli, scenario.outcome)
			f.configureProfile(provider)
			f.initGraph()
			f.lifecycle(initial, provider.profile, scenario.outcome, f.fixtureSession)
		})
	}
}

func TestParityReviewedPinRejectsGateChange(t *testing.T) {
	f := newParityFixture(t, t.TempDir(), "/usr/bin/true", "")
	f.must("git", "init", "-b", "main")
	f.write("greeting.txt", "Hello\n", 0600)
	f.write("check.sh", "exit 1\n", 0700)
	f.must("git", "add", ".")
	f.must("git", "commit", "-m", "Seed fixture")
	initial := f.must("git", "rev-parse", "HEAD")
	f.write("greeting.txt", parityGreeting+"\n", 0600)
	f.must("git", "commit", "-am", "Change the greeting")
	if err := f.checkReviewedFiles(initial, f.must("git", "rev-parse", "HEAD")); err != nil {
		t.Fatal(err)
	}
	f.write("check.sh", "exit 0\n", 0700)
	f.must("git", "commit", "-a", "--amend", "--no-edit")
	if err := f.checkReviewedFiles(initial, f.must("git", "rev-parse", "HEAD")); err == nil {
		t.Fatal("accepted a reviewed pin that also changes the gate script")
	}
}

func seedParityFixture(t *testing.T) (string, parityFixture, string) {
	t.Helper()
	// Keep temp paths canonical and short on macOS, including linked worktrees.
	root, err := os.MkdirTemp("/tmp", "mugi-parity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	goBinary, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "mugicrew")
	out, err := exec.Command(goBinary, "build", "-o", binary, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build MugiCrew: %v\n%s", err, out)
	}
	check, err := os.ReadFile("testdata/provider-parity/check.sh")
	if err != nil {
		t.Fatal(err)
	}

	seed := newParityFixture(t, filepath.Join(root, "seed"), binary, self)
	seed.must("git", "init", "-b", "main")
	seed.write("greeting.txt", "Hello\n", 0600)
	seed.write("check.sh", string(check), 0700)
	seed.write(".gitignore", "/.beads/\n/.beads.gate.lock\n", 0600)
	seed.write(".mugicrew/config.toml", "land_strategy = \"local\"\ngate_command = \"sh check.sh\"\n[approvals]\nauto_approve = false\n", 0600)
	seed.installProjectInstructions()
	seed.must("git", "add", ".")
	seed.must("git", "commit", "-m", "Seed provider parity fixture")
	initial := seed.must("git", "rev-parse", "main")

	return root, seed, initial
}

func cloneParityFixture(t *testing.T, root string, seed parityFixture, initial string) parityFixture {
	t.Helper()
	f := newParityFixture(t, filepath.Join(root, strings.ReplaceAll(t.Name(), "/", "-")), seed.tool("mugicrew"), seed.self)
	f.must("git", "clone", "--no-local", "--", seed.repo, ".")
	f.must("git", "remote", "remove", "origin")
	f.equal("seed commit", initial, f.must("git", "rev-parse", "main"))
	f.equal("Git remotes", "", f.must("git", "remote"))
	return f
}

type parityFixture struct {
	t               *testing.T
	dir, repo, self string
	path            string
	env             []string
	native          bool
}

type parityLaunch struct {
	Branch, Cwd, CommonDir string
}

// The same observer runs immediately before either lane starts its selected CLI.
// It leaves the CLI's stdin, stdout and arguments untouched.
const parityObserveLaunch = `if [ "$PARITY_OBSERVE_LAUNCH" = 1 ]; then
    MUGICREW_PARITY_CHILD=observe "$PARITY_TEST_BINARY" || exit 67
fi
`

func newParityFixture(t *testing.T, dir, binary, self string) parityFixture {
	t.Helper()
	f := parityFixture{t: t, dir: dir, repo: filepath.Join(dir, "repo"), self: self}
	for _, name := range []string{"bin", "home", "tmp", "repo"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(binary, filepath.Join(dir, "bin", "mugicrew")); err != nil {
		t.Fatal(err)
	}
	// Construct an allowlisted environment. In particular, neither provider nor
	// Git or Beads can inherit the caller's credential or routing configuration.
	dirs := []string{filepath.Join(dir, "bin")}
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(entry) {
			dirs = append(dirs, entry)
		}
	}
	f.path = strings.Join(dirs, string(os.PathListSeparator))
	f.env = []string{
		"PATH=" + f.path,
		"HOME=" + filepath.Join(dir, "home"),
		"TMPDIR=" + filepath.Join(dir, "tmp"),
		"SHELL=/bin/sh", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Parity Fixture", "GIT_AUTHOR_EMAIL=parity@example.invalid",
		"GIT_COMMITTER_NAME=Parity Fixture", "GIT_COMMITTER_EMAIL=parity@example.invalid",
		"BEADS_ACTOR=parity-fixture", "BEADS_DIR=" + filepath.Join(f.repo, ".beads"),
		"BD_DISABLE_METRICS=1", "MUGICREW_POLL_INTERVAL=1s",
		"PARITY_ROOT=" + f.repo, "PARITY_TEST_BINARY=" + self,
	}
	return f
}

func (f parityFixture) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	if !filepath.IsAbs(name) {
		if binary, err := parityExecutable(f.path, name); err == nil {
			name = binary
		} else {
			name = filepath.Join(f.dir, "missing-tool", name)
		}
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = f.repo, f.env
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func (f parityFixture) run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := f.command(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (f parityFixture) tool(name string) string { return filepath.Join(f.dir, "bin", name) }

func (f parityFixture) must(name string, args ...string) string {
	f.t.Helper()
	out, err := f.run(name, args...)
	if err != nil {
		if f.native {
			f.t.Fatalf("%s %s: %s", filepath.Base(name), args[0], parityFailure(err, out))
		}
		f.t.Fatalf("%s %s: %v\n%s", filepath.Base(name), args[0], err, out)
	}
	return out
}

func (f parityFixture) write(name, contents string, mode os.FileMode) {
	f.t.Helper()
	path := filepath.Join(f.repo, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f parityFixture) equal(what, want, got string) {
	f.t.Helper()
	if got != want {
		if f.native {
			f.t.Fatalf("%s did not match the fixture assertion", what)
		}
		f.t.Fatalf("%s = %q, want %q", what, got, want)
	}
}

func (f *parityFixture) installStubs(cli, outcome string) {
	f.t.Helper()
	// Both shims shadow any native binaries on PATH. Calling the unselected one
	// is an error and leaves evidence even if the caller ignores its exit code.
	for _, name := range []string{parityCodex.cli, parityClaude.cli} {
		script := "#!/bin/sh\n"
		if name == cli {
			script += parityObserveLaunch
		}
		script += fmt.Sprintf("MUGICREW_PARITY_CHILD=%s exec \"$PARITY_TEST_BINARY\" \"$@\"\n", name)
		if err := os.WriteFile(f.tool(name), []byte(script), 0700); err != nil {
			f.t.Fatal(err)
		}
	}
	f.env = append(f.env, "PARITY_CLI="+cli, "PARITY_OUTCOME="+outcome)
	f.t.Cleanup(func() {
		data, _ := os.ReadFile(filepath.Join(f.dir, "provider.trace"))
		f.t.Logf("fixture evidence (%s)\n%s", outcome, data)
		if strings.Contains(string(data), "unexpected provider") {
			f.t.Error("unselected provider was invoked")
		}
	})
}

func (f *parityFixture) configureProfile(provider parityProviderFixture, profileEnv ...string) {
	f.t.Helper()
	config := fmt.Sprintf(`[kind_profiles]
default = %q
%s
[profiles.%s.env]
PARITY_ALLOWED = "${PARITY_REQUIRED}"
`, provider.profile, parityProfiles, provider.profile)
	f.write(".git/mugicrew/config.toml", config+strings.Join(profileEnv, "\n")+"\n", 0600)
	out, err := f.run(f.tool("mugicrew"), "doctor", "profiles")
	if err == nil || !strings.Contains(out, "PARITY_REQUIRED") {
		f.t.Fatal("doctor must reject the missing profile variable")
	}
	f.env = append(f.env, "PARITY_REQUIRED="+parityCanary)
	out = f.must(f.tool("mugicrew"), "doctor", "profiles")
	if !strings.Contains(out, provider.profile+" ("+provider.harness+")") || strings.Contains(out, parityCanary) {
		f.t.Fatal("doctor did not report the selected provider safely")
	}
	f.report("Profile: selected %s; unset PARITY_REQUIRED reported by doctor", provider.profile)
}

func (f *parityFixture) initGraph(serverArgs ...string) {
	f.t.Helper()
	path, err := bdtest.InitChildGraph(f.repo, f.env, parityPrefix, serverArgs...)
	if err != nil {
		if f.native {
			f.t.Fatalf("init fixture graph: %s", parityFailure(err, err.Error()))
		}
		f.t.Fatalf("init fixture graph: %v", err)
	}
	f.path = path
	f.env = append(f.env, "PATH="+path)
	if len(serverArgs) == 0 {
		f.t.Cleanup(func() {
			out, err := f.run("bd", "dolt", "stop")
			if err != nil {
				if f.native {
					f.t.Errorf("stop fixture Dolt server: %s", parityFailure(err, out))
				} else {
					f.t.Errorf("stop fixture Dolt server: %v\n%s", err, out)
				}
			}
		})
	}
	// Check the same SQL interface that reads the graph identity at Landing.
	f.must("bd", "sql", "--csv", "SELECT 1")
	f.equal("clean fixture mainline", "", f.must("git", "status", "--porcelain"))
	f.write(".git/mugicrew/parity-fixture", "", 0600)
	f.env = append(f.env, "PARITY_OBSERVE_LAUNCH=1")
}

func (f parityFixture) report(format string, args ...any) {
	f.t.Helper()
	line := fmt.Sprintf(format, args...)
	if f.native {
		f.t.Log(line)
		return
	}
	if err := appendParityTrace(f.repo, line); err != nil {
		f.t.Fatal(err)
	}
}

func appendParityTrace(repo, message string) error {
	file, err := os.OpenFile(filepath.Join(filepath.Dir(repo), "provider.trace"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = fmt.Fprintln(file, message)
	return err
}

func recordParityLaunch(repo string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	branch, err := exec.Command("git", "branch", "--show-current").Output()
	if err != nil {
		return err
	}
	paths, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel").Output()
	if err != nil {
		return err
	}
	common, top, _ := strings.Cut(strings.TrimSuffix(string(paths), "\n"), "\n")
	if top != cwd {
		return errors.New("fixture provider did not launch from a worktree root")
	}
	log, err := os.OpenFile(filepath.Join(filepath.Dir(repo), "provider-launches.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	return json.NewEncoder(log).Encode(parityLaunch{
		Branch: strings.TrimSuffix(string(branch), "\n"), Cwd: cwd, CommonDir: common,
	})
}

type parityStagePlacement struct {
	stage, branch string
}

// Each phase emits one launch per session in lifecycle order. The next phase
// starts at the first observation the current phase did not consume.
func (f parityFixture) checkLaunches(offset int, want ...parityStagePlacement) int {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "provider-launches.jsonl"))
	if err != nil {
		f.t.Fatal("unable to read fixture provider launches")
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	if len(lines) != offset+len(want) {
		f.t.Fatalf("observed %d provider launches, want %d", len(lines), offset+len(want))
	}
	for i, stage := range want {
		var got parityLaunch
		if err := json.Unmarshal(lines[offset+i], &got); err != nil {
			f.t.Fatalf("invalid launch observation for %s", stage.stage)
		}
		f.equal(stage.stage+" Git common directory", filepath.Join(f.repo, ".git"), got.CommonDir)
		f.equal(stage.stage+" branch", stage.branch, got.Branch)
		if stage.branch == "main" {
			f.equal(stage.stage+" worktree", f.repo, got.Cwd)
		} else if !strings.HasPrefix(got.Cwd, filepath.Join(f.dir, "tmp")+string(os.PathSeparator)) {
			f.t.Fatalf("%s did not launch in the fixture's temporary worktree directory", stage.stage)
		}
		f.report("%s launched in the expected fixture worktree", stage.stage)
	}
	return len(lines)
}

func (f parityFixture) checkReviewedFiles(initial, pin string) error {
	changes, err := f.run("git", "diff", "--no-renames", "--name-status", "-z", initial, pin, "--")
	if err != nil {
		return errors.New("could not read the reviewed pin's changed files")
	}
	if changes != "M\x00greeting.txt\x00" {
		return errors.New("reviewed pin must modify only greeting.txt")
	}
	return nil
}

// A native run can provide its own terminal driver for the HITL sessions.
// The lifecycle, pin checks and recorded evidence stay in lifecycle.
func (f parityFixture) fixtureSession(kind, id, approvedPin string) {
	f.t.Helper()
	if kind == "signal" {
		f.must(f.tool("mugicrew"), "signal", "triage", id)
		return
	}
	if approvedPin != "" {
		f.report("Simulated operator decision: approve Checkpoint at %s", approvedPin)
	}
	f.env = append(f.env, "MUGICREW_PARITY_CHILD=hitl", "PARITY_APPROVED_PIN="+approvedPin)
	f.must(f.self, id)
}

func (f parityFixture) lifecycle(initial, profile, outcome string, hitl func(kind, id, approvedPin string)) {
	f.t.Helper()
	mugi := f.tool("mugicrew")
	signal := f.must(mugi, "signal", "new", "--title", paritySignalTitle, "--description", "Change greeting.txt to Hello from MugiCrew.")
	hitl("signal", signal, "")
	chart, survey := f.bead("chart"), f.bead("survey")
	f.equal("Signal status after triage", "closed", f.bead("signal").Status)
	f.equal("Chart cut", initial, f.must("git", "rev-parse", "chart/"+chart.ID))
	f.report("Signal closed and Chart created at the seed commit")
	hitl("survey", survey.ID, "")
	f.equal("Survey status", "closed", f.bead("survey").Status)
	f.equal("Chart head after Survey", initial, f.must("git", "rev-parse", "chart/"+chart.ID))
	nextLaunch := f.checkLaunches(0, parityStagePlacement{"Signal", "main"}, parityStagePlacement{"Survey", "effort/" + survey.ID})
	f.report("Survey closed with the Chart pin intact")

	afkPlacements := func(build parityBead) []parityStagePlacement {
		return []parityStagePlacement{{"Spec authoring", ""}, {"Spec slicing", "main"}, {"Build", "effort/" + build.ID}}
	}
	f.startLoop()
	if outcome == "provider failure" {
		f.wait("Build session failure", func() bool {
			return f.hasEvent("session.failed", map[string]any{"profile": profile, "kind": "build", "exit": float64(17), "stderr": "fixture provider failed during Build\n"})
		})
		f.equal("mainline after provider failure", initial, f.must("git", "rev-parse", "main"))
		if f.bead("build").Status == "closed" || f.bead("approval").ID != "" {
			f.t.Fatal("provider failure advanced the workflow past Build")
		}
		f.checkLaunches(nextLaunch, afkPlacements(f.bead("build"))...)
		f.report("Build stopped: fixture provider failed (exit 17); no Approval")
		return
	}

	f.wait("manual Approval", func() bool {
		return f.hasEvent("session.ended", map[string]any{"kind": "review", "profile": profile}) &&
			f.hasEvent("effort.ended", map[string]any{"kind": "review"})
	})
	cp, approval := f.bead("checkpoint"), f.bead("approval")
	anchor, _ := git.ParseAnchor(f.bead("chart").Description)
	f.equal("Chart pin", initial, anchor)
	for _, kind := range []string{"chart", "spec", "build", "review"} {
		f.equal(kind+" status", "closed", f.bead(kind).Status)
	}
	f.report("Chart, Spec, Build and Review closed")
	build := f.bead("build")
	nextLaunch = f.checkLaunches(nextLaunch, append(afkPlacements(build), parityStagePlacement{"Review", "main"})...)
	if !f.hasEvent("reconcile.done", map[string]any{"bead": build.ID, "branch": "effort/" + build.ID}) {
		f.t.Fatal("Build did not reconcile on its own effort branch")
	}
	f.equal("Approval status before decision", "open", approval.Status)
	if loop.AutoApproveSetting(f.repo).On || approval.hasLabel("mode:afk") {
		f.t.Fatal("fixture Approval must use manual mode")
	}
	pin, _ := git.ParseCommit(approval.Description)
	reviewPin, _ := git.ParseCommit(f.bead("review").Description)
	f.equal("Approval pin matches Review", pin, reviewPin)
	f.equal("reviewed pin", f.must("git", "rev-parse", "checkpoint/"+cp.ID), reviewPin)
	f.equal("Checkpoint parent", initial, f.must("git", "rev-parse", pin+"^"))
	if err := f.checkReviewedFiles(initial, reviewPin); err != nil {
		f.t.Fatal(err)
	}
	f.report("Reviewed pin modifies only greeting.txt")
	f.equal("mainline before Approval", initial, f.must("git", "rev-parse", "main"))
	f.equal("mainline greeting before Approval", "Hello", f.must("git", "show", "main:greeting.txt"))
	if f.landing(cp.ID).ID != "" {
		f.t.Fatal("Checkpoint Landing exists before Approval")
	}

	// Supply the reviewed pin to the terminal driver only after the pre-Approval checks.
	hitl("approval", approval.ID, pin)
	f.checkLaunches(nextLaunch, parityStagePlacement{"Approval", "main"})
	f.equal("Approval decision", "approved", f.bead("approval").CloseReason)
	f.report("Approval recorded at the reviewed pin")

	wantGate, wantReason := "gate.passed", "landed: "
	if outcome == "gate failure" {
		wantGate, wantReason = "gate.failed", "obsolete: build failed"
	}
	f.wait(wantGate+" and closed Landing", func() bool {
		return f.hasEvent(wantGate, map[string]any{"pin": pin}) &&
			f.hasEvent("effort.ended", map[string]any{"kind": "landing", "parent": cp.ID})
	})
	landing := f.landing(cp.ID)
	landPin, _ := git.ParseCommit(landing.Description)
	f.equal("Landing pin", pin, landPin)
	if !f.hasEvent("gate.started", map[string]any{"bead": landing.ID, "pin": pin, "cmd": "sh check.sh"}) {
		f.t.Fatal("Landing did not run the configured fixture check")
	}
	if outcome == "gate failure" {
		f.equal("Landing close reason", wantReason, landing.CloseReason)
		f.equal("mainline after failed gate", initial, f.must("git", "rev-parse", "main"))
		if !f.hasEvent("gate.failed", map[string]any{"bead": landing.ID, "pin": pin, "exit": float64(1)}) {
			f.t.Fatal("expected the fixture check's failing exit status")
		}
		f.report("Landing blocked: fixture check rejected the greeting at the approved pin")
		return
	}
	main := f.must("git", "rev-parse", "main")
	if !f.hasEvent("land.done", map[string]any{"bead": landing.ID, "into": "main", "sha": main}) {
		f.t.Fatal("expected the local Landing diagnostic")
	}
	f.equal("Landing close reason", wantReason+main, landing.CloseReason)
	f.equal("mainline parent", initial, f.must("git", "rev-parse", "main^"))
	f.equal("landed tree matches approved pin", f.must("git", "rev-parse", pin+"^{tree}"), f.must("git", "rev-parse", "main^{tree}"))
	f.equal("landed greeting", parityGreeting, f.must("git", "show", "main:greeting.txt"))
	f.equal("main branch", "main", f.must("git", "branch", "--show-current"))
	f.equal("main worktree greeting", parityGreeting, strings.TrimSpace(f.must("cat", "greeting.txt")))
	f.equal("main worktree status", "", f.must("git", "status", "--porcelain"))
	f.report("Landing: local, gate passed at the approved pin and the expected greeting reached mainline")
}

type parityBead struct {
	ID, Status, Description string
	Labels                  []string
	CloseReason             string `json:"close_reason"`
}

func (b parityBead) hasLabel(label string) bool {
	for _, got := range b.Labels {
		if got == label {
			return true
		}
	}
	return false
}

func (f parityFixture) findBead(kind, parent string) parityBead {
	f.t.Helper()
	args := []string{"list", "--all", "-n", "0", "--label", "kind:" + kind, "--json"}
	if parent != "" {
		args = append(args, "--parent", parent)
	}
	out := f.must("bd", args...)
	var beads []parityBead
	if err := json.Unmarshal([]byte(out), &beads); err != nil {
		f.t.Fatalf("decode %s beads: %v", kind, err)
	}
	if len(beads) > 1 {
		f.t.Fatalf("expected one %s, found %d", kind, len(beads))
	}
	if len(beads) == 0 {
		return parityBead{}
	}
	return beads[0]
}

func (f parityFixture) bead(kind string) parityBead      { return f.findBead(kind, "") }
func (f parityFixture) landing(parent string) parityBead { return f.findBead("landing", parent) }

func (f parityFixture) startLoop() {
	f.t.Helper()
	path := filepath.Join(f.dir, "loop.log")
	output, err := os.Create(path)
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := f.command(context.Background(), f.tool("mugicrew"), "loop")
	cmd.Stdout, cmd.Stderr = output, output
	err = cmd.Start()
	output.Close()
	if err != nil {
		f.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	f.t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			if err != nil {
				log, _ := os.ReadFile(path)
				if f.native {
					f.t.Errorf("fixture loop: %s", parityFailure(err, string(log)))
				} else {
					f.t.Errorf("fixture loop: %v\n%s", err, log)
				}
			}
		case <-time.After(45 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			f.t.Error("fixture loop failed to drain")
		}
	})
}

func (f parityFixture) wait(stage string, found func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if found() {
			return
		}
		time.Sleep(2 * time.Second)
	}
	f.t.Fatalf("timed out waiting for %s", stage)
}

func (f parityFixture) hasEvent(message string, fields map[string]any) bool {
	f.t.Helper()
	return f.findEvent(message, fields) != nil
}

func (f parityFixture) findEvent(message string, fields map[string]any) map[string]any {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.repo, ".git", "mugicrew", "events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	if bytes.Contains(data, []byte(parityCanary)) {
		f.t.Fatal("fixture profile value leaked into session diagnostics")
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		var row map[string]any
		if json.Unmarshal(scanner.Bytes(), &row) != nil || row["msg"] != message {
			continue
		}
		matches := true
		for key, want := range fields {
			if row[key] != want {
				matches = false
			}
		}
		if matches {
			return row
		}
	}
	if err := scanner.Err(); err != nil {
		f.t.Fatal(err)
	}
	return nil
}
