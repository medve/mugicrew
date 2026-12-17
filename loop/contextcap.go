package loop

import (
	"log/slog"
	"maps"
	"slices"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/registry"
)

// contextCaps is the per-context cap read, a seam so the cap's tests set caps with no
// config file.
var contextCaps = cfglayer.ContextCaps

// contextOwnerDepth bounds the walk from a leaf up to the bead carrying its context:
// label (a Build's Checkpoint, or that Checkpoint's Initiative).
const contextOwnerDepth = 4

// capKind is the kinds a context cap counts and holds: the efforts that run a worker
// session whose suite takes the shared test slot (ADR 0473 §1). Mechanical kinds (a
// Landing, a Rollback, an MR Watch, a Latch), a Review, Research and the like never
// wait on that slot and are never held by it.
func capKind(k contract.Kind) bool {
	return k == contract.KindBuild || k == contract.KindCritique || k == contract.KindConflict
}

// contextCap is one tick's per-context dispatch cap (ADR 0473): used counts the AFK
// efforts already running per context, and admit refuses a pick whose context is full.
// A nil *contextCap admits everything, so a Workspace with no max_afk pays nothing.
type contextCap struct {
	caps map[string]int
	used map[string]int
	open map[string]bd.Bead // the tick's open list: an ancestor in it costs no read
	anc  map[string]ancestorContext
	// refused is each refused bead and the context it waited on; admitted is the beads
	// the cap let through, both for the loop's wait event.
	refused   map[string]capRefusal
	admitted  map[string]bool
	available map[string]int
}

// capRefusal is a bead the cap held back and the context that was full.
type capRefusal struct {
	b    bd.Bead
	name string
}

// ancestorContext is the resolved context of one ancestor bead, cached by its id for the tick.
type ancestorContext struct {
	name string
	ok   bool // false: the read failed; cached for the tick so a persistent failure costs one read
}

// capRunning is the in-progress beads that hold a pool slot and may count against a
// cap: AFK-mode beads that are not orphaned (a HITL session or an orphaned claim holds
// none, as in CountInflight).
func capRunning(inProgress []bd.Bead, orphaned map[string]bool) []bd.Bead {
	var running []bd.Bead
	for _, b := range inProgress {
		if registry.IsMode(b.Kind, b.Labels, registry.AFK) && !orphaned[b.ID] {
			running = append(running, b)
		}
	}
	return running
}

// newContextCap reads the caps and counts the running efforts per capped context. It
// returns nil when no context sets max_afk, having read no bead. A running effort whose
// context cannot be read is counted against every capped context and logged: a transient
// read failure must not admit one effort too many. Ancestors come from open (the tick's
// list) first; bd.Show is called only for an id missing from it, once per id.
func newContextCap(running, open []bd.Bead) *contextCap {
	caps := contextCaps(".")
	if len(caps) == 0 {
		return nil
	}
	c := &contextCap{caps: caps, used: map[string]int{}, open: make(map[string]bd.Bead, len(open)),
		anc: map[string]ancestorContext{}, refused: map[string]capRefusal{}, admitted: map[string]bool{}}
	for _, b := range open {
		c.open[b.ID] = b
	}
	for _, b := range running {
		if !capKind(b.Kind) {
			continue
		}
		name, ok := c.context(b)
		switch {
		case !ok:
			slog.Warn("context.unresolved", append(eventlog.BeadAttrs(b), "effect", "counted against every capped context")...)
			for n := range c.caps {
				c.used[n]++
			}
		case name != "":
			c.used[name]++
		}
	}
	return c
}

// context is the context: label of b or of the nearest ancestor that carries one
// (leaves carry none, ADR 0166). ok is false when an ancestor could not be read.
func (c *contextCap) context(b bd.Bead) (name string, ok bool) {
	if name = bd.ContextOf(b); name != "" || b.Parent == "" {
		return name, true
	}
	return c.ancestor(b.Parent, 1)
}

