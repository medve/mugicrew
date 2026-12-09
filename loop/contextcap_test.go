package loop

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contract"
)

// capFixture seeds two Checkpoints, one per context, and Builds under them; leaves carry
// no context: label (ADR 0166), so the cap reads it off the parent.
func capFixture(t *testing.T, caps map[string]int) map[string]bd.Bead {
	t.Helper()
	beads := map[string]bd.Bead{
		"cp-a": {ID: "cp-a", Kind: contract.KindCheckpoint, Labels: []string{"context:corpus"}},
		"cp-b": {ID: "cp-b", Kind: contract.KindCheckpoint, Labels: []string{"context:web"}},
		"cp-n": {ID: "cp-n", Kind: contract.KindCheckpoint},
	}
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("a%d", i)
		beads[id] = bd.Bead{ID: id, Kind: contract.KindBuild, Status: "open", Parent: "cp-a"}
	}
	beads["b1"] = bd.Bead{ID: "b1", Kind: contract.KindBuild, Status: "open", Parent: "cp-b"}
	beads["n1"] = bd.Bead{ID: "n1", Kind: contract.KindBuild, Status: "open", Parent: "cp-n"}
	oCaps, oShow := contextCaps, showBead
	t.Cleanup(func() { contextCaps, showBead = oCaps, oShow })
	contextCaps = func(string) map[string]int { return caps }
	showBead = func(id string) (bd.Bead, error) {
		if b, ok := beads[id]; ok {
			return b, nil
		}
		return bd.Bead{}, fmt.Errorf("no bead %s", id)
	}
	return beads
}

func pickIDs(bs []bd.Bead) string { return strings.Join(bd.IDs(bs), ",") }

// max_afk = 1 admits one effort per context and falls through to the next
// context's candidate without spending the pool slot on the refused ones.
func TestContextCapLimitsPicksPerContext(t *testing.T) {
	b := capFixture(t, map[string]int{"corpus": 1})
	cands := []bd.Bead{b["a1"], b["a2"], b["b1"], b["a3"], b["n1"]}
	cc := newContextCap(nil)
	if got := pickIDs(selectDispatchCapped(cands, 5, 0, nil, cc)); got != "a1,b1,n1" {
		t.Fatalf("picked %q, want a1,b1,n1 (one corpus effort; other contexts uncapped)", got)
	}
	if len(cc.refused) != 2 || cc.refused["a2"].name != "corpus" || cc.refused["a3"].name != "corpus" {
		t.Errorf("refused = %+v, want a2 and a3 on corpus", cc.refused)
	}
}

// An effort already running in the context holds the cap: nothing more of it starts
// until that effort ends, and the pool accounting is unchanged for other contexts.
func TestContextCapCountsRunningEfforts(t *testing.T) {
	b := capFixture(t, map[string]int{"corpus": 2})
	cc := newContextCap([]bd.Bead{b["a1"], b["b1"]})
	if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a2"], b["a3"], b["b1"]}, 5, 2, nil, cc)); got != "a2,b1" {
		t.Fatalf("picked %q, want a2,b1: corpus has 1 running + cap 2", got)
	}
	// the pool still binds first
	cc = newContextCap(nil)
	if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a1"], b["b1"]}, 1, 0, nil, cc)); got != "a1" {
		t.Fatalf("picked %q, want a1 (pool of 1)", got)
	}
}

// With no max_afk the dispatch is exactly selectDispatch and no bead is read.
func TestContextCapAbsentReadsNothing(t *testing.T) {
	b := capFixture(t, nil)
	showBead = func(string) (bd.Bead, error) {
		t.Fatal("no cap configured: no bead may be read")
		return bd.Bead{}, nil
	}
	if cc := newContextCap([]bd.Bead{b["a1"]}); cc != nil {
		t.Fatalf("newContextCap = %+v, want nil", cc)
	}
	if got := pickIDs(selectDispatchCapped([]bd.Bead{b["a1"], b["a2"]}, 5, 0, nil, nil)); got != "a1,a2" {
		t.Fatalf("picked %q, want a1,a2", got)
	}
}

// An unreadable ancestor places the bead in no context: it is never held by a cap.
func TestContextCapUnreadableParentIsUncapped(t *testing.T) {
	b := capFixture(t, map[string]int{"corpus": 1})
	orphan := bd.Bead{ID: "o1", Kind: contract.KindBuild, Parent: "gone"}
	cc := newContextCap(nil)
	if got := pickIDs(selectDispatchCapped([]bd.Bead{orphan, b["a1"], b["a2"], orphan}, 9, 0, nil, cc)); !strings.HasPrefix(got, "o1,a1") || strings.Contains(got, "a2") {
		t.Fatalf("picked %q, want o1,a1,o1 without a2", got)
	}
}

// The wait is one progression.waiting naming the full context, logged once per change.
func TestContextCapWaitEventOncePerChange(t *testing.T) {
	b := capFixture(t, map[string]int{"corpus": 1})
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	l := &Loop{}
	for range 3 {
		cc := newContextCap(nil)
		selectDispatchCapped([]bd.Bead{b["a1"], b["a2"]}, 5, 0, nil, cc)
		l.noteContextWaits(cc)
	}
	out := buf.String()
	if n := strings.Count(out, "progression.waiting"); n != 1 {
		t.Fatalf("%d waiting events, want 1:\n%s", n, out)
	}
	for _, want := range []string{"bead=a2", "cause=context-afk-full", "holders=corpus", "status=provider-or-resource-wait"} {
		if !strings.Contains(out, want) {
			t.Errorf("event lacks %q:\n%s", want, out)
		}
	}
	l.noteContextWaits(nil) // the bead is free again: the next hold logs afresh
	cc := newContextCap(nil)
	selectDispatchCapped([]bd.Bead{b["a1"], b["a2"]}, 5, 0, nil, cc)
	l.noteContextWaits(cc)
	if n := strings.Count(buf.String(), "progression.waiting"); n != 2 {
		t.Fatalf("%d events after the wait cleared and returned, want 2", n)
	}
}

// max_afk reads from both layers' [context.*] table; a bad value leaves that context uncapped.
func TestContextCapsConfig(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "[context.a]\npath = \"a\"\nmax_afk = 2\n[context.b]\npath = \"b\"\nmax_afk = 0\n[context.c]\npath = \"c\"\nmax_afk = \"x\"\n[context.d]\npath = \"d\"\n")
	got := cfglayer.ContextCaps(root)
	if len(got) != 1 || got["a"] != 2 {
		t.Fatalf("ContextCaps = %v, want only a=2", got)
	}
	if cs := cfglayer.Contexts(root); len(cs) != 4 {
		t.Errorf("max_afk must not disturb the context declarations: %v", cs)
	}
}
