package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/franky"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/liveness"
)

// stampedClaim is b as a prior claim left it: in_progress under this actor with token
// as its execution token.
func stampedClaim(b bd.Bead, token string) bd.Bead {
	b = bdtest.Claimed(b)
	raw, _ := json.Marshal(token)
	b.Metadata = bd.Meta{bd.ClaimKey: raw}
	return b
}

// takeOver is a newer execution claiming b behind the running effort's back: the claim
// is released (a recover, an abort or a hand unclaim) and taken again, stamping its own
// token.
func takeOver(t *testing.T, f *bdtest.Fake, id string) {
	t.Helper()
	if err := f.Unclaim(id, bd.Mine()); err != nil {
		t.Fatalf("unclaim: %v", err)
	}
	if _, err := f.Claim(id, "open"); err != nil {
		t.Fatalf("newer claim: %v", err)
	}
}

// Failure 6 (CLW-2255, amw-2gj): a hand-run reconcile and the loop's dispatch race for
// one eligible bead. Whichever claims first runs the only provider session; the other is
// refused, and nothing it launches runs. Each round starts both from a fresh graph, and
// the winner's session is held open until the loser has been answered, so the two cannot
// serialize by finishing early.
func TestHandRunAndLoopDispatchLaunchOneSession(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "") // ClaimForRun exports its effort id and token: restored when the test ends
	t.Setenv(bd.ClaimTokenEnv, "")
	for round := 0; round < 25; round++ {
		t.Run(fmt.Sprintf("round%d", round), func(t *testing.T) {
			t.Setenv(eventlog.EffortEnv, "") // a hand-run exports its token; each round is a fresh shell
			t.Setenv(bd.ClaimTokenEnv, "")
			t.Setenv("BEADS_DIR", t.TempDir())
			b := bd.Bead{ID: "mc-c", Kind: contract.KindSignal, Status: "open"}
			f := bdtest.New(t, b)
			var sessions atomic.Int32
			gate := make(chan struct{})
			crew := crewFunc(func() { sessions.Add(1); <-gate })

			type result struct {
				who     string
				ran     bool
				refused error
			}
			out := make(chan result, 2)
			start := make(chan struct{})
			go func() { // `mugicrew reconcile mc-c` from a shell
				<-start
				done, err := ClaimForRun(b)
				if err != nil {
					out <- result{"hand", false, err}
					return
				}
				crew.Run(nil, contract.Bead{ID: b.ID, Kind: b.Kind})
				done()
				out <- result{"hand", true, nil}
			}()
			go func() { // the loop's tick, with its snapshot of the ready bead
				<-start
				hold, err := Claim(b)
				if err != nil {
					out <- result{"loop", false, err}
					return
				}
				_, err = Dispatch(nil, crew, b, io.Discard, NewEffortID(), nil)
				hold.Release()
				out <- result{"loop", err == nil, err}
			}()
			close(start)

			var loser result
			select { // the winner is parked in its session, so the first answer is the refusal
			case loser = <-out:
			case <-time.After(5 * time.Second):
				close(gate)
				t.Fatalf("both launches are running (%d provider sessions): nothing refused the second", sessions.Load())
			}
			if loser.ran || loser.refused == nil {
				t.Fatalf("%s ran beside the other launch (err %v); want a refusal", loser.who, loser.refused)
			}
			if loser.who == "hand" && !errors.Is(loser.refused, ErrClaimRefused) {
				t.Errorf("hand-run refusal = %v, want ErrClaimRefused", loser.refused)
			}
			if !strings.Contains(loser.refused.Error(), b.ID) {
				t.Errorf("refusal %q does not name the bead", loser.refused)
			}
			if got := f.Bead(b.ID).Status; got != "in_progress" {
				t.Errorf("status = %s while the winner runs, want in_progress (one claim)", got)
			}
			close(gate)
			if win := <-out; !win.ran {
				t.Errorf("%s lost its own session: %v", win.who, win.refused)
			}
			if n := sessions.Load(); n != 1 {
				t.Errorf("provider sessions = %d, want exactly 1", n)
			}
			if got := f.Bead(b.ID); got.Status != "open" {
				t.Errorf("status after the winner ended = %s, want its claim released", got.Status)
			}
		})
	}
}

// The refusal names the owner and what to do: a live holder is left alone; a claim no
// process reads is an orphan that mugicrew recover repairs (ADR 0391), never a launch.
// A bead that is neither open nor in progress takes no claim, as before.
func TestClaimForRunRefusalsAndPassThrough(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	t.Run("live", func(t *testing.T) {
		b := bdtest.Claimed(bd.Bead{ID: "mc-l", Kind: contract.KindSignal})
		f := bdtest.New(t, b)
		h, err := liveness.Acquire("mc-l")
		if err != nil {
			t.Fatal(err)
		}
		defer h.Release()
		done, err := ClaimForRun(b)
		if !errors.Is(err, ErrClaimRefused) || done != nil {
			t.Fatalf("ClaimForRun on a held bead = %v, done %v; want ErrClaimRefused", err, done != nil)
		}
		for _, want := range []string{"mc-l", bdtest.Actor, "live"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q lacks %q", err, want)
			}
		}
		if i := index(f.Calls(), "Claim"); i >= 0 {
			t.Errorf("calls %v: a held bead was claimed again", f.Calls())
		}
	})
	t.Run("orphan", func(t *testing.T) {
		b := bdtest.Claimed(bd.Bead{ID: "mc-o", Kind: contract.KindSignal})
		bdtest.New(t, b)
		_, err := ClaimForRun(b)
		if !errors.Is(err, ErrClaimRefused) || !strings.Contains(err.Error(), "mugicrew recover mc-o") {
			t.Errorf("refusal = %v, want ErrClaimRefused pointing at mugicrew recover mc-o", err)
		}
	})
	t.Run("closed", func(t *testing.T) {
		f := bdtest.New(t, bd.Bead{ID: "mc-d", Kind: contract.KindSignal, Status: "closed"})
		done, err := ClaimForRun(bd.Bead{ID: "mc-d", Kind: contract.KindSignal})
		if err != nil {
			t.Fatalf("ClaimForRun on a closed bead = %v; want no claim, no refusal", err)
		}
		done()
		if i := index(f.Calls(), "Claim"); i >= 0 {
			t.Errorf("calls %v: a closed bead was claimed", f.Calls())
		}
	})
}

