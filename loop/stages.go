package loop

import (
	"fmt"
	"slices"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/registry"
	"jayulabs.org/mugicrew/session"
)

// StageRow is one open stage in the status report (`mugicrew ps --stages`): what it
// is and the one status and cause the loop's own verdicts put it in.
type StageRow struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Priority int    `json:"priority"` // effective (ADR 0410)
	Mode     string `json:"mode"`     // afk | hitl
	Stage
}

// Stages is the read-only status report: every open leaf stage classified into the
// closed vocabulary (StageStatus), from the same verdicts the tick uses, so "ready, not
// dispatched" and "running" are never the same word. limited is whether the loop holds
// claude dispatch for a usage limit; the one-shot caller reads it from the loop's lock.
// It writes nothing.
func Stages(limited bool) ([]StageRow, error) {
	StampModeSnapshots()
	effortSet.Store(memoEfforts(effortRefsAcross))
	ready, err := bd.Ready()
	if err != nil {
		return nil, err
	}
	open, err := bd.OpenList()
	if err != nil {
		return nil, err
	}
	inProgress, err := bd.InProgress()
	if err != nil {
		return nil, err
	}
	sessions, err := readSessions()
	if err != nil {
		return nil, err
	}
	orphaned := Orphans(inProgress)
	busy := CountInflight(inProgress, orphaned)
	env := newProgressionEnv(ProgressionSetting("."), open, sessions, limited, busy)
	return classifyStages(env, ready, open, orphaned, busy, NewLiveView(tickEfforts, open)), nil
}

// classifyStages is Stages' pure half. view may be nil: an AFK stage on the frontier
// then reads as a loop candidate without the eligibility verdict's reads.
func classifyStages(env ProgressionEnv, ready, open []bd.Bead, orphaned map[string]bool, busy int, view View) []StageRow {
	frontier := Readmit(ready, open)
	onFrontier := map[string]bool{}
	for _, b := range frontier {
		onFrontier[b.ID] = true
	}
	var rows []StageRow
	for _, b := range open {
		e, err := registry.Lookup(b.Kind)
		if err != nil || b.Event || b.Container || e.Mechanical || b.Status == "deferred" {
			continue
		}
		mode := registry.ModeOf(b.Kind, b.Labels)
		var st Stage
		switch {
		case b.Status == "in_progress" && mode == registry.AFK:
			st = Stage{Status: StatusRunning, Cause: "afk-effort-live"}
			if orphaned[b.ID] {
				st = Stage{Status: StatusOperationalFailure, Cause: "orphaned-claim-no-live-host"}
			}
		case b.Status == "in_progress":
			st = env.runningHITL(b)
		case mode == registry.HITL:
			st, _ = env.HITLStage(b)
		default:
			st = env.afkStage(b, onFrontier[b.ID], frontier, busy, view)
		}
		rows = append(rows, StageRow{ID: b.ID, Kind: string(b.Kind), Title: b.Title, Priority: env.priorityOf(b), Mode: string(mode), Stage: st})
	}
	slices.SortStableFunc(rows, func(a, b StageRow) int { return a.Priority - b.Priority })
	return rows
}

// Interactive interviews and legacy launchers can leave questions in the pane.
// Routine launches explicitly mark decisions. An unmarked stop needs diagnosis.
func (e ProgressionEnv) unfinishedTurn(b bd.Bead) StageStatus {
	if (e.Policy.Routine || b.Kind == contract.KindPrototype) && b.HasLabel(ProgressionLaunchedLabel) && !b.HasLabel(DecisionLabel) && b.Kind != contract.KindErrand {
		return StatusOperationalFailure
	}
	return StatusAwaitingHumanDecision
}

