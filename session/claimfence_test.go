package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/registry"
)

// claimedBead is a bead in_progress under token, as cli.Claim leaves it.
func claimedBead(id, token string) bd.Bead {
	return bd.Bead{
		ID: id, Kind: contract.KindGrilling, Status: "in_progress", Assignee: bdtest.Actor,
		Metadata: bd.Meta{bd.ClaimKey: json.RawMessage(`"` + token + `"`)},
	}
}

// A launcher that holds a claim hands the agent the bead's current token and never
// the launcher's own inherited one (ADR 0470): a nested mugicrew call reads as the
// claim's own, and a call for another bead is not mistaken for it.
func TestClaimEnvHandsTheBeadsCurrentToken(t *testing.T) {
	setLauncherEnv(t)
	t.Setenv(bd.ClaimTokenEnv, "cLAUNCHERSOWN")
	g := bdtest.New(t)
	g.Seed(claimedBead("b1", "cBEADTOKEN"), bd.Bead{ID: "open1", Kind: contract.KindGrilling, Status: "open"})

	path, err := writeEnvFile(claimEnv(bd.Bead{ID: "b1"}, map[string]string{"PROFILE_VAR": "p"}))
	if err != nil {
		t.Fatal(err)
	}
	m := handoffEnv(t, path)
	if got := m[bd.ClaimTokenEnv]; got != "cBEADTOKEN" {
		t.Errorf("handoff %s = %q, want the bead's own token", bd.ClaimTokenEnv, got)
	}
	if m["PROFILE_VAR"] != "p" {
		t.Errorf("profile env lost: %v", m)
	}

	// A bead nobody holds hands no token, and the launcher's inherited one is dropped.
	path, err = writeEnvFile(claimEnv(bd.Bead{ID: "open1"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := handoffEnv(t, path)[bd.ClaimTokenEnv]; ok {
		t.Errorf("an unclaimed bead's handoff carries %s=%q, want none", bd.ClaimTokenEnv, got)
	}
}

// A takeover while the HITL session ran: the newer execution's token is on the bead, so
// the stale session publishes no Draft, settles nothing, leaves the newer claim standing
// and records session.superseded (ADR 0470).
func TestHitlRunSupersededPublishesAndSettlesNothing(t *testing.T) {
	evs := eventlogtest.Capture(t)
	calls, g := stubDrafts(t, nil)
	g.Seed(claimedBead("g", "cNEWER"))
	g.Seed(bdtest.Draft("g", bd.Bead{ID: "d1", Kind: contract.KindResearch}))
	origRun := runAgent
	t.Cleanup(func() { runAgent = origRun })
	runAgent = func([]string, <-chan struct{}) error { return nil } // the stale agent exits clean
	t.Setenv(bd.ClaimTokenEnv, "cOLDER")

	rc := HitlRun([]string{"--bead=g", argvArg(t, "claude")}, meter(t))
	if rc == 0 {
		t.Fatalf("rc = 0, want a failed exit for the superseded session")
	}
	if d := g.Bead("d1"); d.Status == "open" {
		t.Errorf("Draft d1 is %s: a superseded session published", d.Status)
	}
	if b := g.Bead("g"); b.Status != "in_progress" || bd.ClaimTokenOf(b) != "cNEWER" {
		t.Errorf("bead g = %s/%q, want the newer claim left standing", b.Status, bd.ClaimTokenOf(b))
	}
	if slices.Contains(*calls, "closing  ") || len(*calls) != 0 {
		t.Errorf("a superseded session ran the close handover: %q", *calls)
	}
	var seen bool
	for _, e := range *evs {
		if e.Name == "session.superseded" {
			seen = true
		}
	}
	if !seen {
		t.Errorf("no session.superseded event: %v", eventlogtest.Names(*evs))
	}
}

// The control: the same session under the bead's own token publishes as before.
func TestHitlRunUnderItsOwnClaimStillPublishes(t *testing.T) {
	eventlogtest.Capture(t)
	_, g := stubDrafts(t, nil)
	g.Seed(claimedBead("g", "cMINE"))
	g.Seed(bdtest.Draft("g", bd.Bead{ID: "d1", Kind: contract.KindResearch}))
	origRun := runAgent
	t.Cleanup(func() { runAgent = origRun })
	runAgent = func([]string, <-chan struct{}) error { return nil }
	t.Setenv(bd.ClaimTokenEnv, "cMINE")

	evs := eventlogtest.Capture(t)
	if rc := HitlRun([]string{"--bead=g", argvArg(t, "claude")}, meter(t)); rc != 0 {
		t.Fatalf("rc = %d, want 0: %v", rc, *evs)
	}
	if d := g.Bead("d1"); d.Status != "open" {
		t.Errorf("Draft d1 is %s, want published under the session's own claim", d.Status)
	}
}

// Start hands the agent the claim its launcher holds (ADR 0470): the env file the pane's
// hitl-run applies carries the bead's current token, and not the launcher's inherited
// one. Policy launches also require that the provided token still owns the bead.
func TestStartHandsTheClaimTokenToThePane(t *testing.T) {
	stubServer(t)
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv(bd.ClaimTokenEnv, "cLAUNCHERSOWN")
	stubDrafts(t, nil)
	g := dropGraph(t, "ws-sig")
	g.Seed(claimedBead("ws-sig", "cBEADTOKEN"))
	swapSeam(t, &git.RepoRoot, func() (string, error) { return "/repo/root", nil })

	bin, out := t.TempDir(), filepath.Join(t.TempDir(), "env.copy")
	fake := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --env-file=*) cp \"${a#--env-file=}\" \"$CAPTURE_ENV\";; esac; done\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CAPTURE_ENV", out)

	if err := Start(bd.Bead{ID: "ws-sig", Kind: contract.KindSignal}, contract.AgentCommand{Argv: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	if got := handoffEnv(t, out)[bd.ClaimTokenEnv]; got != "cBEADTOKEN" {
		t.Errorf("pane env %s = %q, want the bead's own token", bd.ClaimTokenEnv, got)
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	bead := g.Bead("ws-sig")
	bead.Kind = contract.KindSignal
	g.Seed(bead)
	cmd := contract.AgentCommand{Argv: []string{"claude"}, Env: map[string]string{bd.ClaimTokenEnv: "cPROFILE"}}
	if err := StartPolicy(bead, cmd, "cOLDER"); err == nil {
		t.Fatal("a stale policy launch started with the replacement claim")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a stale policy launch reached tmux", err)
	}
	draft := bdtest.Draft(bead.ID, bd.Bead{ID: "late-draft", Kind: contract.KindResearch})
	g.Seed(draft)
	cmd.ResolveArgv = func(string) ([]string, error) {
		return cmd.Argv, bd.AddLabel(bead.ID, registry.DecisionLabel)
	}
	if err := StartPolicy(bead, cmd, "cBEADTOKEN"); !errors.Is(err, contract.ErrHeld) {
		t.Fatalf("late decision hold was not observed: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) || g.Bead(draft.ID).Status != "deferred" {
		t.Fatal("a late decision reached tmux or deleted the Draft", err)
	}
	cmd.ResolveArgv = nil
	if err := bd.RemoveLabel(bead.ID, registry.DecisionLabel); err != nil {
		t.Fatal(err)
	}
	if err := StartPolicy(bead, cmd, "cBEADTOKEN"); err != nil {
		t.Fatal(err)
	}
	if got := handoffEnv(t, out)[bd.ClaimTokenEnv]; got != "cBEADTOKEN" {
		t.Errorf("policy handoff token %q, want launch's own token", got)
	}
}