// A hand-run that holds the claim releases it when it ends, but never one a newer
// execution took in the meantime.
func TestClaimForRunReleaseLeavesANewerClaim(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	evs := eventlogtest.Capture(t)
	b := bd.Bead{ID: "mc-r", Kind: contract.KindSignal, Status: "open"}
	f := bdtest.New(t, b)
	done, err := ClaimForRun(b)
	if err != nil {
		t.Fatal(err)
	}
	takeOver(t, f, b.ID)
	done()
	if got := f.Bead(b.ID); got.Status != "in_progress" {
		t.Errorf("status = %s, the newer execution's claim must stand", got.Status)
	}
	if !slices.Contains(eventlogtest.Names(*evs), "effort.stale") {
		t.Errorf("events = %v, want effort.stale", eventlogtest.Names(*evs))
	}

	// the negative control: undisturbed, the same release hands the claim back
	g := bd.Bead{ID: "mc-s", Kind: contract.KindSignal, Status: "open"}
	f2 := bdtest.New(t, g)
	done, err = ClaimForRun(g)
	if err != nil {
		t.Fatal(err)
	}
	done()
	if got := f2.Bead(g.ID); got.Status != "open" || got.Assignee != "" {
		t.Errorf("after an undisturbed run = %s/%q, want released", got.Status, got.Assignee)
	}
}

// Failure 7: a session whose claim a newer execution took over applies nothing when it
// finishes: no integrate backstop (the source of the stale not-built pause), no publish
// of its Drafts, no release of the newer claim. It records effort.stale and reports
// Outcome.Stale, so the loop counts no failure. The same effort with its claim intact
// (the negative control) applies all of it.
func TestStaleEffortAppliesNoResult(t *testing.T) {
	routes := []struct {
		name string
		b    bd.Bead
		kind contract.Kind
	}{
		{"repo-root", bd.Bead{ID: "sp1", Kind: contract.KindSpec}, contract.KindBuild},
		{"worktree", bd.Bead{ID: "chart1", Kind: contract.KindChart}, contract.KindBuild},
	}
	for _, rt := range routes {
		for _, stale := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/stale=%v", rt.name, stale), func(t *testing.T) {
				evs := eventlogtest.Capture(t)
				b := rt.b
				f := bdtest.New(t, stampedClaim(b, "tokA"), bdtest.Draft(b.ID, bd.Bead{ID: "d1", Kind: rt.kind, Title: "d1"}))
				hold(t, b.ID)
				var backstops int
				origBs := backstop
				t.Cleanup(func() { backstop = origBs })
				backstop = func(_ bd.Bead, _ string, _ bool, teardown func(), _ io.Writer, _ bd.Serializer, _ ...any) (bool, bool) {
					backstops++
					teardown()
					return false, false
				}
				var c contract.Crewmate = handCrewFunc{handCrew{}, func() {
					if stale {
						takeOver(t, f, b.ID)
					}
				}}
				childReconcile(t, c, b)
				o, err := Dispatch(nil, c, b, io.Discard, NewEffortID(), nil)
				if err != nil {
					t.Fatalf("Dispatch: %v", err)
				}
				names := eventlogtest.Names(*evs)
				d1, got := f.Bead("d1"), f.Bead(b.ID)
				if stale {
					if !o.Stale {
						t.Error("Outcome.Stale = false for a superseded effort")
					}
					if !slices.Contains(names, "effort.stale") {
						t.Errorf("events = %v, want effort.stale", names)
					}
					if slices.Contains(names, "draft.published") || d1.Status == "open" {
						t.Errorf("d1 = %s, events %v: a stale effort published its Draft", d1.Status, names)
					}
					if got.Status != "in_progress" || bd.ClaimTokenOf(got) == "tokA" {
						t.Errorf("%s = %s token %q, want the newer execution's claim untouched", b.ID, got.Status, bd.ClaimTokenOf(got))
					}
					if backstops != 0 {
						t.Errorf("backstop ran %d times for a stale effort", backstops)
					}
					if n := strings.Count(strings.Join(f.Calls(), ","), "Unclaim"); n != 1 { // takeOver's own
						t.Errorf("calls %v: the stale effort released the newer claim", f.Calls())
					}
					return
				}
				if o.Stale || slices.Contains(names, "effort.stale") {
					t.Errorf("an undisturbed effort was fenced: %v", names)
				}
				if d1.Status != "open" || got.Status != "closed" {
					t.Errorf("d1 = %s, %s = %s; want the result applied", d1.Status, b.ID, got.Status)
				}
				if rt.name == "worktree" && backstops != 1 {
					t.Errorf("backstop ran %d times, want 1", backstops)
				}
			})
		}
	}
}

// handCrewFunc is handCrew that also runs fn, standing in for the session's time.
type handCrewFunc struct {
	handCrew
	fn crewFunc
}

func (c handCrewFunc) Run(ctx contract.Ctx, b contract.Bead) error {
	c.fn()
	return c.handCrew.Run(ctx, b)
}

