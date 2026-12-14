package main

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/dispatch"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRepeatedFinding(t *testing.T) {
	now := time.Now()
	b := bd.Bead{Parent: "cp", ID: "second", Kind: contract.KindCritique, Labels: []string{"finding:blocking", "repeat-of:first"}}
	history := []bd.Bead{
		{Parent: "cp", ID: "first", Kind: contract.KindCritique, Status: "closed", CloseReason: "accepted: fixed", Closed: now, Labels: []string{"finding:blocking"}},
		{Parent: "cp", ID: "review1", Kind: contract.KindReview, Status: "closed", CloseReason: "critiqued: other, first"},
		{Parent: "cp", ID: "review2", Kind: contract.KindReview, Status: "closed", CloseReason: "critiqued: second", Created: now.Add(time.Second)},
	}
	if !repeatedFinding(b, "first", history) {
		t.Fatal("missed verified recurrence")
	}
	for name, mutate := range map[string]func([]bd.Bead){
		"different checkpoint": func(h []bd.Bead) { h[0].Parent = "elsewhere" },
		"abandoned":            func(h []bd.Bead) { h[0].CloseReason = "obsolete: landed" },
		"nit":                  func(h []bd.Bead) { h[0].Labels = nil },
		"same review":          func(h []bd.Bead) { h[1].ID = h[2].ID },
		"test failure":         func(h []bd.Bead) { h[2].Kind = contract.KindLanding },
		"retry":                func(h []bd.Bead) { h[2].CloseReason = "critiqued: second2" },
		"old fix still open":   func(h []bd.Bead) { h[0].Status = "open" },
		"out of order":         func(h []bd.Bead) { h[0].Closed = now.Add(time.Hour) },
	} {
		h := append([]bd.Bead{}, history...)
		mutate(h)
		if repeatedFinding(b, "first", h) {
			t.Error(name)
		}
	}
}

func TestEscalationProfileAtAdmission(t *testing.T) {
	root := profileWorkspace(t, "", "")
	t.Chdir(root)
	if err := exec.Command("git", "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".git", "mugicrew", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	b := bd.Bead{ID: "b", Parent: "cp", Kind: contract.KindCritique, Labels: []string{"kind:critique", "finding:blocking", "repeat-of:a"}}
	bdtest.New(t, b,
		bd.Bead{ID: "cp", Kind: contract.KindCheckpoint},
		bd.Bead{ID: "a", Parent: "cp", Kind: contract.KindCritique, Labels: []string{"kind:critique", "finding:blocking"}, Status: "closed", CloseReason: "accepted: fixed", Closed: now},
		bd.Bead{ID: "r1", Parent: "cp", Kind: contract.KindReview, Status: "closed", CloseReason: "critiqued: a"},
		bd.Bead{ID: "r2", Parent: "cp", Kind: contract.KindReview, Status: "closed", CloseReason: "critiqued: b", Created: now.Add(time.Minute)},
	)
	for enabled, want := range map[string]string{"false": "standard", "true": "senior"} {
		data := `[profiles.standard]
harness="claudecode"
model="sonnet"
[profiles.senior]
harness="claudecode"
model="opus"
[kind_profiles]
critique="standard"
review="senior"
[escalation]
repeat_blocking=` + enabled
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := dispatch.Unrunnable(appCtx{}, b); err != nil || got != want {
			t.Fatalf("enabled=%s got %q want %q: %v", enabled, got, want, err)
		}
	}
}
