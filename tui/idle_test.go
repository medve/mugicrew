package tui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestIdleDashboardPoll(t *testing.T) {
	m := New(nil, nil)
	m.loaded, m.loading = true, false
	m.lastInput = time.Now().Add(-2 * time.Minute)
	m.lastPoll = time.Now()
	next, cmd, handled := m.fold(tickMsg{})
	if !handled || cmd == nil || next.(Model).loading {
		t.Fatal("idle tick should rearm without a snapshot")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatal("idle tick must retain both log tail and timer")
	}
	loading := m
	loading.loading = true
	loading.lastPoll = time.Now().Add(-slowInterval)
	next, _, _ = loading.fold(tickMsg{})
	if next.(Model).lastPoll != loading.lastPoll {
		t.Fatal("in-flight read deferred next poll")
	}
	for _, change := range []func(*Model){
		func(v *Model) { v.lastPoll = time.Now().Add(-slowInterval) },
		func(v *Model) { v.loopBusy = true },
		func(v *Model) { v.slowWant = true },
		func(v *Model) { *v, _ = send(t, *v, tea.KeyMsg{Type: tea.KeyDown}) },
	} {
		v := m
		change(&v)
		next, _, _ := v.fold(tickMsg{})
		if !next.(Model).loading {
			t.Fatal("expected snapshot")
		}
	}
}