// A failed stale effort deletes no Drafts and releases no claim either: its failure is
// not the newer execution's.
func TestStaleFailedEffortDeletesNothing(t *testing.T) {
	b := bd.Bead{ID: "sp1", Kind: contract.KindSpec}
	f := bdtest.New(t, stampedClaim(b, "tokA"), bdtest.Draft(b.ID, bd.Bead{ID: "d1", Kind: contract.KindBuild, Title: "d1"}))
	hold(t, b.ID)
	crew := handCrewFunc{handCrew{err: errors.New("session failed")}, func() { takeOver(t, f, b.ID) }}
	o, err := Dispatch(nil, crew, b, io.Discard, NewEffortID(), nil)
	if err != nil || !o.Stale {
		t.Fatalf("Dispatch = %+v, %v; want a stale outcome and no error", o, err)
	}
	if d1 := f.Bead("d1"); d1.Status != "deferred" {
		t.Errorf("d1 = %s, want the Draft kept", d1.Status)
	}
	if got := f.Bead(b.ID); got.Status != "in_progress" {
		t.Errorf("%s = %s, want the newer claim kept", b.ID, got.Status)
	}
	if i := index(f.Calls(), "Delete"); i >= 0 {
		t.Errorf("calls %v: a stale failure deleted Drafts", f.Calls())
	}
}

// A claim with no token (taken before ADR 0470), or one whose read fails, fences
// nothing: the effort applies its result as it always did.
func TestUnstampedClaimIsUnfenced(t *testing.T) {
	b := bd.Bead{ID: "sp1", Kind: contract.KindSpec}
	f := draftGraph(t, b, contract.KindBuild) // bdtest.Claimed: no token
	crew := handCrewFunc{handCrew{}, func() { takeOver(t, f, b.ID) }}
	o, err := Dispatch(nil, crew, b, io.Discard, NewEffortID(), nil)
	if err != nil || o.Stale {
		t.Fatalf("Dispatch = %+v, %v; want an unfenced clean effort", o, err)
	}
	if d1 := f.Bead("d1"); d1.Status != "open" {
		t.Errorf("d1 = %s, want published", d1.Status)
	}
}

// Restart with an orphaned claim (the loop died holding it): the claim stays in_progress,
// a hand-run reconcile is refused and sent to recover instead of launching a second
// session, and the retained effort branch and its commit are untouched. Nothing a
// refused launch does touches git.
func TestOrphanedClaimIsNotRelaunchedAndKeepsItsWork(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	repo := t.TempDir()
	t.Chdir(repo)
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(repo, "init", "-b", "main")
	git(repo, "config", "user.email", "test@example.com")
	git(repo, "config", "user.name", "test")
	git(repo, "commit", "--allow-empty", "-m", "root")
	// the dead loop's retained effort: a worktree on effort/mc-b with a commit and an uncommitted file
	tree := filepath.Join(t.TempDir(), "tree")
	git(repo, "worktree", "add", "-b", "effort/mc-b", tree)
	git(tree, "commit", "--allow-empty", "-m", "retained work")
	dirty := filepath.Join(tree, "wip.txt")
	if err := os.WriteFile(dirty, []byte("unsaved"), 0o644); err != nil {
		t.Fatal(err)
	}
	tip := git(repo, "rev-parse", "effort/mc-b")

	b := stampedClaim(bd.Bead{ID: "mc-b", Kind: contract.KindBuild}, "deadloop")
	f := bdtest.New(t, b)
	if liveness.Held("mc-b") || liveness.Alive([]string{"mc-b"})["mc-b"] {
		t.Fatal("setup: the claim reads live, want orphaned")
	}
	if !liveness.Orphans([]liveness.Effort{{ID: "mc-b", Tree: tree}}, nil)["mc-b"] {
		t.Fatal("the orphan reading (ADR 0391) does not see the dead loop's claim as orphaned")
	}
	if ready, err := bd.Ready(); err != nil || slices.ContainsFunc(ready, func(r bd.Bead) bool { return r.ID == "mc-b" }) {
		t.Fatalf("Ready = %v, %v: the orphaned claim is offered for dispatch", ready, err)
	}

	// neither the hand-run nor the loop's claim of its stale ready snapshot launches on it
	if _, err := ClaimForRun(b); !errors.Is(err, ErrClaimRefused) || !strings.Contains(err.Error(), "mugicrew recover mc-b") {
		t.Fatalf("ClaimForRun on an orphan = %v, want a refusal naming recover", err)
	}
	if _, err := Claim(b); err == nil {
		t.Fatal("a second claim of an orphaned claim succeeded")
	}
	got := f.Bead("mc-b")
	if got.Status != "in_progress" || bd.ClaimTokenOf(got) != "deadloop" {
		t.Errorf("orphaned claim = %s token %q, want it left for recover", got.Status, bd.ClaimTokenOf(got))
	}
	if now := git(repo, "rev-parse", "effort/mc-b"); now != tip {
		t.Errorf("effort/mc-b = %s, want the retained commit %s", now, tip)
	}
	if data, err := os.ReadFile(dirty); err != nil || string(data) != "unsaved" {
		t.Errorf("the retained tree lost its uncommitted work: %q, %v", data, err)
	}

	// recover releases the claim (it keeps the tree and branch); only then is a launch accepted,
	// under a new token, once
	if err := f.Unclaim("mc-b", bd.Mine()); err != nil {
		t.Fatal(err)
	}
	done, err := ClaimForRun(b)
	if err != nil {
		t.Fatalf("ClaimForRun after recover = %v", err)
	}
	if tok := bd.ClaimTokenOf(f.Bead("mc-b")); tok == "" || tok == "deadloop" {
		t.Errorf("new claim token = %q, want a fresh one", tok)
	}
	t.Setenv(bd.ClaimTokenEnv, "") // a second shell, not the first run's session
	if _, err := ClaimForRun(b); !errors.Is(err, ErrClaimRefused) {
		t.Errorf("a second launch beside the new claim = %v, want a refusal", err)
	}
	done()
	if now := git(repo, "rev-parse", "effort/mc-b"); now != tip {
		t.Errorf("effort/mc-b moved to %s", now)
	}
}

// ctxOf is a Ctx whose harness is h.
type ctxOf struct{ h contract.Harness }

