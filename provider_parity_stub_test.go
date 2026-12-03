package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/claudecode"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
)

// These two fixture HITL sessions use the same real launcher, placement and
// profile resolution as the Signal CLI, with a foreground terminal transport.
func parityChild(mode string) int {
	repo := os.Getenv("PARITY_ROOT")
	if !filepath.IsAbs(repo) || os.Getenv("BEADS_DIR") != filepath.Join(repo, ".beads") {
		fmt.Fprintln(os.Stderr, "fixture child requires its disposable graph")
		return 1
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "mugicrew", "parity-fixture")); err != nil {
		fmt.Fprintln(os.Stderr, "fixture child requires its disposable Workspace marker")
		return 1
	}
	if mode == "native-probe" {
		if len(os.Args) != 2 {
			return 2
		}
		return runParityProbe(os.Args[1])
	}
	restore, err := bdtest.UseChildGraph(repo, parityPrefix)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer restore()
	defer bd.PinGraph(filepath.Join(repo, ".beads"))()
	switch mode {
	case "hitl":
		if len(os.Args) != 2 {
			return 2
		}
		slog.SetDefault(eventlog.Open(nil).Logger("fixture"))
		var b bd.Bead
		b, err = bd.Show(os.Args[1])
		if err == nil {
			err = parityLaunchHITL(b)
		}
	default:
		err = parityProvider(mode, os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func parityLaunchHITL(b bd.Bead) error {
	if b.Kind != contract.KindSurvey && b.Kind != contract.KindApproval {
		return fmt.Errorf("unexpected fixture HITL kind %s", b.Kind)
	}
	ctx, profile, err := newCtx().ForKind(b.Kind)
	if err != nil {
		return err
	}
	owner, err := crewFor(b.Kind)
	if err != nil {
		return err
	}
	launch, err := owner.Launch(contract.WithClosingLine(ctx), contract.Bead{ID: b.ID, Kind: b.Kind})
	if err != nil {
		return err
	}
	ac, ok := launch.(contract.AgentCommand)
	if !ok {
		return errors.New("fixture HITL launch did not return an agent command")
	}
	if err := bd.Claim(b.ID); err != nil {
		return err
	}
	if err := session.DropDrafts(b, bd.UnderClaim(b.ID)); err != nil {
		return err
	}
	cwd, teardown, err := session.Placement(b)
	if err != nil {
		return err
	}
	defer teardown()
	for key, value := range ac.Env {
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	argvPath := filepath.Join(os.TempDir(), "hitl-argv")
	if err := os.WriteFile(argvPath, []byte(strings.Join(ac.Argv, "\x00")), 0600); err != nil {
		return err
	}
	if err := os.Chdir(cwd); err != nil {
		return err
	}
	if code := session.HitlRun([]string{"--bead=" + b.ID, "--session=" + ac.SessionID, "--profile=" + profile, "--argv-file=" + argvPath}, claudecode.MeterCost); code != 0 {
		return fmt.Errorf("fixture HITL %s exited %d", b.Kind, code)
	}
	return nil
}

func parityProvider(mode string, args []string) error {
	repo := os.Getenv("PARITY_ROOT")
	if mode != os.Getenv("PARITY_CLI") {
		_ = appendParityTrace(repo, "unexpected provider: "+mode)
		return fmt.Errorf("unexpected fixture provider %s", mode)
	}
	if os.Getenv("PARITY_ALLOWED") != parityCanary {
		return errors.New("profile environment did not reach selected provider")
	}

	var prompt string
	var afk bool
	switch {
	case mode == "codex" && len(args) > 0 && args[0] == "exec":
		afk = true
		if !parityArg(args, "--json") || args[len(args)-1] != "-" {
			return errors.New("unexpected Codex exec protocol")
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		prompt = string(data)
	case mode == "codex":
		for i, arg := range args {
			if arg == "--" && i+1 == len(args)-1 {
				prompt = args[i+1]
				break
			}
		}
	case mode == "claude" && len(args) > 1 && args[0] == "-p":
		afk = true
		if !parityArg(args, "json") || !parityArg(args, "--session-id") {
			return errors.New("unexpected Claude print protocol")
		}
		prompt = args[1]
	case mode == "claude" && len(args) > 0:
		if !parityArg(args, "--settings") || !parityArg(args, "--session-id") {
			return errors.New("unexpected Claude interactive protocol")
		}
		prompt = args[0]
	}
	if err := runParityStage(repo, prompt, afk); err != nil {
		return err
	}
	if afk && mode == "codex" {
		fmt.Println(`{"type":"thread.started","thread_id":"provider-parity-thread"}`)
		fmt.Println(`{"type":"item.completed","item":{"type":"agent_message","text":"Fixture stage completed"}}`)
		fmt.Println(`{"type":"turn.completed"}`)
	}
	if afk && mode == "claude" {
		fmt.Println(`{"type":"result","subtype":"success","is_error":false,"result":"Fixture stage completed"}`)
	}
	return nil
}

func parityArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func runParityStage(repo, prompt string, afk bool) error {
	stages := []struct {
		name, marker string
		kind         contract.Kind
		afk          bool
	}{
		{"Signal", "You are Luffy, triaging a loose Signal", contract.KindSignal, false},
		{"Survey", "You are Nami, charting a course", contract.KindSurvey, false},
		{"Spec authoring", "You are Nami, authoring the one Spec", contract.KindChart, true},
		{"Spec slicing", "You are Zoro, slicing an authored Spec", contract.KindSpec, true},
		{"Build", "You are Franky, executing one sliced unit", contract.KindBuild, true},
		{"Review", "You are Usopp, reviewing one built Checkpoint", contract.KindReview, true},
		{"Approval", "You are Luffy, standing the one deliberate human approval", contract.KindApproval, false},
	}
	for _, stage := range stages {
		if stage.afk != afk || !strings.Contains(prompt, stage.marker) {
			continue
		}
		beads, err := bd.CLI().List(bd.Query{All: true, Label: "kind:" + string(stage.kind)})
		if err != nil {
			return err
		}
		for _, bead := range beads {
			if strings.Contains(prompt, bead.ID) {
				b, err := bd.Show(bead.ID)
				if err != nil {
					return err
				}
				return executeParityStage(repo, stage.name, b)
			}
		}
		return fmt.Errorf("fixture %s prompt did not identify a bead", stage.name)
	}
	return errors.New("unexpected fixture session prompt")
}

func executeParityStage(repo, stage string, b bd.Bead) error {
	run := func(name string, args ...string) (string, error) {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("fixture %s: %s %s: %w: %s", stage, name, args[0], err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	step := func(name string, args ...string) error { _, err := run(name, args...); return err }
	branch, err := run("git", "branch", "--show-current")
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	common, err := run("git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	wantBranch := "main"
	switch stage {
	case "Survey", "Build":
		wantBranch = "effort/" + b.ID
	case "Spec authoring":
		wantBranch = ""
	}
	if common != filepath.Join(repo, ".git") || branch != wantBranch || (cwd == repo) != (wantBranch == "main") ||
		(cwd != repo && !strings.HasPrefix(cwd, os.TempDir()+string(os.PathSeparator))) {
		return fmt.Errorf("fixture %s: unexpected branch or worktree (branch %q, want %q)", stage, branch, wantBranch)
	}
	if err := appendParityTrace(repo, fmt.Sprintf("%s: selected adapter received the allowed environment; branch %q", stage, branch)); err != nil {
		return err
	}

	switch stage {
	case "Signal":
		if err := step("mugicrew", "reconcile", b.ID); err != nil {
			return err
		}
		chart, ok, err := bd.SuccessorOf(b.ID, contract.KindChart)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("Signal did not produce a Chart")
		}
		body := "## Destination\nUpdate the greeting\n\n## Notes\nFixture only.\n\n## Decisions-so-far\n\n## Not-yet-specified\n\n## Out-of-scope\nOther files."
		return step("bd", "update", chart, "--description", body)
	case "Survey":
		if err := step("bd", "update", b.ID, "--notes", "The fixture changes only greeting.txt."); err != nil {
			return err
		}
		if err := step("mugicrew", "chart", "append", b.Parent, "Decisions-so-far", "- Update only greeting.txt ("+b.ID+")"); err != nil {
			return err
		}
		return step("mugicrew", "chart", "finish", b.Parent, "--survey", b.ID)
	case "Spec authoring":
		spec, ok, err := bd.SuccessorOf(b.ID, contract.KindSpec)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("Chart did not produce a Spec")
		}
		return step("bd", "update", spec, "--description", "## Functional Requirements\nSet greeting.txt to Hello from MugiCrew.\n\n## Testing Decisions\nRun sh check.sh.")
	case "Spec slicing":
		cp, ok, err := bd.SuccessorOf(b.ID, contract.KindCheckpoint)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("Spec did not produce a Checkpoint")
		}
		return step("bd", "create", "--type", "task", "--labels", "kind:build,drafted-by:"+b.ID, "-s", "deferred", "--no-inherit-labels", "--parent", cp, "--title", paritySignalTitle, "--description", "Write the fixture greeting to greeting.txt.")
	case "Build":
		if os.Getenv("PARITY_OUTCOME") == "provider failure" {
			fmt.Fprintln(os.Stderr, "fixture provider failed during Build")
			fmt.Println(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"fixture provider failed during Build"}`)
			os.Exit(17)
		}
		greeting := parityGreeting
		if os.Getenv("PARITY_OUTCOME") == "gate failure" {
			greeting = "Deliberately incorrect fixture greeting"
		}
		if err := os.WriteFile("greeting.txt", []byte(greeting+"\n"), 0600); err != nil {
			return err
		}
		if err := step("git", "add", "greeting.txt"); err != nil {
			return err
		}
		if err := step("git", "commit", "-m", "Update fixture greeting"); err != nil {
			return err
		}
		return step("mugicrew", "integrate")
	case "Review":
		pin, ok := git.ParseCommit(b.Description)
		if !ok {
			return errors.New("Review did not record a pin")
		}
		files, err := run("git", "diff", "--name-only", "main", pin)
		if err != nil {
			return err
		}
		if files != "greeting.txt" {
			return errors.New("reviewed diff should change only greeting.txt")
		}
		return nil
	case "Approval":
		pin, ok := git.ParseCommit(b.Description)
		if !ok || pin != os.Getenv("PARITY_APPROVED_PIN") {
			return errors.New("Approval requires an explicit simulated decision for its pin")
		}
		if err := step("bd", "update", b.ID, "--description", "Commit: "+pin+"\n\nFixture decision packet: the reviewed diff changes only greeting.txt."); err != nil {
			return err
		}
		return step("bd", "close", b.ID, "--reason=approved")
	}
	return fmt.Errorf("unknown fixture stage %s", stage)
}
