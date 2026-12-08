package dispatch

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/liveness"
	"jayulabs.org/mugicrew/session"
)

// Execution fencing and the hand-run claim (ADR 0470). A claim stamps its execution
// token on the bead (bd.ClaimKey) in the same atomic update as the status
// compare-and-swap. An execution reads its token once, right after it holds the claim
// (adopt), and checks it again before each step that applies a result to the bead:
// the integrate backstop's pauses and reopens, the publish, a failure's Draft delete,
// the claim release. A different token on the bead means a newer execution took it
// over (a recover, an abort or a hand edit released the claim in between), so this
// execution is stale: it writes nothing, keeps its tree and Drafts for the newer
// execution to adopt or a human to read, and records effort.stale.

// adopt reads the token b's claim carries and keeps it as this effort's. A bead that
// is not in_progress, carries no token (a claim taken before ADR 0470) or cannot be
// read leaves the effort unfenced: a missing proof of ownership is never a reason to
// drop a result.
func (e *effort) adopt(b bd.Bead) {
	cur, err := bd.Show(b.ID)
	if err != nil || cur.Status != "in_progress" {
		return
	}
	if e.token = bd.ClaimTokenOf(cur); e.token != "" {
		effortTokens.Store(e.id, e.token) // reconcileCmd hands it to the child's env
	}
}

// effortTokens maps a live effort id to its claim token, for the reconcile child it spawns.
var effortTokens sync.Map

// ErrSuperseded is a session's result refused because a newer execution holds the bead.
var ErrSuperseded = bd.ErrSuperseded

// supersededBy is the session fence (ADR 0470): the session that ran under claim token
// ended, and this re-reads bead id. A different token on it means a newer execution took
// the bead over while the session ran, so the session's result is refused: every handler
// sees an error and writes nothing (bd.RunSession returns it unread), and
// session.superseded is recorded at Warn. A missing token or a failed read refuses nothing.
func supersededBy(id, token string, attrs []any) error { return session.Superseded(id, token, attrs) }

// superseded reports whether cur, a fresh read of this effort's bead, names another
// execution's claim, and if so latches the effort stale and records effort.stale at
// Warn with the step (phase) that found it. A latched effort stays stale.
func (e *effort) superseded(cur bd.Bead, phase string) bool {
	if e.out.Stale {
		return true
	}
	owner := bd.ClaimTokenOf(cur)
	if e.token == "" || owner == "" || owner == e.token {
		return false
	}
	e.out.Stale = true
	slog.Warn("effort.stale", append(slices.Clip(e.attrs), "phase", phase, "token", e.token, "owner", owner, "status", cur.Status, "assignee", cur.Assignee)...)
	return true
}

// lost re-reads b and reports superseded. A failed read is not proof of anything, so
// it leaves the effort unfenced (the next step reads again).
func (e *effort) lost(b bd.Bead, phase string) bool {
	if e.out.Stale {
		return true
	}
	if e.token == "" {
		return false
	}
	cur, err := bd.Show(b.ID)
	if err != nil {
		return false
	}
	return e.superseded(cur, phase)
}

// ErrClaimRefused is a launch refused because the bead already has a claim.
var ErrClaimRefused = errors.New("claim refused")

// runExit ends the process after a signal released a hand-run's claim; a var so a test
// does not exit.
var runExit = os.Exit