func (c ctxOf) Harness() contract.Harness { return c.h }

// harnessFunc is a Harness that runs fn, standing in for the provider session.
type harnessFunc func() (contract.Result, error)

func (f harnessFunc) Run(contract.Ctx, contract.Invocation) (contract.Result, error) { return f() }
func (harnessFunc) LaunchCommand(contract.Invocation) (contract.LaunchCommand, error) {
	return nil, nil
}
func (harnessFunc) ResumeCommand(string, bool) (contract.AgentCommand, error) {
	return contract.AgentCommand{}, nil
}

// A superseded session's result reaches no handler (failures 6 and 7, CLW-2255): the
// session wrapper every provider session routes through re-reads the bead when the
// session ends, and bd.RunSession, the tail of every bead-anchored handler, hands the
// handler the refusal instead of a result to apply. Franky's pause not-built, the
// close and the Draft tie all sit behind it. Undisturbed, the same session returns its
// result (the negative control).
func TestSupersededSessionReturnsNoResult(t *testing.T) {
	for _, stale := range []bool{true, false} {
		t.Run(fmt.Sprintf("stale=%v", stale), func(t *testing.T) {
			evs := eventlogtest.Capture(t)
			b := bd.Bead{ID: "mc-b", Kind: contract.KindBuild}
			f := bdtest.New(t, stampedClaim(b, "tokA"))
			h := harnessFunc(func() (contract.Result, error) {
				if stale {
					takeOver(t, f, b.ID) // a newer execution claims while this session runs
				}
				return contract.Result{Output: `{"build_result":"hold"}`}, nil
			})
			sctx, err := assemble(ctxOf{h}, b, nil, "tokA")
			if err != nil {
				t.Fatal(err)
			}
			inv, err := contract.NewInvocation(b.ID, "prompt")
			if err != nil {
				t.Fatal(err)
			}
			fresh, line, _, open, err := bd.RunSession(sctx, inv, bd.Show)
			names := eventlogtest.Names(*evs)
			if !stale {
				if err != nil || !open || line == "" || fresh.Status != "in_progress" {
					t.Fatalf("undisturbed RunSession = %q open=%v err=%v; want the session's result", line, open, err)
				}
				if slices.Contains(names, "session.superseded") {
					t.Errorf("events = %v: an undisturbed session was fenced", names)
				}
				return
			}
			if !errors.Is(err, ErrSuperseded) || line != "" {
				t.Fatalf("RunSession = %q, %v; want ErrSuperseded and no result line", line, err)
			}
			if !slices.Contains(names, "session.superseded") || !slices.Contains(names, "session.ended") {
				t.Errorf("events = %v, want session.ended then session.superseded", names)
			}
			if got := f.Bead(b.ID); got.Status != "in_progress" || bd.ClaimTokenOf(got) == "tokA" {
				t.Errorf("%s = %s token %q: the session's end must not touch the newer claim", b.ID, got.Status, bd.ClaimTokenOf(got))
			}
		})
	}
}

// The reconcile child learns its claim token from its parent: reconcileCmd carries the
// effort's token in the child's environment, and Sessions reads it back.
func TestReconcileChildCarriesTheClaimToken(t *testing.T) {
	effortTokens.Store("ef01", "tokA")
	defer effortTokens.Delete("ef01")
	cmd := reconcileCmd("mugicrew", t.TempDir(), "mc-b", "ef01", io.Discard)
	if !slices.Contains(cmd.Env, bd.ClaimTokenEnv+"=tokA") {
		t.Errorf("child env lacks %s=tokA", bd.ClaimTokenEnv)
	}
	if other := reconcileCmd("mugicrew", t.TempDir(), "mc-b", "ef02", io.Discard); slices.ContainsFunc(other.Env, func(e string) bool {
		return strings.HasPrefix(e, bd.ClaimTokenEnv+"=") && e != os.Getenv(bd.ClaimTokenEnv)
	}) {
		t.Error("an effort with no token still carried one")
	}
}

// A launcher that holds a claim exports its token (MUGICREW_CLAIM) to its agent; the agent's
// own reconcile of that bead is inside the claim and takes nothing. A token for another
// bead's claim is no proof for this one, so a nested reconcile of a different bead claims or
// is refused on its own (ADR 0470).
func TestClaimForRunPassesInsideItsOwnClaim(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	f := bdtest.New(t, bd.Bead{ID: "mc-a", Kind: contract.KindSignal, Status: "open"}, bd.Bead{ID: "mc-z", Kind: contract.KindSignal, Status: "open"})
	for _, id := range []string{"mc-a", "mc-z"} {
		if _, err := f.Claim(id, "open"); err != nil {
			t.Fatal(err)
		}
	}
	tokA, tokZ := bd.ClaimTokenOf(f.Bead("mc-a")), bd.ClaimTokenOf(f.Bead("mc-z"))
	if tokA == "" || tokA == tokZ {
		t.Fatalf("claims stamped %q and %q, want distinct tokens", tokA, tokZ)
	}

	t.Setenv(bd.ClaimTokenEnv, tokA) // the agent of mc-a's launch
	done, err := ClaimForRun(bd.Bead{ID: "mc-a"})
	if err != nil {
		t.Fatalf("the agent's own reconcile = %v, want it inside the claim", err)
	}
	done()
	if got := f.Bead("mc-a"); got.Status != "in_progress" || bd.ClaimTokenOf(got) != tokA {
		t.Errorf("mc-a = %s token %q: an agent's reconcile must not release or re-stamp its launcher's claim", got.Status, bd.ClaimTokenOf(got))
	}
	if _, err := ClaimForRun(bd.Bead{ID: "mc-z"}); !errors.Is(err, ErrClaimRefused) {
		t.Errorf("reconcile of another bead under mc-a's token = %v, want a refusal", err)
	}
	t.Setenv(bd.ClaimTokenEnv, "c-stale") // an old claim's token
	if _, err := ClaimForRun(bd.Bead{ID: "mc-a"}); !errors.Is(err, ErrClaimRefused) {
		t.Errorf("reconcile under a stale token = %v, want a refusal", err)
	}
}

