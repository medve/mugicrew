package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestTmuxOwnerEnvironment(t *testing.T) {
	o := parseTmuxOwner("/tmp/work,tree/tmux.sock,123,0", "%5")
	if o.pid != 123 || o.pane != "%5" || o.socket != "/tmp/work,tree/tmux.sock" {
		t.Fatalf("owner = %+v", o)
	}
	for _, env := range []string{"", "/tmp/tmux.sock,-1,0", "/tmp/tmux.sock,4294967297,0", "/tmp/tmux.sock,123,wrong", "tmux.sock,123,0"} {
		if got := parseTmuxOwner(env, "%5"); got.pid != 0 || got.watch() != nil {
			t.Fatalf("watched malformed TMUX %q", env)
		}
	}
	if got := parseTmuxOwner("/tmp/tmux.sock,123,0", ""); got.pid != 0 {
		t.Fatal("watched without a pane ID")
	}
}

func TestTmuxOwnerSocketReplacement(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	dir, err := os.MkdirTemp("/tmp", "mugi-owner-") // keep both Unix socket paths short on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket, old := filepath.Join(dir, "tmux.sock"), filepath.Join(dir, "old.sock")
	start := func() string {
		t.Helper()
		out, err := exec.Command("tmux", "-f", "/dev/null", "-S", socket, "new-session", "-d", "-P", "-F", "#{pid} #{pane_id}").CombinedOutput()
		if err != nil {
			t.Fatalf("new-session: %v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	oldLocation := socket
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", oldLocation, "kill-server").Run() })
	pid, pane, _ := strings.Cut(start(), " ")
	o := parseTmuxOwner(socket+","+pid+",0", pane).check()
	if o.seen == nil || o.lost || o.displaced {
		t.Fatalf("a detached pane must retain its owner: %+v", o)
	}
	missingPane := parseTmuxOwner(socket+","+pid+",0", "%999999").check()
	if !missingPane.lost {
		t.Fatal("the original server confirmed that the pane is gone")
	}
	if err := os.Rename(socket, old); err != nil {
		t.Fatal(err)
	}
	oldLocation = old
	if got := o.check(); got.lost || got.displaced {
		t.Fatalf("a missing socket path cannot establish that a live server lost its pane: %+v", got)
	}
	start()
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", socket, "kill-server").Run() })
	if got := o.check(); got.lost || !got.displaced {
		t.Fatalf("replacement socket must be detected while the original server stays live: %+v", got)
	}
}

func TestTmuxOwnerLostWaitsForInFlightWritesAndLaunches(t *testing.T) {
	m := New(nil, nil)
	owner := tmuxOwner{pid: os.Getpid(), lost: true}
	checked := tmuxOwnerChecked{owner}
	for _, active := range []func(*Model){
		func(m *Model) { m.pending = map[string]string{"bead": "hold"} },
		func(m *Model) { m.launching = map[string]bool{"bead": true} },
		func(m *Model) { m.loopBusy = true },
		func(m *Model) { m.upgrading = true },
	} {
		busy := m
		active(&busy)
		if _, cmd := busy.Update(checked); cmd != nil {
			if _, quit := cmd().(tea.QuitMsg); quit {
				t.Fatal("quit while an operation was still in flight")
			}
		}
	}
	_, cmd := m.Update(checked)
	if cmd == nil {
		t.Fatal("lost owner did not schedule quit")
	}
	if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Fatal("lost owner did not quit")
	}
}

func TestTmuxOwnerDisplacedPollingResumesOnInput(t *testing.T) {
	m := New(nil, nil)
	m.lastInput = time.Now().Add(-2 * time.Minute)
	m.loading = false
	m.tmuxOwner = tmuxOwner{pid: os.Getpid(), displaced: true}
	next, _ := m.Update(tickMsg{})
	if next.(Model).loading {
		t.Fatal("idle dashboard started a load with a displaced socket")
	}
	next, _ = next.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	next, _ = next.Update(tickMsg{})
	if !next.(Model).loading {
		t.Fatal("dashboard did not resume polling after terminal activity")
	}
}