// ClaimForRun is the claim a hand-run `mugicrew reconcile` takes before it launches
// a session, the same atomic claim the loop and run-now take (Claim: the per-effort
// flock, then the status compare-and-swap, ADR 0052 and ADR 0154), so a manual and
// an automatic launch of one stage cannot both run.
//
//   - A bead that is neither open nor in_progress (closed, deferred) takes no claim, as
//     before: the loop never dispatches it.
//   - A bead in_progress whose current claim token is the one this process was launched
//     under (MUGICREW_CLAIM, exported by every launcher that holds a claim and by a
//     dispatched effort) is the caller's own claim: it passes and takes nothing. A token
//     for another bead's claim does not match, so a nested reconcile of a different bead
//     claims or is refused on its own.
//   - Any other held bead is refused with ErrClaimRefused naming its owner, and nothing
//     launches. A failure to take the claim that is not "somebody holds it" (no graph
//     dir, a lock file error) is returned as that error, not as a refusal.
//
// The returned done releases what the run took and leaves a claim a newer execution
// holds alone; it is a no-op when no claim was taken. A claim it took is also released
// on SIGINT, SIGTERM and SIGHUP before the process exits 128+signal, so a Ctrl-C or kill
// does not strand it (SIGKILL still leaves an orphan for mugicrew recover, ADR 0391). It
// exports the effort id and token to the environment, for the session it launches.
func ClaimForRun(b bd.Bead) (done func(), err error) {
	cur, err := bd.Show(b.ID)
	if err != nil {
		return nil, err
	}
	switch cur.Status {
	case "open":
	case "in_progress":
		if tok := os.Getenv(bd.ClaimTokenEnv); tok != "" && tok == bd.ClaimTokenOf(cur) {
			return func() {}, nil // inside the caller's own claim
		}
		return nil, refusal(cur)
	default:
		return func() {}, nil
	}
	hold, err := Claim(cur)
	if err != nil {
		if again, serr := bd.Show(b.ID); serr == nil && again.Status != "open" {
			return nil, refusal(again)
		}
		var held *bd.HeldError
		if errors.Is(err, liveness.ErrHeldByOther) || errors.Is(err, bd.ErrClaimedSince) || errors.As(err, &held) {
			return nil, fmt.Errorf("%w: %s: %w", ErrClaimRefused, b.ID, err)
		}
		return nil, fmt.Errorf("claim %s: %w", b.ID, err)
	}
	e := newEffort(cur, NewEffortID())
	e.adopt(cur)
	// The session this run launches reads as inside the claim: its own mugicrew calls are an
	// agent's (session.CalledByAgent), and its session fence knows which claim it runs under.
	os.Setenv(eventlog.EffortEnv, e.id)
	if e.token != "" {
		os.Setenv(bd.ClaimTokenEnv, e.token)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			defer hold.Release() // after every bd write on b (ADR 0154)
			defer effortTokens.Delete(e.id)
			e.release(cur)
		})
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	stop := make(chan struct{})
	go func() {
		select {
		case s := <-sigs:
			slog.Warn("claim.signalled", append(slices.Clip(e.attrs), "signal", s.String())...)
			release()
			runExit(128 + int(s.(syscall.Signal)))
		case <-stop:
		}
	}()
	var finish sync.Once
	return func() {
		finish.Do(func() {
			signal.Stop(sigs)
			close(stop)
			release()
		})
	}, nil
}

// refusal is the error of a launch that found b held: who holds it and what to do.
func refusal(b bd.Bead) error {
	who := b.Assignee
	if who == "" {
		who = "another execution"
	}
	state := "a live dispatcher or session holds it"
	if !liveness.Held(b.ID) && !liveness.Alive([]string{b.ID})[b.ID] {
		state = "no live process reads it (an orphaned claim): run mugicrew recover " + b.ID
	}
	return fmt.Errorf("%w: %s is %s, claimed by %s: not launched; %s", ErrClaimRefused, b.ID, b.Status, who, state)
}

// detachTree frees a stale effort's branch without touching its work: the tree stays on
// disk with its uncommitted changes, detached at the commit it was on, and the effort
// branch keeps every commit. Left checked out, the stale tree would hold the branch, and
// the newer execution's cut would be refused as a foreign hold (ADR 0054) and paused. A
// failed detach is logged and leaves the tree as it is. Best effort.
func detachTree(wt string, attrs []any) {
	out, err := exec.Command("git", "-C", wt, "checkout", "--detach").CombinedOutput()
	if err != nil {
		slog.Warn("effort.stale_tree_kept", append(slices.Clip(attrs), "tree", wt, "err", strings.TrimSpace(string(out)))...)
		return
	}
	slog.Info("effort.stale_tree_detached", append(slices.Clip(attrs), "tree", wt)...)
}
