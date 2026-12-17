package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/loop"
	"jayulabs.org/mugicrew/looplock"
	"jayulabs.org/mugicrew/route"
	"jayulabs.org/mugicrew/tui"
)

// orphans is the shared Orphaned-claim reading (ADR 0391), a var so the verb is
// testable with no live processes.
var orphans = loop.Orphans

// psRow is one active AFK effort in the effort liveness view (ADR 0032 §2).
type psRow struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	Assignee  string `json:"assignee"`
	Command   string `json:"command"`
	StartedAt string `json:"started_at"` // RFC 3339; empty if bd has no claim time
	Age       string `json:"age"`        // age-since-claim — never a liveness signal (ADR 0025)
	Liveness  string `json:"liveness"`   // alive | dead
}

const psUsage = "usage: mugicrew ps [--stages|--board] [--json]"

// runPs is `mugicrew ps [--json]`: a one-shot snapshot of every active AFK effort
// and whether anything is running for it (ADR 0032 §1). Observe-only — it never
// writes to bd, and a dead effort is rendered, not an error (ADR 0031).
func runPs(argv []string, w io.Writer) error {
	var asJSON, stages, board bool
	for _, a := range argv {
		switch a {
		case "--json":
			asJSON = true
		case "--board":
			board = true
		case "--stages":
			stages = true
		default:
			return errors.New(psUsage)
		}
	}
	inheritGraph()
	if board {
		if stages {
			return errors.New(psUsage)
		}
		return printBoard(w, asJSON)
	}
	if stages {
		return runPsStages(w, asJSON)
	}
	loop.StampModeSnapshots()
	all, err := bd.InProgress()
	if err != nil {
		return err
	}
	var efforts []bd.Bead
	for _, b := range all {
		if loop.IsActiveAFKEffort(b) {
			efforts = append(efforts, b)
		}
	}
	orphaned := orphans(efforts)
	rows := []psRow{}
	for _, b := range efforts {
		r := psRow{ID: b.ID, Title: b.Title, Kind: string(b.Kind), Assignee: b.Assignee,
			Command: effortCommand(b), Age: tui.HumanAge(b.Started), Liveness: "alive"}
		if !b.Started.IsZero() {
			r.StartedAt = b.Started.UTC().Format(time.RFC3339)
		}
		if orphaned[b.ID] {
			r.Liveness = "dead"
		}
		rows = append(rows, r)
	}
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tLIVENESS\tCLAIMED_AGO\tASSIGNEE\tCOMMAND\tTITLE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Kind, r.Liveness, r.Age, r.Assignee, r.Command, r.Title)
	}
	return tw.Flush()
}

// effortCommand constructs what dispatch spawns for the bead: worktree-routed
// kinds re-enter via the reconcile subprocess, the rest run claude directly with
// --name <id>. Built from the bead, not read from the process — nothing is captured.
// An unroutable bead (e.g. a Build missing its parent edge) can't have been
// spawned as either, so it shows "?" rather than a misleading command.
func effortCommand(b bd.Bead) string {
	d, err := route.Route(b)
	if err != nil {
		return "?"
	}
	if d.Placement != route.RepoRoot {
		return "mugicrew reconcile " + b.ID
	}
	return "claude -p … --name " + b.ID
}

// loopLimited reports whether the running loop holds claude dispatch for a usage
// limit, read from its lock body; no readable lock is not limited. A var so the verb
// is testable with no live loop.
var loopLimited = func() bool {
	common, err := git.CommonDir()
	if err != nil {
		return false
	}
	path, err := looplock.Resolve(common)
	if err != nil {
		return false
	}
	st, err := looplock.Read(path)
	return err == nil && st.State == looplock.Limited
}

// stageRows is loop.Stages, a var so the verb is testable with no live graph.
var stageRows = loop.Stages

// runPsStages is `mugicrew ps --stages [--json]`: every open leaf stage in the closed
// status vocabulary (ready-not-dispatched, running, awaiting-human-decision, ...) with
// the one cause that puts it there, so a stage the loop will not start reads as what it
// is, never as "queued" or "resumed". Observe-only.
func runPsStages(w io.Writer, asJSON bool) error {
	rows, err := stageRows(loopLimited())
	if err != nil {
		return err
	}
	if rows == nil {
		rows = []loop.StageRow{}
	}
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tP\tMODE\tSTATUS\tCAUSE\tHOLDERS\tLOCATOR\tTITLE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\tP%d\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Kind, r.Priority, r.Mode, r.Status, r.Cause, strings.Join(r.Holders, ","), r.Locator, r.Title)
	}
	return tw.Flush()
}

