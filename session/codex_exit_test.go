package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCodexAutoExitRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	root := t.TempDir()
	sock := filepath.Join(root, "s.sock")
	input := filepath.Join(root, "input")
	const target = "=test:"
	const fakeCodex = `stty -icanon -echo min 1 time 0
render() {
  printf '\033[2J\033[H'
  printf '%s\n' '• ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━' '  ✅ The work for this session is finished. You may close this chat.' '  /exit or hit Ctrl+C twice to close.' '  ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━' '  Worked for 5m 11s • 18:30'
  printf '› %b\n' "$1"
  printf '%s\n' '  GPT-6.2-Sol medium · /tmp/test' '  ← for agents · ? for shortcuts'
}
render '\033[2mAsk Codex to do anything\033[0m'
command=$(dd bs=1 count=6 2>/dev/null)
printf '%s\n' "$command" >> "$1"
if [ "$2" = "unchanged" ]; then render "/ex"; sleep 0.2; fi
render "$command"
while IFS= read -r line; do
  printf 'Enter %s\n' "$line" >> "$1"
  if [ "$2" = 'changed' ]; then render '/different'; fi
done`
	cmd := func(args ...string) string {
		t.Helper()
		out, err := tmuxCmd(sock, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	t.Cleanup(func() { _ = tmuxCmd(sock, "kill-server").Run() })
	startingActivity := func(target string) int64 {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if strings.Contains(cmd("capture-pane", "-p", "-t", target), "? for shortcuts") {
				break
			}
			if time.Now().After(end) {
				t.Fatal("fake Codex never displayed its completed turn")
			}
		}
		activity, err := strconv.ParseInt(strings.TrimSpace(cmd("display-message", "-p", "-t", target, "#{window_activity}")), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return activity
	}
	checkInput := func(input, want string) {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			got, err := os.ReadFile(input)
			if err == nil && string(got) == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("input = %q (%v), want %q", got, err, want)
			}
		}
	}
	cmd("-f", "/dev/null", "new-session", "-d", "-s", "test", "sh", "-c", fakeCodex, "sh", input, "unchanged")
	activity := startingActivity(target)
	permit := func() bool { return true }
	if codexAutoExit(sock, target, activity, permit) {
		t.Fatal("exited a manually launched pane")
	}
	cmd("set-option", "-p", "-t", target, codexAutoExitOption, "1")
	cmd("set-option", "-t", target, "@resumed", "1")
	if codexAutoExit(sock, target, activity, permit) {
		t.Fatal("exited a resumed pane")
	}
	cmd("set-option", "-u", "-t", target, "@resumed")
	if codexAutoExit(sock, target, activity-1, permit) {
		t.Fatal("exited despite changed window activity")
	}
	if codexAutoExit(sock, target, activity, func() bool { return false }) {
		t.Fatal("exited after a graph hold")
	}
	if codexAutoExit(sock, target, activity, func() bool {
		cmd("set-option", "-t", target, "@waiting", "ask")
		return true
	}) {
		t.Fatal("exited after a prompt raced the pane read")
	}
	cmd("set-option", "-u", "-t", target, "@waiting")
	if !codexAutoExit(sock, target, activity, permit) {
		t.Fatalf("completed detached pane did not auto-exit:\n%q", cmd("capture-pane", "-e", "-J", "-p", "-t", target))
	}
	if codexAutoExit(sock, target, activity, permit) {
		t.Fatal("retried the exit after its first delivery")
	}
	checkInput(input, "/exit \nEnter \nEnter \n")

	const changedTarget = "=changed:"
	changedInput := filepath.Join(root, "changed")
	cmd("new-session", "-d", "-s", "changed", "sh", "-c", fakeCodex, "sh", changedInput, "changed")
	activity = startingActivity(changedTarget)
	cmd("set-option", "-p", "-t", changedTarget, codexAutoExitOption, "1")
	if !codexAutoExit(sock, changedTarget, activity, permit) {
		t.Fatal("did not submit /exit before the composer changed")
	}
	checkInput(changedInput, "/exit \nEnter \n")
}
