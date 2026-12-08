package dispatch

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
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
// only when the caller did not ignore it, as under nohup) the process first SIGTERMs the
// session it launched, which runs in its own process group, then releases the claim and exits
// 128+signal; a session that survives keeps the claim for mugicrew recover (see interrupted).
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
			runExit(interrupted(e, b.ID, s.(syscall.Signal), release))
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
// never traps the process (as AbandonTimeout does for an abandon).
var ReleaseTimeout = AbandonTimeout

// StopGrace is how long a signalled hand-run waits for its session to die after SIGTERM.
var StopGrace = 2 * time.Second

// interrupted is what a hand-run does on SIGINT, SIGTERM or SIGHUP, and the exit code it
// ends with. The session it launched lives in its own process group (ADR 0050), so the
// signal never reaches it: the hand-run first SIGTERMs that group the way Abort does and
// waits StopGrace for it to end. Releasing the claim with the session still running would
// hand the bead back to a second launch while the first still works on it, so a session
// that survives keeps the claim in place (the process table then reads it live, and
// mugicrew recover refuses it until it ends). Otherwise the claim is released, bounded by
// ReleaseTimeout.
func interrupted(e *effort, id string, s syscall.Signal, release func()) int {
	slog.Warn("claim.signalled", append(slices.Clip(e.attrs), "signal", s.String())...)
	if left := stopSession(id); len(left) > 0 {
		slog.Warn("claim.kept", append(slices.Clip(e.attrs), "pids", left, "why", "a live session survived SIGTERM; mugicrew recover once it ends")...)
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

// stopSession SIGTERMs the process group of every live process this one started (the
// provider session and whatever it spawned; a session's argv carries no bead id, so the
// process table by id cannot find it) and of any effort process the table reads for id,
// waits up to StopGrace for them to go, and returns those still alive.
func stopSession(id string) []int {
	self := os.Getpid()
	live := func() []int {
		pids := slices.DeleteFunc(slices.Concat(sessionProcs(self), abortPids(id)), func(pid int) bool { return pid == self })
		slices.Sort(pids)
		return slices.Compact(pids)
	}
	pids := live()
	for _, pid := range pids {
		term := killGroup
		if pg, err := syscall.Getpgid(pid); err == nil && pg == syscall.Getpgrp() {
			term = func(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) } // never our own group
		}
		if err := term(pid); err != nil && !errors.Is(err, syscall.ESRCH) {
			slog.Warn("claim.stop_failed", "pid", pid, "err", err.Error())
		}
	}
	for deadline := time.Now().Add(StopGrace); len(pids) > 0 && time.Now().Before(deadline); {
		time.Sleep(25 * time.Millisecond)
		pids = live()
	}
	return pids
}

// sessionProcs are the live descendants of pid (children, their children, and so on), read
// off one `ps` pass so it holds on Linux and macOS alike. A zombie is not alive, the ps
// process itself is not counted, and an unreadable table reads as none. A var so tests stub it.
var sessionProcs = func(pid int) []int {
	cmd := exec.Command("ps", "-A", "-o", "pid=,ppid=,stat=")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	kids := map[int][]int{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || strings.HasPrefix(f[2], "Z") {
			continue
		}
		p, err1 := strconv.Atoi(f[0])
		pp, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil || p == cmd.Process.Pid {
			continue
		}
		kids[pp] = append(kids[pp], p)
	}
	var all []int
	for queue := kids[pid]; len(queue) > 0; queue = queue[1:] {
		all = append(all, queue[0])
		queue = append(queue, kids[queue[0]]...)
	}
	return all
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
