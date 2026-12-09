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
	"time"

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
// holds alone; it is a no-op when no claim was taken. On SIGINT, SIGTERM and SIGHUP (SIGHUP
// only when the caller did not ignore it, as under nohup) the process first stops launching and
// SIGTERMs the group of each session it started (they run in their own process groups), then
// releases the claim and exits 128+signal; a session that survives keeps the claim in place (see
// interrupted).
// SIGKILL still leaves an orphan for mugicrew recover, ADR 0391. It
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
	sigList := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup's: Notify would re-enable a signal the caller ignored
		sigList = append(sigList, syscall.SIGHUP)
	}
	signal.Notify(sigs, sigList...)
	stop := make(chan struct{})
	go func() {
		select {
		case s := <-sigs:
			signal.Stop(sigs) // a second signal takes its default action and ends the process
			runExit(interrupted(e, s.(syscall.Signal), release))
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

// ReleaseTimeout bounds the release a signalled hand-run makes before it exits, so a hung bd
// never traps the process. It is not AbandonTimeout: a release is a bd read and a write, and
// under load each call alone can take seconds, so a short bound loses the release and leaves
// the claim for mugicrew recover. A second signal ends the process at once regardless.
var ReleaseTimeout = 15 * time.Second

// StopGrace is how long a signalled hand-run waits for its sessions to die after SIGTERM.
var StopGrace = 2 * time.Second

// interrupted is what a hand-run does on SIGINT, SIGTERM or SIGHUP, and the exit code it
// ends with. The session it launched lives in its own process group (ADR 0050), so the
// signal never reaches it: the hand-run first stops launching, SIGTERMs the group of each
// provider session it started and waits StopGrace for those groups to end. Releasing the
// claim with a session still running would hand the bead back to a second launch while the
// first still works on it, so a session that survives keeps the claim in place. Otherwise the
// claim is released, bounded by ReleaseTimeout.
//
// A kept claim protects the bead only while the process table can attribute the survivor to
// it: a claude session carries --name <bead> in its argv, a worktree-route session has its
// tree as cwd (ADR 0391). A codex session on a repo-root route has neither, so recover may
// read that claim as an orphan while the session still runs.
func interrupted(e *effort, s syscall.Signal, release func()) int {
	slog.Warn("claim.signalled", append(slices.Clip(e.attrs), "signal", s.String())...)
	if left := liveSessions.stop(StopGrace); len(left) > 0 {
		slog.Warn("claim.kept", append(slices.Clip(e.attrs), "pgids", left, "why", "a live session survived SIGTERM; mugicrew recover once it ends")...)
		return 128 + int(s)
	}
	finished := make(chan struct{})
	go func() { release(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(ReleaseTimeout):
		slog.Warn("claim.release_timed_out", append(slices.Clip(e.attrs), "after", ReleaseTimeout.String())...)
	}
	return 128 + int(s)
}

// ErrStopping is a launch refused because the process is being signalled to end.
var ErrStopping = errors.New("not launched: the process is stopping")

// sessionSet is the process groups of the provider sessions this process started, each
// registered by sessionHarness when its backend reports the pid (contract.Invocation.OnStart)
// and dropped when the backend returns. It is how a signalled hand-run knows exactly which
// groups to stop: not the bd, git and Forge calls it has in flight (their own groups survive
// Ctrl-C on purpose, ADR 0050), not its own helpers, and not another execution's processes.
type sessionSet struct {
	mu       sync.Mutex
	groups   map[int]struct{}
	stopping bool
}

var liveSessions sessionSet

// start registers pgid, the leader pid of a session just started. A session that starts
// after the stop began is terminated at once.
func (s *sessionSet) start(pgid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groups == nil {
		s.groups = map[int]struct{}{}
	}
	s.groups[pgid] = struct{}{}
	if s.stopping {
		termGroup(pgid)
	}
}

func (s *sessionSet) end(pgid int) {
	s.mu.Lock()
	delete(s.groups, pgid)
	s.mu.Unlock()
}

// refuse is the error of a launch attempted after the stop began, nil otherwise.
func (s *sessionSet) refuse() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return ErrStopping
	}
	return nil
}

// reset reopens the set for launches (tests: a real process exits instead).
func (s *sessionSet) reset() {
	s.mu.Lock()
	s.stopping, s.groups = false, nil
	s.mu.Unlock()
}

// stop refuses further launches, SIGTERMs every registered group and waits up to grace for the
// set to empty (a backend drops its group when its process has been reaped). It returns the
// groups still alive.
func (s *sessionSet) stop(grace time.Duration) []int {
	s.mu.Lock()
	s.stopping = true
	for pgid := range s.groups {
		termGroup(pgid)
	}
	s.mu.Unlock()
	alive := func() []int {
		s.mu.Lock()
		defer s.mu.Unlock()
		var out []int
		for pgid := range s.groups {
			if syscall.Kill(-pgid, 0) == nil {
				out = append(out, pgid)
			}
		}
		slices.Sort(out)
		return out
	}
	left := alive()
	for deadline := time.Now().Add(grace); len(left) > 0 && time.Now().Before(deadline); {
		time.Sleep(25 * time.Millisecond)
		left = alive()
	}
	return left
}

// termGroup SIGTERMs process group pgid, never this process's own.
func termGroup(pgid int) {
	if pgid > 1 && pgid != syscall.Getpgrp() {
		syscall.Kill(-pgid, syscall.SIGTERM)
	}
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
