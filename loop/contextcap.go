package loop

import (
	"log/slog"
	"maps"
	"slices"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/eventlog"
)

// Seams under the per-context cap, so its tests run with no live bd or config.
var (
	contextCaps = cfglayer.ContextCaps
	showBead    = bd.Show
)

// contextOwnerDepth bounds the walk from a leaf up to the bead carrying its context:
// label (a Build's Checkpoint, or that Checkpoint's Initiative).
const contextOwnerDepth = 4

// contextCap is one tick's per-context dispatch cap (ADR 0473): used counts the AFK
// efforts already running per context, and admit refuses a pick whose context is full.
// A nil *contextCap admits everything, so a Workspace with no max_afk pays nothing.
type contextCap struct {
	caps map[string]int
	used map[string]int
	of   map[string]string // bead id -> context, "" for none: one read per bead per tick
	// refused is each refused bead and the context it waited on, for the loop's wait event.
	refused map[string]capRefusal
}

// newContextCap reads the caps and counts the in-flight AFK efforts per capped
// context. It returns nil when no context sets max_afk, having read no bead.
// running is the in-progress AFK beads that hold a pool slot (not orphaned).
func newContextCap(running []bd.Bead) *contextCap {
	caps := contextCaps(".")
	if len(caps) == 0 {
		return nil
	}
	c := &contextCap{caps: caps, used: map[string]int{}, of: map[string]string{}, refused: map[string]capRefusal{}}
	for _, b := range running {
		if name := c.context(b); name != "" {
			c.used[name]++
		}
	}
	return c
}

// context is the context: label of b or of the nearest ancestor that carries one
// (leaves carry none, ADR 0166). An unreadable ancestor is no context: the cap
// never blocks what it cannot place.
func (c *contextCap) context(b bd.Bead) string {
	if name, ok := c.of[b.ID]; ok {
		return name
	}
	name, cur := bd.ContextOf(b), b
	for depth := 0; name == "" && cur.Parent != "" && depth < contextOwnerDepth; depth++ {
		parent, err := showBead(cur.Parent)
		if err != nil {
			break
		}
		name, cur = bd.ContextOf(parent), parent
	}
	c.of[b.ID] = name
	return name
}

// admit says whether b may start now and, when it may, counts it against its context.
func (c *contextCap) admit(b bd.Bead) bool {
	if c == nil {
		return true
	}
	name := c.context(b)
	limit, capped := c.caps[name]
	if !capped {
		return true
	}
	if c.used[name] >= limit {
		c.refused[b.ID] = capRefusal{b, name}
		return false
	}
	c.used[name]++
	return true
}

// noteContextWaits logs one progression.waiting (resource wait, cause context-afk-full)
// per bead the cap held back, again only when the context it waits on changes, and
// forgets beads that are no longer held.
func (l *Loop) noteContextWaits(c *contextCap) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctxWaits == nil {
		l.ctxWaits = map[string]string{}
	}
	var refused map[string]capRefusal
	if c != nil {
		refused = c.refused
	}
	for id := range l.ctxWaits {
		if _, still := refused[id]; !still {
			delete(l.ctxWaits, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(refused)) {
		name := refused[id].name
		if l.ctxWaits[id] == name {
			continue
		}
		l.ctxWaits[id] = name
		slog.Info("progression.waiting", append(eventlog.BeadAttrs(refused[id].b), "status", string(StatusResourceWait), "cause", "context-afk-full", "holders", name, "max_afk", c.caps[name])...)
	}
}

// capRefusal is a bead the cap held back and the context that was full.
type capRefusal struct {
	b    bd.Bead
	name string
}