// What a taken claim exports for the session it launches: the effort id (the agent's verbs
// read as inside a session) and the claim's own token, which is the one on the bead.
func TestClaimForRunExportsEffortAndToken(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	f := bdtest.New(t, bd.Bead{ID: "mc-a", Kind: contract.KindSignal, Status: "open"})
	done, err := ClaimForRun(bd.Bead{ID: "mc-a", Kind: contract.KindSignal})
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if os.Getenv(eventlog.EffortEnv) == "" {
		t.Error("the effort id is not exported")
	}
	if tok := bd.ClaimTokenOf(f.Bead("mc-a")); tok == "" || os.Getenv(bd.ClaimTokenEnv) != tok {
		t.Errorf("exported token %q, bead's %q", os.Getenv(bd.ClaimTokenEnv), tok)
	}
	// the nested call of that session, same bead: inside the claim
	if d2, err := ClaimForRun(bd.Bead{ID: "mc-a"}); err != nil {
		t.Errorf("the session's own reconcile = %v", err)
	} else {
		d2()
	}
}

// A failure to take the claim that is not "somebody holds it" is an error, not a refusal:
// a hand-run with no graph dir reports the dir.
func TestClaimForRunReportsNonClaimErrors(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", "")
	bdtest.New(t, bd.Bead{ID: "mc-a", Kind: contract.KindSignal, Status: "open"})
	_, err := ClaimForRun(bd.Bead{ID: "mc-a"})
	if err == nil || errors.Is(err, ErrClaimRefused) || !strings.Contains(err.Error(), "BEADS_DIR") {
		t.Errorf("ClaimForRun with no graph dir = %v, want a BEADS_DIR error that is not a refusal", err)
	}
}

// Ctrl-C or kill of a hand-run releases the claim it took before the process exits 128+signal,
// so it strands nothing; the claim of a newer execution is left alone.
func TestClaimForRunReleasesOnSignal(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	f := bdtest.New(t, bd.Bead{ID: "mc-a", Kind: contract.KindSignal, Status: "open"})
	exited := make(chan int, 1)
	orig := runExit
	runExit = func(code int) { exited <- code }
	t.Cleanup(liveSessions.reset) // the handler marks the process as stopping
	t.Cleanup(func() { runExit = orig })
	done, err := ClaimForRun(bd.Bead{ID: "mc-a", Kind: contract.KindSignal})
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if got := f.Bead("mc-a").Status; got != "in_progress" {
		t.Fatalf("status = %s after the claim", got)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exited:
		if code != 128+int(syscall.SIGTERM) {
			t.Errorf("exit code = %d, want %d", code, 128+int(syscall.SIGTERM))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not run the release")
	}
	if got := f.Bead("mc-a"); got.Status != "open" || got.Assignee != "" {
		t.Errorf("after SIGTERM = %s/%q, want the claim released", got.Status, got.Assignee)
	}
	if liveness.Held("mc-a") {
		t.Error("the dispatcher hold is still held after the signal")
	}
}

// A stale effort on a worktree route keeps its work but frees the branch: the tree stays on
// disk, detached, with its uncommitted changes, and the effort branch keeps its commits, so
// the newer execution's cut of the same branch is not refused as a foreign hold.
func TestStaleWorktreeIsDetachedKeepingItsWork(t *testing.T) {
	repo := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(repo, "init", "-b", "main")
	git(repo, "config", "user.email", "test@example.com")
	git(repo, "config", "user.name", "test")
	git(repo, "commit", "--allow-empty", "-m", "root")
	tree := filepath.Join(t.TempDir(), "stale")
	git(repo, "worktree", "add", "-b", "effort/mc-b", tree)
	git(tree, "commit", "--allow-empty", "-m", "stale work")
	tip := git(repo, "rev-parse", "effort/mc-b")
	wip := filepath.Join(tree, "wip.txt")
	if err := os.WriteFile(wip, []byte("unsaved"), 0o644); err != nil {
		t.Fatal(err)
	}

	next := filepath.Join(t.TempDir(), "next")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", next, "effort/mc-b").CombinedOutput(); err == nil {
		t.Fatalf("setup: a second checkout of the branch succeeded (%s); the stale tree should hold it", out)
	}
	detachTree(tree, nil)
	git(repo, "worktree", "add", next, "effort/mc-b") // the newer execution's cut
	if now := git(repo, "rev-parse", "effort/mc-b"); now != tip {
		t.Errorf("effort/mc-b = %s, want the stale commit %s", now, tip)
	}
	if data, err := os.ReadFile(wip); err != nil || string(data) != "unsaved" {
		t.Errorf("the stale tree lost its uncommitted work: %q, %v", data, err)
	}
	if head := git(tree, "rev-parse", "HEAD"); head != tip {
		t.Errorf("the detached tree is at %s, want %s", head, tip)
	}
}

// bd.RunSession does not call a superseded session done because the newer execution closed
// the bead: the handler sees the error and writes nothing (not even the Draft tie).
func TestSupersededSessionIsNotDoneWhenTheNewerExecutionClosedTheBead(t *testing.T) {
	b := bd.Bead{ID: "mc-b", Kind: contract.KindBuild}
	f := bdtest.New(t, stampedClaim(b, "tokA"))
	h := harnessFunc(func() (contract.Result, error) {
		takeOver(t, f, b.ID)
		f.Mutate(b.ID, func(x *bd.Bead) { x.Status = "closed" }) // the newer execution finished
		return contract.Result{}, nil
	})
	sctx, err := assemble(ctxOf{h}, b, nil, "tokA")
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := contract.NewInvocation(b.ID, "prompt")
	_, _, _, open, err := bd.RunSession(sctx, inv, bd.Show)
	if !errors.Is(err, ErrSuperseded) || !open {
		t.Errorf("RunSession = open %v, %v; want ErrSuperseded, not done", open, err)
	}
}