// runningHITL is the stage of an in_progress HITL bead from its session: a prompt up
// or an ended turn is the human's, an exited pane or a claim with no session is a
// failure to name unless a manual hold or an Errand's blockers explain the missing
// session, anything else is running.
func (e ProgressionEnv) runningHITL(b bd.Bead) Stage {
	auto := ""
	if b.HasLabel(ProgressionLaunchedLabel) {
		auto = ":autolaunched"
	}
	s := e.Sessions[b.ID]
	switch s.State {
	case session.Alive:
		switch {
		case s.Closing:
			return Stage{Status: StatusRunning, Cause: "closing" + auto}
		case s.Waiting == session.WaitAsk:
			return Stage{Status: StatusAwaitingHumanDecision, Cause: "prompt-up" + auto, Locator: sessionLocator(b.ID)}
		case s.Waiting == session.WaitTurn && s.Armed():
			return Stage{Status: StatusRunning, Cause: "closing:auto-exit-armed" + auto}
		case backgroundWait(s, b, backgroundLimit(e.Policy.MaxTurnMin)):
			return Stage{Status: StatusRunning, Cause: "background-work-pending" + auto}
		case s.Waiting == session.WaitTurn:
			return Stage{Status: e.unfinishedTurn(b), Cause: "turn-ended-no-closing-line" + auto, Locator: sessionLocator(b.ID)}
		}
		return Stage{Status: StatusRunning, Cause: "live-session" + auto}
	case session.Exited:
		return Stage{Status: StatusOperationalFailure, Cause: fmt.Sprintf("session-exited-rc-%d", s.RC)}
	}
	if bd.PausedBy(b, bd.PausedManual) {
		return Stage{Status: StatusManualHold, Cause: "paused:manual"}
	}
	switch b.Kind {
	case contract.KindErrand:
		// A launched Errand at rest has raised a decision (ADR 0471).
		if auto != "" {
			return Stage{Status: StatusAwaitingHumanDecision, Cause: "claim-at-rest"}
		}
		return e.blockedAtRest(b)
	case contract.KindSurgery, contract.KindDiscussion, contract.KindCheckup:
		return Stage{Status: StatusOperationalFailure, Cause: "claim-at-rest"}
	}
	return Stage{Status: StatusOperationalFailure, Cause: "claim-without-session"}
}

// blockedAtRest names the open blockers of an Errand at rest. The sprint board reads a
// wait on another ticket, a Latch or an MR Watch as progress (findIdle), so such a
// holder is only listed and st stays: it must not hide a lost claim.
func (e ProgressionEnv) blockedAtRest(b bd.Bead) Stage {
	st := Stage{Status: StatusOperationalFailure, Cause: "claim-at-rest"}
	holders := e.holdersOf(b)
	if len(holders) == 0 || bd.Paused(b) {
		return st
	}
	wait, ticket := waitOf(holders), TicketOf(b, e.Open)
	if ticket == "" || slices.ContainsFunc(holders, func(h bd.Bead) bool {
		return h.Kind == contract.KindLatch || h.Kind == contract.KindMRWatch || TicketOf(h, e.Open) != ticket
	}) {
		st.Holders = wait.Holders
		return st
	}
	return wait
}

// afkStage is an open AFK stage's status: the shared holds first, then, on the
// frontier, the eligibility verdict's cause mapped onto the vocabulary, then the pool
// and the provider. Off the frontier with no holder it waits on a prerequisite.
func (e ProgressionEnv) afkStage(b bd.Bead, onFrontier bool, frontier []bd.Bead, busy int, view View) Stage {
	if st, held := e.holdStage(b); held {
		return st
	}
	if !onFrontier {
		return Stage{Status: StatusAwaitingPrerequisite, Cause: "off-ready-frontier"}
	}
	if view != nil {
		v, err := Judge(b, ModeLoop, frontier, Inputs{}, view)
		switch {
		case err != nil:
			return Stage{Status: StatusOperationalFailure, Cause: "verdict-unreadable"}
		case !v.Runnable:
			return verdictStage(v)
		}
	}
	switch {
	case e.Limited:
		return Stage{Status: StatusResourceWait, Cause: "provider-limit"}
	case busy+e.Working >= Pool("."):
		return Stage{Status: StatusResourceWait, Cause: "afk-pool-full"}
	}
	return Stage{Status: StatusReadyNotDispatched, Cause: "loop-candidate"}
}

// verdictStage maps a not-runnable eligibility Verdict onto the vocabulary: a cause
// that waits on a human (a pivot, a defect, an approval, a Surgery, a rebase request),
// an outside owner (a foreign landing), or a prerequisite.
func verdictStage(v Verdict) Stage {
	st := Stage{Cause: string(v.Cause)}
	for _, h := range v.Holders {
		st.Holders = append(st.Holders, h.Bead.ID)
	}
	switch v.Cause {
	case CausePaused:
		st.Status, st.Cause = StatusOperationalFailure, "paused:"+v.PauseCause
		if v.PauseCause == bd.PausedManual {
			st.Status = StatusManualHold
		}
	case CauseInheritedPause:
		st.Status = StatusManualHold
	case CauseBehindMainline:
		st.Status = StatusOperationalFailure
	case CauseSurgeryHold, CauseDefectOpen, CausePivotOpen, CauseAwaitingApproval:
		st.Status = StatusAwaitingHumanDecision
	case CauseForeignLanding:
		st.Status = StatusAwaitingExternalOwner
	case CausePaced:
		st.Status = StatusReadyNotDispatched
	default:
		st.Status = StatusAwaitingPrerequisite
	}
	return st
}