func printBoard(w io.Writer, asJSON bool) error {
	common, err := git.CommonDirOf(".")
	if err != nil {
		return err
	}
	b, err := loop.ReadBoard(common)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(w).Encode(b)
	}
	fmt.Fprintf(w, "Sprint %s · %s · age %s · Jira error %q · MR read failed %t\n", b.Project, b.At.UTC().Format(time.RFC3339), time.Since(b.At).Round(time.Minute), b.Error, b.MRError)
	for _, gap := range b.Gaps {
		fmt.Fprintln(w, "Coverage gap:", gap)
	}
	for _, c := range b.Pending {
		fmt.Fprintf(w, "Pending %s %s comment=%s mention=%t owner=%s delivered=%t id=%s\n", c.Ticket, c.Kind, c.Comment, c.Mention, c.Owner, c.Delivered, c.ID)
	}
	for _, g := range b.StaleWatches {
		fmt.Fprintf(w, "Check MR Watch %s %s no confirmed read since %s\n", g.ID, g.Ticket, g.Since.Format(time.RFC3339))
	}
	if b.GraphError {
		fmt.Fprintln(w, "Sprint links incomplete. Native priorities apply.")
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKET\tPRIORITY\tBLOCKS\tDEPTH\tBOOST\tJIRA\tSTAGE\tCAUSE\tAGE\tNEXT")
	ids := slices.Sorted(maps.Keys(b.Stages))
	for _, t := range b.Tickets {
		next := ""
		priority, depth, boost := t.Priority, fmt.Sprint(t.Depth), "-"
		if t.Inherited != "" {
			priority += " → " + t.Inherited
		}
		if t.Cycle {
			depth = "cycle"
		}
		if t.Boost > 0 {
			boost = fmt.Sprintf("P%d", t.Boost)
		}
		if t.Owner != "" {
			next = "owned by " + t.Owner
		}
		if t.Idle != "" {
			next = "IDLE " + t.Idle
			if r := b.Recovery[t.Key]; r.Result != "" {
				next += " " + r.Result
			}
		}
		if len(t.BlocksOn) > 0 {
			next = "depends on " + strings.Join(t.BlocksOn, ",")
		}
		if t.Return != "" {
			next += " verify QA return " + t.Return + " " + t.QAAction
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t\t\t\t%s\n", t.Key, priority, t.BlockedCount, depth, boost, t.Status, next)
		printTicketStages(tw, t.Key, ids, b.Stages)
		for _, m := range t.MRs {
			fmt.Fprintf(tw, "\t\t\t\t\t\t%s\n", m)
		}
	}
	return tw.Flush()
}

// Only combine waits with an identified common dependency. Matching pause
// labels alone don't show that two failures have the same underlying cause.
func printTicketStages(w io.Writer, ticket string, ids []string, stages map[string]loop.Observation) {
	type key struct{ checkpoint, cause, next, id string }
	var order []key
	groups := map[key][]string{}
	shown := map[string]bool{}
	for _, id := range ids {
		o := stages[id]
		if o.Ticket != ticket {
			continue
		}
		k := key{o.Checkpoint, o.Cause, o.Next, id}
		if o.Checkpoint != "" && o.CheckpointWait == "pool" && !shown[o.Checkpoint] {
			fmt.Fprintf(w, "\t\t\t\t\t\t%s checkpoint\tlast admission: pool\t\tcheck parent outcome after a slot frees up\n", o.Checkpoint)
			shown[o.Checkpoint] = true
		}
		holder, wait := strings.CutPrefix(o.Next, "wait for ")
		if o.Checkpoint != "" && (o.Cause == "afk-pool-full" || wait && strings.TrimSpace(holder) != "" && holder != "owner") {
			k.id = ""
		}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], id)
	}
	for _, k := range order {
		members := groups[k]
		first := stages[members[0]]
		label, since := members[0]+" "+first.Kind, first.Since
		if len(members) > 1 {
			label = fmt.Sprintf("%s (%d stages)", k.checkpoint, len(members))
			for _, id := range members[1:] {
				if t := stages[id].Since; t.Before(since) {
					since = t
				}
			}
		}
		fmt.Fprintf(w, "\t\t\t\t\t\t%s\t%s\t%s\t%s\n", label, k.cause, time.Since(since).Round(time.Minute), k.next)
	}
}