// armHandRun takes a hand-run claim on an open Signal and returns the graph and the channel
// the handler's exit code arrives on (runExit is stubbed for the test).
func armHandRun(t *testing.T, id string) (*bdtest.Fake, <-chan int, func()) {
	t.Helper()
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	f := bdtest.New(t, bd.Bead{ID: id, Kind: contract.KindSignal, Status: "open"})
	exited := make(chan int, 1)
	orig := runExit
	runExit = func(code int) { exited <- code }
	t.Cleanup(func() { runExit = orig })
	done, err := ClaimForRun(bd.Bead{ID: id, Kind: contract.KindSignal})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	t.Cleanup(liveSessions.reset) // the stub exit leaves the process running: reopen it for launches
	return f, exited, done
}

// sessionChild starts a process in its own process group (as a provider session is, ADR 0050)
// as the test process's child and registers it the way sessionHarness does. The channel
// closes once it has ended and been reaped.
// trapTerm makes it survive SIGTERM. The channel closes once the process has ended.
func sessionChild(t *testing.T, trapTerm bool) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	script := "sleep 60"
	if trapTerm {
		script = "trap '' TERM; read -r line"
	}
	cmd := exec.Command("sh", "-c", script)
	if trapTerm {
		// The second-signal test kills the test process before t.Cleanup.
		// EOF then releases the child and any inherited file locks.
		if _, err := cmd.StdinPipe(); err != nil {
			t.Fatal(err)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	liveSessions.start(cmd.Process.Pid) // what sessionHarness does on the backend's OnStart
	exit := make(chan struct{})
	go func() { cmd.Wait(); liveSessions.end(cmd.Process.Pid); close(exit) }()
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-exit })
	return cmd, exit
}

func waitExit(t *testing.T, exited <-chan int, within time.Duration) int {
	t.Helper()
	select {
	case code := <-exited:
		return code
	case <-time.After(within):
		t.Fatal("the signal handler did not end the process")
		return 0
	}
}

// A hand-run signalled while its session runs terminates the session's process group first
// (the group is its own, so the signal never reaches it) and only then hands the claim back:
// releasing with the session alive would let a second launch start beside it.
func TestHandRunSignalStopsTheSessionBeforeReleasing(t *testing.T) {
	f, exited, _ := armHandRun(t, "mc-k")
	_, ended := sessionChild(t, false)
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, exited, 10*time.Second); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code = %d, want %d", code, 128+int(syscall.SIGTERM))
	}
	select {
	case <-ended:
	default:
		t.Error("the session child is still running after the hand-run was signalled")
	}
	if got := f.Bead("mc-k"); got.Status != "open" || got.Assignee != "" {
		t.Errorf("after the signal = %s/%q, want the claim released once the session ended", got.Status, got.Assignee)
	}
}

// A session that survives SIGTERM keeps the claim in place: the bead stays in_progress, so no
// second launch starts beside the live one, and the hand-run still exits.
func TestHandRunSignalKeepsTheClaimWhileASessionSurvives(t *testing.T) {
	old := StopGrace
	StopGrace = 300 * time.Millisecond
	t.Cleanup(func() { StopGrace = old })
	evs := eventlogtest.Capture(t)
	f, exited, _ := armHandRun(t, "mc-v")
	sessionChild(t, true)
	time.Sleep(200 * time.Millisecond) // let the trap install before the TERM
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, exited, 10*time.Second); code != 128+int(syscall.SIGINT) {
		t.Errorf("exit code = %d, want %d", code, 128+int(syscall.SIGINT))
	}
	if got := f.Bead("mc-v"); got.Status != "in_progress" {
		t.Errorf("status = %s: the claim was released under a live session", got.Status)
	}
	if !slices.Contains(eventlogtest.Names(*evs), "claim.kept") {
		t.Errorf("events = %v, want claim.kept", eventlogtest.Names(*evs))
	}
}

// A hand-run started with SIGHUP ignored (nohup) keeps ignoring it: the claim handler must not
// re-enable the signal and turn a hangup into an exit.
func TestClaimForRunLeavesIgnoredSIGHUPIgnored(t *testing.T) {
	signal.Ignore(syscall.SIGHUP)
	t.Cleanup(func() { signal.Reset(syscall.SIGHUP) })
	_, exited, done := armHandRun(t, "mc-h")
	if !signal.Ignored(syscall.SIGHUP) {
		t.Fatal("ClaimForRun re-enabled an ignored SIGHUP")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exited:
		t.Fatalf("a hangup ended a nohup'd hand-run (exit %d)", code)
	case <-time.After(300 * time.Millisecond):
	}
	done()
	if !signal.Ignored(syscall.SIGHUP) {
		t.Error("finishing the run re-enabled the ignored SIGHUP")
	}
}

// A hung release (bd not answering) never traps the process: the exit follows after
// ReleaseTimeout, and the handler stops listening so a second signal takes the default action.
func TestInterruptedBoundsAHungRelease(t *testing.T) {
	old := ReleaseTimeout
	ReleaseTimeout = 100 * time.Millisecond
	t.Cleanup(func() { ReleaseTimeout = old })
	t.Cleanup(liveSessions.reset) // interrupted marks the process as stopping
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	start := time.Now()
	code := interrupted(newEffort(bd.Bead{ID: "mc-x"}, "e1"), syscall.SIGINT, func() { <-block })
	if code != 128+int(syscall.SIGINT) || time.Since(start) > 2*time.Second {
		t.Errorf("interrupted = %d after %s, want 130 within the timeout", code, time.Since(start))
	}
}

