package session

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"jayulabs.org/mugicrew/codex"
)

const codexAutoExitOption = "@codex_auto_exit"

// An unresponsive tmux server must not block settlement or the policy tick.
func codexPaneOutput(sock string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-S", sock}, args...)...)
	cmd.Env = withoutLauncherOnly(noTMUX(os.Environ()))
	return cmd.Output()
}

// CodexAutoExit checks a policy-started Codex pane and submits its native exit
// command if the pane still shows a completed, idle turn. permit rechecks graph
// holds after collecting the completion evidence and before sending input.
func CodexAutoExit(bead string, activity time.Time, permit func() bool) bool {
	sock, err := serverSocket()
	if err != nil {
		return false
	}
	return codexAutoExit(sock, exact(tmuxName(bead))+":", activity.Unix(), permit)
}

func codexAutoExit(sock, target string, activity int64, permit func() bool) bool {
	idle, ok := readCodexExitPane(sock, target, 1)
	if !ok || idle.activity != strconv.FormatInt(activity, 10) || !codex.IdleCompletion(idle.screen) ||
		!idle.send(sock, 1, permit, fmt.Sprintf("set-option -p -t %s %s 2 ; send-keys -l -t %s '/exit '", idle.id, codexAutoExitOption, idle.id)) {
		return false
	}
	// The trailing space leaves Codex's slash picker closed. Let the
	// composer render the bare command before sending a separate Enter,
	// which Codex can otherwise consume as part of a paste burst.
	for range 5 {
		time.Sleep(100 * time.Millisecond)
		draft, ok := readCodexExitPane(sock, idle.id, 2)
		if !ok || draft.pid != idle.pid {
			return false
		}
		if !codex.ExitDraft(idle.screen, draft.screen) {
			// A partial redraw can change window_activity before the command is visible.
			continue
		}
		enter := "send-keys -t " + draft.id + " Enter"
		if !draft.send(sock, 2, permit, enter) {
			return false
		}
		// Give the first Enter time to take effect. Retry only the key, once,
		// if the exact draft is still shown in the same detached pane.
		time.Sleep(500 * time.Millisecond)
		draft.send(sock, 2, permit, enter)
		return true
	}
	return false
}

type codexExitPane struct {
	id, pid, x, y, activity, screen string
}

func codexExitGuard(marker int) string {
	// A resume retains pane-local options but sets @resumed. Require the
	// original detached, single-pane session with no other close in flight.
	const detached = `#{session_attached}/#{pane_dead}/#{pane_in_mode}/#{window_panes}`
	const sessionState = `#{@closing}/#{@resumed}/#{@waiting}/#{@autofinish}`
	return fmt.Sprintf(`#{&&:#{==:#{%s},%d},#{==:%s/%s,0/0/0/1////}}`, codexAutoExitOption, marker, detached, sessionState)
}

func readCodexExitPane(sock, target string, marker int) (codexExitPane, bool) {
	meta := codexExitGuard(marker) + ` #{pane_id} #{pane_pid} #{cursor_x} #{cursor_y} #{window_activity}`
	out, err := codexPaneOutput(sock, "display-message", "-p", "-t", target, meta,
		";", "capture-pane", "-e", "-J", "-p", "-t", target)
	if err != nil {
		return codexExitPane{}, false
	}
	header, screen, _ := strings.Cut(string(out), "\n")
	parts := strings.Fields(header)
	if len(parts) != 6 || parts[0] != "1" || !strings.HasPrefix(parts[1], "%") || !decimal(parts[1][1:]) {
		return codexExitPane{}, false
	}
	for _, value := range parts[2:] {
		if !decimal(value) {
			return codexExitPane{}, false
		}
	}
	return codexExitPane{parts[1], parts[2], parts[3], parts[4], parts[5], screen}, true
}

func (p codexExitPane) send(sock string, marker int, permit func() bool, keys string) bool {
	if !permit() {
		return false
	}
	if current, ok := readCodexExitPane(sock, p.id, marker); !ok || current != p {
		return false
	}
	const paneState = `#{pane_pid}/#{cursor_x}/#{cursor_y}/#{window_activity}`
	guard := fmt.Sprintf(`#{&&:%s,#{==:%s,%s/%s/%s/%s}}`, codexExitGuard(marker), paneState, p.pid, p.x, p.y, p.activity)
	out, err := codexPaneOutput(sock, "if-shell", "-F", "-t", p.id, guard, keys+" ; display-message -p codex-auto-exit")
	return err == nil && strings.TrimSpace(string(out)) == "codex-auto-exit"
}

func decimal(value string) bool {
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}
