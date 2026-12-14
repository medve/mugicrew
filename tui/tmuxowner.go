package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const tmuxOwnerCheckInterval = 30 * time.Second

type tmuxOwner struct {
	pid          int
	socket, pane string
	seen         os.FileInfo
	displaced    bool
	lost         bool
}

func parseTmuxOwner(env, pane string) tmuxOwner {
	pathAndPID, index, ok := lastTmuxField(env)
	if !ok || !tmuxDecimal(index) {
		return tmuxOwner{}
	}
	socket, rawPID, ok := lastTmuxField(pathAndPID)
	pid, err := strconv.ParseUint(rawPID, 10, 31)
	if !ok || err != nil || pid == 0 || !filepath.IsAbs(socket) || !strings.HasPrefix(pane, "%") || !tmuxDecimal(pane[1:]) {
		return tmuxOwner{}
	}
	return tmuxOwner{pid: int(pid), socket: socket, pane: pane}
}

func lastTmuxField(s string) (string, string, bool) {
	i := strings.LastIndexByte(s, ',')
	if i == -1 {
		return s, "", false
	}
	return s[:i], s[i+1:], true
}

func tmuxDecimal(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

type tmuxOwnerChecked struct{ owner tmuxOwner }

func (o tmuxOwner) watch() tea.Cmd {
	if o.pid == 0 {
		return nil
	}
	return timerCmd(tmuxOwnerCheckInterval, func(time.Time) tea.Msg {
		return tmuxOwnerChecked{o.check()}
	})
}

func (o tmuxOwner) check() tmuxOwner {
	// Signal zero only checks whether the process exists. An inaccessible process
	// or socket can still own a pane and its connected clients.
	if o.lost || errors.Is(syscall.Kill(o.pid, 0), syscall.ESRCH) {
		o.lost = true
		return o
	}
	info, err := os.Stat(o.socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 || os.SameFile(o.seen, info) {
		return o
	}
	// Steady-state checks use only the PID and socket metadata. Query tmux when
	// a socket inode is first seen or replaced.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "-S", o.socket, "display-message", "-p", "-t", o.pane, "#{pid} #{pane_id}").Output()
	if err != nil {
		return o
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 || len(fields) > 2 {
		return o
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return o
	}
	o.seen = info
	o.displaced = pid != o.pid
	// A replacement server cannot tell us whether the old server still has
	// attached clients. Only the owning server can confirm a missing pane.
	o.lost = !o.displaced && len(fields) == 1
	return o
}

func (m Model) tmuxPollingPaused(now time.Time) bool {
	return m.tmuxOwner.displaced && now.Sub(m.lastInput) >= time.Minute && m.tmuxIdleSafe()
}

func (m Model) tmuxIdleSafe() bool {
	return len(m.pending) == 0 && len(m.launching) == 0 && !m.loopBusy && !m.loopStarting && !m.loopRestarting && !m.upgrading
}