// A flock held by another dispatcher while the bead is still open (it has not yet swapped the
// status) is a refusal, not a generic claim error.
func TestClaimForRunRefusesAHeldFlockOnAnOpenBead(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	b := bd.Bead{ID: "mc-f", Kind: contract.KindSignal, Status: "open"}
	f := bdtest.New(t, b)
	h, err := liveness.Acquire("mc-f")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	done, err := ClaimForRun(b)
	if !errors.Is(err, ErrClaimRefused) || !errors.Is(err, liveness.ErrHeldByOther) || done != nil {
		t.Fatalf("ClaimForRun with the flock held = %v, done %v; want ErrClaimRefused wrapping ErrHeldByOther", err, done != nil)
	}
	if got := f.Bead("mc-f").Status; got != "open" {
		t.Errorf("status = %s, want open: a refused launch writes nothing", got)
	}
}

// T1: a stale effort over a real git tree (a native Build's effort worktree) is detached by
// Dispatch itself: its work and branch stay, and the branch is free for the next cut.
func TestStaleDispatchDetachesItsRealTree(t *testing.T) {
	cp := bd.Bead{ID: nativeCPID, Kind: contract.KindCheckpoint, Status: "open", Container: true}
	workspace, graph := planNativeBuild(t, cp)
	evs := eventlogtest.Capture(t)
	if err := bd.Claim(nativeBuildID); err != nil {
		t.Fatal(err)
	}
	b := graph.Bead(nativeBuildID)
	var tree, work string
	reconcileInWorktree = func(wt, _, _ string, _ io.Writer) error {
		tree = wt
		if err := os.Chdir(wt); err != nil {
			return err
		}
		defer os.Chdir(workspace)
		work = editBuild(t, "stale work")
		projecttest.WriteFile(t, "wip.txt", "unsaved")
		takeOver(t, graph, nativeBuildID)
		return nil
	}
	o, err := Dispatch(nil, franky.Franky{}, b, io.Discard, NewEffortID(), nil)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if !o.Stale {
		t.Fatal("Outcome.Stale = false for a superseded effort")
	}
	if !slices.Contains(eventlogtest.Names(*evs), "effort.stale_tree_detached") {
		t.Errorf("events = %v, want effort.stale_tree_detached", eventlogtest.Names(*evs))
	}
	gitOut := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if cur := gitOut(tree, "branch", "--show-current"); cur != "" {
		t.Errorf("the stale tree still has %q checked out: it holds the branch", cur)
	}
	if got := readHead(t, workspace, nativeEffort); got != work {
		t.Errorf("%s = %s, want the stale work %s kept", nativeEffort, got, work)
	}
	if data, err := os.ReadFile(filepath.Join(tree, "wip.txt")); err != nil || string(data) != "unsaved" {
		t.Errorf("the stale tree lost its uncommitted work: %q, %v", data, err)
	}
	gitOut(workspace, "worktree", "add", filepath.Join(t.TempDir(), "next"), nativeEffort) // the newer execution's cut
}

// A helper process the hand-run itself starts while it unwinds (a bd or git call, in its own
// group as bd/bd.go and git/git.go start them) is not a session: it is neither signalled nor
// waited for, so a session that died is not reported as a survivor and the claim is released.
func TestHelperChildIsNotASurvivingSession(t *testing.T) {
	old := StopGrace
	StopGrace = 600 * time.Millisecond
	t.Cleanup(func() { StopGrace = old })
	evs := eventlogtest.Capture(t)
	f, exited, _ := armHandRun(t, "mc-z")
	_, ended := sessionChild(t, false)
	go func() {
		<-ended
		cmd := exec.Command("sleep", "2")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if cmd.Start() == nil {
			t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
			cmd.Wait()
		}
	}()
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	waitExit(t, exited, 10*time.Second)
	if got := f.Bead("mc-z"); got.Status != "open" || got.Assignee != "" {
		t.Errorf("after the signal = %s/%q: the claim was kept with no session alive", got.Status, got.Assignee)
	}
	if slices.Contains(eventlogtest.Names(*evs), "claim.kept") {
		t.Errorf("events = %v: a helper child was reported as a surviving session", eventlogtest.Names(*evs))
	}
}

// An in-flight helper in its own group (a bd or git write, ADR 0050) survives the handler: only
// registered sessions are sent SIGTERM.
func TestInFlightHelperIsNotTerminated(t *testing.T) {
	_, exited, _ := armHandRun(t, "mc-y")
	marker := filepath.Join(t.TempDir(), "got-term")
	cmd := exec.Command("sh", "-c", `trap 'touch `+marker+`; exit 0' TERM; sleep 30 & wait`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); cmd.Wait() })
	time.Sleep(300 * time.Millisecond) // the trap is set
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	waitExit(t, exited, 10*time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the in-flight helper (not a session) was sent SIGTERM by the handler")
	}
}

// Only this process's own sessions are stopped: another live process, a different execution of
// the same bead for instance, is left alone.
func TestHandRunSignalLeavesAnotherExecutionAlone(t *testing.T) {
	_, exited, _ := armHandRun(t, "mc-o2")
	marker := filepath.Join(t.TempDir(), "got-term")
	other := exec.Command("sh", "-c", `trap 'touch `+marker+`; exit 0' TERM; sleep 30 & wait`)
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-other.Process.Pid, syscall.SIGKILL); other.Wait() })
	time.Sleep(300 * time.Millisecond)
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitExit(t, exited, 10*time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a process this run never started was sent SIGTERM")
	}
}

