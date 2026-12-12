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
	// Compare the last output with the tick's aged value. Require the original
	// pane, a detached session and its ordinary view, with no other close in
	// flight. A resume retains pane-local options but sets @resumed.
	const detached = `#{session_attached}/#{pane_dead}/#{pane_in_mode}/#{window_panes}`
	const sessionState = `#{@closing}/#{@resumed}/#{@waiting}/#{@autofinish}`
	guard := fmt.Sprintf(`#{&&:#{==:#{%s},1},#{&&:#{==:#{window_activity},%d},#{==:%s/%s,0/0/0/1////}}}`,
		codexAutoExitOption, activity, detached, sessionState)
	meta := guard + ` #{pane_id} #{cursor_x} #{cursor_y}`
	out, err := codexPaneOutput(sock, "display-message", "-p", "-t", target, meta,
		";", "capture-pane", "-e", "-J", "-p", "-t", target)
	if err != nil {
		return false
	}
	header, screen, _ := strings.Cut(string(out), "\n")
	parts := strings.Fields(header)
	if len(parts) != 4 || parts[0] != "1" || !codex.IdleCompletion(screen) || !permit() {
		return false
	}
	pane, x, y := parts[1], parts[2], parts[3]
	if !strings.HasPrefix(pane, "%") || !decimal(pane[1:]) || !decimal(x) || !decimal(y) {
		return false
	}
	// Recheck the pane state and cursor in tmux's command queue. Clearing the
	// marker makes this a single attempt even if Codex remains open. Normal
	// /exit settlement owns Draft publication and runs only on success.
	guard = fmt.Sprintf(`#{&&:%s,#{==:#{cursor_x}/#{cursor_y},%s/%s}}`, guard, x, y)
	action := fmt.Sprintf("set-option -p -u -t %s %s ; send-keys -t %s /exit Enter ; display-message -p codex-auto-exit", pane, codexAutoExitOption, pane)
	out, err = codexPaneOutput(sock, "if-shell", "-F", "-t", pane, guard, action)
	return err == nil && strings.TrimSpace(string(out)) == "codex-auto-exit"
}

func decimal(value string) bool {
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}