func (c *contextCap) ancestor(id string, depth int) (string, bool) {
	if a, hit := c.anc[id]; hit {
		return a.name, a.ok
	}
	b, found := c.open[id]
	if !found {
		var err error
		if b, err = bd.Show(id); err != nil {
			c.anc[id] = ancestorContext{} // cached: one failing read per ancestor per tick
			return "", false
		}
	}
	name, ok := bd.ContextOf(b), true
	if name == "" && b.Parent != "" && depth < contextOwnerDepth {
		name, ok = c.ancestor(b.Parent, depth+1)
	}
	c.anc[id] = ancestorContext{name, ok}
	return name, ok
}

// admit says whether b may start now and, when it may, counts it against its context.
// Only capKind beads are ever held; a bead whose context cannot be read is not held.
func (c *contextCap) admit(b bd.Bead) bool {
	if c == nil || !capKind(b.Kind) {
		return true
	}
	name, ok := c.context(b)
	limit, capped := c.caps[name]
	if !ok || !capped {
		return true
	}
	if c.available == nil {
		c.available = map[string]int{}
	}
	c.available[b.ID] = max(0, limit-c.used[name])
	if c.used[name] >= limit {
		c.refused[b.ID] = capRefusal{b, name}
		return false
	}
	c.used[name]++
	c.admitted[b.ID] = true
	return true
}

// noteContextWaits logs one progression.waiting (resource wait, cause context-afk-full)
// per bead the cap held back, again only when the context it waits on changes. A bead is
// forgotten only once it is admitted or is no longer a candidate: a tick that never
// reached it (the pool was full) keeps its entry, so the wait is not told again.
func (l *Loop) noteContextWaits(c *contextCap, cands []bd.Bead) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctxWaits == nil {
		l.ctxWaits = map[string]string{}
	}
	listed := make(map[string]bool, len(cands))
	for _, b := range cands {
		listed[b.ID] = true
	}
	for id := range l.ctxWaits {
		if c == nil || c.admitted[id] || !listed[id] {
			delete(l.ctxWaits, id)
		}
	}
	if c == nil {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(c.refused)) {
		name := c.refused[id].name
		if l.ctxWaits[id] == name {
			continue
		}
		l.ctxWaits[id] = name
		slog.Info("progression.waiting", append(eventlog.BeadAttrs(c.refused[id].b), "status", string(StatusResourceWait), "cause", "context-afk-full", "holders", name, "max_afk", c.caps[name])...)
	}
}

// Tick selection is distinct from the subsequent claim and session start.
// Never infer a claim from a free slot or an attempted dispatch.
type admissionEvent struct {
	reason   string
	priority int
}

func (l *Loop) noteAdmission(at time.Time, cands, open []bd.Bead, reasons map[string]string, sent map[string]bool, free int, cc *contextCap) {
	next := make(map[string]admissionEvent, len(cands))
	env := ProgressionEnv{Open: idleMap(open)}
	for _, b := range cands {
		cause := reasons[b.ID]
		if cause == "" {
			cause = "policy"
			if sent[b.ID] {
				cause = "dispatch"
			} else if l.leaving() {
				cause = "drain"
			}
		}
		p := l.sprint.priority(b.ID, env.priorityOf(b))
		next[b.ID] = admissionEvent{cause, p}
		if l.admission[b.ID] == next[b.ID] {
			continue
		}
		cap, left := -1, -1
		if cc != nil && capKind(b.Kind) {
			if n, ok := cc.available[b.ID]; ok {
				left = n
			}
			if r, ok := cc.refused[b.ID]; ok {
				cap = cc.caps[r.name]
			} else if cc.admitted[b.ID] {
				name, _ := cc.context(b)
				cap = cc.caps[name]
			}
		}
		slog.Info("loop.admission", "bead", b.ID, "kind", string(b.Kind), "priority", p, "free", max(free, 0), "candidate_at", at, "max_afk", cap, "context_free", left, "cause", cause)
	}
	l.admission = next
}