// sessionHarness registers the group the backend reports through Invocation.OnStart and drops
// it when the backend returns; after the stop began it launches nothing, and a session that
// starts in that window is terminated at once.
func TestSessionHarnessRegistersItsSessionGroup(t *testing.T) {
	t.Cleanup(liveSessions.reset)
	var during, after []int
	live := func() []int {
		liveSessions.mu.Lock()
		defer liveSessions.mu.Unlock()
		var out []int
		for pg := range liveSessions.groups {
			out = append(out, pg)
		}
		return out
	}
	h := sessionHarness{Harness: startFunc(func(inv contract.Invocation) (contract.Result, error) {
		inv.OnStart(4242424) // a pid no process has: only the registry is under test
		during = live()
		return contract.Result{}, nil
	})}
	inv, _ := contract.NewInvocation("mc-r1", "prompt")
	if _, err := h.Run(nil, inv); err != nil {
		t.Fatal(err)
	}
	after = live()
	if !slices.Equal(during, []int{4242424}) || len(after) != 0 {
		t.Errorf("registered during the run %v, after %v; want [4242424] then none", during, after)
	}

	liveSessions.stop(0)
	if _, err := h.Run(nil, inv); !errors.Is(err, ErrStopping) {
		t.Errorf("a launch after the stop began = %v, want ErrStopping", err)
	}
}

func TestSessionStartRetryChecksClaimPauseAndStop(t *testing.T) {
	t.Cleanup(liveSessions.reset)
	b := bd.Bead{ID: "mc-retry", Kind: contract.KindBuild}
	f := bdtest.New(t, stampedClaim(b, "tokA"))
	retryAllowed := false
	h := sessionHarness{token: "tokA", Harness: startFunc(func(inv contract.Invocation) (contract.Result, error) {
		if err := inv.BeforeStartRetry(); err != nil {
			t.Fatalf("current claim refused: %v", err)
		}
		if err := bd.Pause(b.ID, bd.PausedManual); err != nil {
			t.Fatal(err)
		}
		if err := inv.BeforeStartRetry(); err == nil {
			t.Fatal("retry allowed through a manual pause")
		}
		f.Seed(stampedClaim(b, "tokB"))
		if err := inv.BeforeStartRetry(); err == nil {
			t.Fatal("retry allowed after another execution claimed the bead")
		}
		f.Seed(stampedClaim(b, "tokA"))
		liveSessions.stop(0)
		if err := inv.BeforeStartRetry(); !errors.Is(err, ErrStopping) {
			t.Fatalf("retry on stop returned %v, want %v", err, ErrStopping)
		}
		retryAllowed = true
		return contract.Result{}, nil
	})}
	if _, err := h.Run(nil, contract.Invocation{BeadID: b.ID}); err != nil || !retryAllowed {
		t.Fatalf("guard did not run: %v", err)
	}
}

// startFunc is a Harness whose Run is fn, with the rest of the interface unused.
type startFunc func(contract.Invocation) (contract.Result, error)

func (f startFunc) Run(_ contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	return f(inv)
}
func (startFunc) LaunchCommand(contract.Invocation) (contract.LaunchCommand, error) {
	return nil, errors.New("unused")
}
func (startFunc) ResumeCommand(string, bool) (contract.AgentCommand, error) {
	return contract.AgentCommand{}, errors.New("unused")
}

// The handler stops listening after its first signal, so a second one takes the default action
// and ends the process even while the first is still waiting on a stubborn session. Run in a
// child process: the default action ends it.
func TestHandRunSecondSignalEndsTheProcess(t *testing.T) {
	if os.Getenv("MUGICREW_TEST_SECOND_SIGNAL") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHandRunSecondSignalEndsTheProcess$", "-test.v")
		cmd.Env = append(os.Environ(), "MUGICREW_TEST_SECOND_SIGNAL=1")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() { ended <- cmd.Wait() }()
		t.Cleanup(func() { cmd.Process.Kill() })
		ready := make(chan bool, 1)
		go func() {
			buf := make([]byte, 4096)
			var seen strings.Builder
			for {
				n, err := stdout.Read(buf)
				seen.Write(buf[:n])
				if strings.Contains(seen.String(), "READY-FOR-SIGNAL") {
					ready <- true
					return
				}
				if err != nil {
					ready <- false
					return
				}
			}
		}()
		select {
		case ok := <-ready:
			if !ok {
				t.Fatal("the child never became ready")
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the child never became ready")
		}
		cmd.Process.Signal(syscall.SIGINT)
		time.Sleep(700 * time.Millisecond) // the first signal is being handled: waiting on the stubborn session
		cmd.Process.Signal(syscall.SIGINT)
		select {
		case err := <-ended:
			if err == nil {
				t.Fatal("the child exited cleanly: the first signal's wait finished before the second signal")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a second SIGINT did not end the process: the handler was still listening")
		}
		return
	}
	StopGrace = 30 * time.Second
	armHandRun(t, "mc-second")
	runExit = os.Exit     // the real exit, after armHandRun's stub
	sessionChild(t, true) // survives SIGTERM, so the first signal waits the whole grace
	time.Sleep(200 * time.Millisecond)
	os.Stdout.WriteString("READY-FOR-SIGNAL\n")
	time.Sleep(60 * time.Second)
}

// The loop process claims through Claim, not ClaimForRun: it installs no signal handler and
// never marks the process as stopping, so neither an AFK effort nor a policy-launched HITL
// session (started by session.Start, outside sessionHarness) is ever refused with
// ErrStopping. Only a signalled hand-run enters that state.
func TestLoopClaimNeverEntersTheStoppingState(t *testing.T) {
	t.Setenv(eventlog.EffortEnv, "")
	t.Setenv(bd.ClaimTokenEnv, "")
	t.Setenv("BEADS_DIR", t.TempDir())
	t.Cleanup(liveSessions.reset)
	liveSessions.reset()
	f := bdtest.New(t, bd.Bead{ID: "mc-a", Kind: contract.KindSignal, Status: "open"})
	hold, err := Claim(f.Bead("mc-a"))
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if err := liveSessions.refuse(); err != nil {
		t.Errorf("after the loop's claim, a launch is refused: %v, want none", err)
	}
	if bd.ClaimTokenOf(f.Bead("mc-a")) == "" {
		t.Error("the loop's claim stamped no token")
	}
}
