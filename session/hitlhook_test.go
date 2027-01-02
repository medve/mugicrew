package session

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
)

// The edge rules (ADR 0099 §4 as amended by ADR 0447 §1, Spec D1): the hook event and the current
// bit give the new bit; bad JSON and unknown events leave it as it is.
func TestWaitEdge(t *testing.T) {
	for _, tc := range []struct {
		event     string
		cur, want Waiting
	}{
		{`{"hook_event_name":"Stop"}`, NotWaiting, WaitTurn},
		{`{"hook_event_name":"Stop","background_tasks":[{"id":"b1"}]}`, NotWaiting, NotWaiting},
		{`{"hook_event_name":"Stop","background_tasks":[{"id":"b1"}]}`, WaitTurn, NotWaiting},
		{`{"hook_event_name":"Stop","session_crons":[{"id":"c1"}]}`, NotWaiting, NotWaiting},
		{`{"hook_event_name":"Stop","session_crons":[{"id":"c1"}]}`, WaitAsk, NotWaiting}, // a stale ask is cleared
		{`{"hook_event_name":"Stop","background_tasks":[],"session_crons":[]}`, NotWaiting, WaitTurn},
		{`{"hook_event_name":"StopFailure","background_tasks":[{"id":"b1"}]}`, NotWaiting, WaitTurn},
		{`{"hook_event_name":"StopFailure"}`, WaitAsk, WaitTurn},
		{`{"hook_event_name":"PermissionRequest"}`, NotWaiting, WaitAsk},
		{`{"hook_event_name":"PermissionRequest","agent_id":"sub-1"}`, WaitTurn, WaitAsk},
		{`{"hook_event_name":"Notification","notification_type":"elicitation_dialog"}`, NotWaiting, WaitAsk},
		{`{"hook_event_name":"Notification","notification_type":"elicitation_url_dialog"}`, NotWaiting, WaitAsk},
		{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, WaitTurn, WaitTurn},
		{`{"hook_event_name":"Notification","notification_type":"permission_prompt"}`, NotWaiting, NotWaiting},
		{`{"hook_event_name":"UserPromptSubmit"}`, WaitTurn, NotWaiting},
		{`{"hook_event_name":"UserPromptSubmit"}`, WaitAsk, NotWaiting},
		{`{"hook_event_name":"PostToolUse"}`, WaitAsk, NotWaiting},
		{`{"hook_event_name":"PostToolUseFailure"}`, WaitAsk, NotWaiting},
		{`{"hook_event_name":"PostToolUse"}`, WaitTurn, WaitTurn},
		{`{"hook_event_name":"PostToolUseFailure"}`, WaitTurn, WaitTurn},
		{`{"hook_event_name":"SubagentStop"}`, WaitTurn, WaitTurn},
		{`{"hook_event_name":"SubagentStop"}`, NotWaiting, NotWaiting},
		{`{"hook_event_name":"PreToolUse"}`, WaitAsk, WaitAsk},
		{`not json`, WaitTurn, WaitTurn},
	} {
		if got := waitEdge([]byte(tc.event), tc.cur, func() time.Duration { return 5 * time.Minute }); got != tc.want {
			t.Errorf("waitEdge(%s, %q) = %q, want %q", tc.event, tc.cur, got, tc.want)
		}
	}
}

// With background_grace at zero (off) a Stop with pending work sets turn again
// (ADR 0099 §4 restored), and the setting is read only on a Stop with pending work.
func TestWaitEdgeGraceOffAndRead(t *testing.T) {
	off := func() time.Duration { return 0 }
	for _, ev := range []string{
		`{"hook_event_name":"Stop","background_tasks":[{"id":"b1"}]}`,
		`{"hook_event_name":"Stop","session_crons":[{"id":"c1"}]}`,
	} {
		if got := waitEdge([]byte(ev), NotWaiting, off); got != WaitTurn {
			t.Errorf("waitEdge(%s, off) = %q, want turn", ev, got)
		}
	}
	never := func() time.Duration { t.Error("setting read"); return time.Minute }
	for _, ev := range []string{
		`{"hook_event_name":"Stop"}`, `{"hook_event_name":"StopFailure","background_tasks":[{"id":"b1"}]}`,
		`{"hook_event_name":"UserPromptSubmit"}`, `{"hook_event_name":"PermissionRequest"}`, `not json`,
	} {
		waitEdge([]byte(ev), WaitTurn, never)
	}
}

// The @grace edges (ADR 0447 §2): a Stop with pending work records now plus the
// setting, read only then; a zero setting, a clean Stop, a StopFailure and a
// reply unset; an ask, a tool run, anything else and bad JSON keep.
func TestGraceEdge(t *testing.T) {
	const keep, unset = -1, 0
	const g = 5 * time.Minute
	for _, tc := range []struct {
		name, event string
		setting     time.Duration
		want        time.Duration
		read        bool
	}{
		{"pending task", `{"hook_event_name":"Stop","background_tasks":[{"id":"b1"}]}`, g, g, true},
		{"pending cron", `{"hook_event_name":"Stop","session_crons":[{"id":"c1"}]}`, g, g, true},
		{"pending, period zero", `{"hook_event_name":"Stop","background_tasks":[{"id":"b1"}]}`, 0, unset, true},
		{"nothing pending", `{"hook_event_name":"Stop","background_tasks":[],"session_crons":[]}`, g, unset, false},
		{"bare Stop", `{"hook_event_name":"Stop"}`, g, unset, false},
		{"StopFailure", `{"hook_event_name":"StopFailure","background_tasks":[{"id":"b1"}]}`, g, unset, false},
		{"reply", `{"hook_event_name":"UserPromptSubmit"}`, g, unset, false},
		{"permission", `{"hook_event_name":"PermissionRequest"}`, g, keep, false},
		{"elicitation", `{"hook_event_name":"Notification","notification_type":"elicitation_dialog"}`, g, keep, false},
		{"elicitation url", `{"hook_event_name":"Notification","notification_type":"elicitation_url_dialog"}`, g, keep, false},
		{"tool run", `{"hook_event_name":"PostToolUse"}`, g, keep, false},
		{"tool run failure", `{"hook_event_name":"PostToolUseFailure"}`, g, keep, false},
		{"subagent stop", `{"hook_event_name":"SubagentStop"}`, g, keep, false},
		{"bad JSON", `not json`, g, keep, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := false
			got := time.Duration(keep)
			d, ok := graceEdge([]byte(tc.event), func() time.Duration { read = true; return tc.setting })
			if ok {
				got = d
			}
			if got != tc.want || read != tc.read {
				t.Errorf("graceEdge = %v (change %v, read %v), want %v (read %v)", d, ok, read, tc.want, tc.read)
			}
		})
	}
}

// The Auto-exit edges (Spec D2, ADR 0111): a Stop showing the closing
// phrase with no background work arms for the setting read from the event's cwd;
// every other hooked edge disarms; bad JSON and unhooked events keep.
func TestAutoExitEdge(t *testing.T) {
	const line = `"last_assistant_message":"done.\n━━━\n✅ **The work for this session is finished.** You may close this chat.\n━━━"`
	const (
		keep   = -1
		disarm = 0
	)
	for _, tc := range []struct {
		name, event string
		setting     time.Duration
		want        time.Duration
	}{
		{"closing-line Stop arms", `{"hook_event_name":"Stop","cwd":"/wt",` + line + `}`, 90 * time.Second, 90 * time.Second},
		{"empty arrays still arm", `{"hook_event_name":"Stop","cwd":"/wt","background_tasks":[],"session_crons":[],` + line + `}`, time.Minute, time.Minute},
		{"background task pending", `{"hook_event_name":"Stop","cwd":"/wt","background_tasks":[{"id":"b1"}],` + line + `}`, time.Minute, disarm},
		{"session cron pending", `{"hook_event_name":"Stop","cwd":"/wt","session_crons":[{"id":"c1"}],` + line + `}`, time.Minute, disarm},
		{"off never arms", `{"hook_event_name":"Stop","cwd":"/wt",` + line + `}`, 0, disarm},
		{"Stop without the line", `{"hook_event_name":"Stop","cwd":"/wt","last_assistant_message":"Want me to go on?"}`, time.Minute, disarm},
		{"StopFailure with the line", `{"hook_event_name":"StopFailure","cwd":"/wt",` + line + `}`, time.Minute, disarm},
		{"reply", `{"hook_event_name":"UserPromptSubmit"}`, time.Minute, disarm},
		{"permission", `{"hook_event_name":"PermissionRequest"}`, time.Minute, disarm},
		{"elicitation", `{"hook_event_name":"Notification","notification_type":"elicitation_dialog"}`, time.Minute, disarm},
		{"elicitation url", `{"hook_event_name":"Notification","notification_type":"elicitation_url_dialog"}`, time.Minute, disarm},
		{"tool run", `{"hook_event_name":"PostToolUse"}`, time.Minute, disarm},
		{"tool run failure", `{"hook_event_name":"PostToolUseFailure"}`, time.Minute, disarm},
		{"idle notification keeps", `{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, time.Minute, keep},
		{"bad JSON keeps", `not json`, time.Minute, keep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := time.Duration(keep)
			d, ok := autoExitEdge([]byte(tc.event), func() time.Duration { return tc.setting })
			if ok {
				got = d
			}
			if got != tc.want {
				t.Errorf("autoExitEdge = %v (change %v), want %v", d, ok, tc.want)
			}
		})
	}
}

// hitl-run exports the pane's address (socket, pane id) to the agent when it runs
// in a tmux pane, and nothing when TMUX or TMUX_PANE is absent (Spec D3).
func TestHitlRunExportsPane(t *testing.T) {
	origRun := runAgent
	defer func() { runAgent = origRun }()
	stubDrafts(t, nil, "g")
	for _, tc := range []struct {
		name, tmux, pane, want string
	}{
		{"in a pane", "/r/.git/mugicrew/tmux.sock,4242,0", "%7", "/r/.git/mugicrew/tmux.sock,%7"},
		{"no TMUX", "", "%7", ""},
		{"no TMUX_PANE", "/s,1,0", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eventlogtest.Capture(t)
			for k, v := range map[string]string{"TMUX": tc.tmux, "TMUX_PANE": tc.pane, paneVar: "/stale,%1"} {
				t.Setenv(k, v)
				if v == "" {
					os.Unsetenv(k)
				}
			}
			got, seen := "", false
			runAgent = func([]string, <-chan struct{}) error {
				got, seen = os.LookupEnv(paneVar)
				return exec.Command("false").Run()
			}
			HitlRun([]string{"--bead=g", argvArg(t, "claude")}, meter(t))
			if got != tc.want || seen != (tc.want != "") {
				t.Errorf("agent %s = %q (set %v), want %q", paneVar, got, seen, tc.want)
			}
		})
	}
}

// hitl-hook against real tmux on a throwaway -f /dev/null server: each event sets
// or clears @waiting on the pane's session, and Sessions() reads it back.
func TestHitlHookRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-w", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-w:", "@bead", "mc-w").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	t.Setenv(paneVar, sock+","+strings.TrimSpace(string(pane)))
	for _, step := range []struct {
		event string
		want  Waiting
	}{
		{"Stop", WaitTurn},
		{"PostToolUse", WaitTurn},
		{"UserPromptSubmit", NotWaiting},
		{"PermissionRequest", WaitAsk},
		{"PostToolUseFailure", NotWaiting},
	} {
		HitlHook(strings.NewReader(`{"hook_event_name":"`+step.event+`"}`), noAutoExit, noGrace)
		s, err := Sessions()
		if err != nil {
			t.Fatal(err)
		}
		if got := s["mc-w"].Waiting; got != step.want {
			t.Fatalf("after %s: waiting = %q, want %q", step.event, got, step.want)
		}
	}
}

// noAutoExit is an auto_exit setting that is never read.
func noAutoExit(string) time.Duration { panic("setting read") }

// noGrace is a background_grace setting that is never read.
func noGrace(string) time.Duration { panic("setting read") }

// hitl-hook against real tmux: a Stop with pending work leaves @waiting unset and
// records @grace from the setting read for the pane's socket; a reply unsets @grace;
// a StopFailure sets turn and unsets it; an ask keeps it.
func TestHitlHookGraceRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-g", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-g:", "@bead", "mc-g").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	t.Setenv(paneVar, sock+","+strings.TrimSpace(string(pane)))
	opt := func(name string) string {
		out, err := tmuxCmd(sock, "show-options", "-v", "-t", "=mc-g:", name).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	var readSock string
	grace := func(s string) time.Duration { readSock = s; return time.Hour }
	hook := func(ev string) { HitlHook(strings.NewReader(ev), noAutoExit, grace) }

	before := time.Now()
	hook(`{"hook_event_name":"Stop","background_tasks":[{"id":"b1"}]}`)
	if readSock != sock {
		t.Errorf("setting read for socket %q, want the pane's %q", readSock, sock)
	}
	s, err := Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if got := s["mc-g"].Waiting; got != NotWaiting {
		t.Errorf("waiting after a Stop with pending work = %q, want unset", got)
	}
	n, _ := strconv.ParseInt(opt("@grace"), 10, 64)
	if dl := time.Unix(n, 0); dl.Before(before.Add(time.Hour).Truncate(time.Second)) || dl.After(time.Now().Add(time.Hour)) {
		t.Fatalf("@grace = %q, want about now+1h", opt("@grace"))
	}
	hook(`{"hook_event_name":"PermissionRequest"}`)
	hook(`{"hook_event_name":"PostToolUse"}`)
	if opt("@grace") == "" {
		t.Error("@grace dropped by an ask or a tool run, want kept")
	}
	hook(`{"hook_event_name":"UserPromptSubmit"}`)
	if got := opt("@grace"); got != "" {
		t.Errorf("@grace after a reply = %q, want unset", got)
	}
	hook(`{"hook_event_name":"Stop","session_crons":[{"id":"c1"}]}`)
	hook(`{"hook_event_name":"StopFailure","background_tasks":[{"id":"b1"}]}`)
	if got := opt("@grace"); got != "" {
		t.Errorf("@grace after a StopFailure = %q, want unset", got)
	}
	if s, _ := Sessions(); s["mc-g"].Waiting != WaitTurn {
		t.Errorf("waiting after a StopFailure = %q, want turn", s["mc-g"].Waiting)
	}
}

// hitl-hook against real tmux: a closing-line Stop writes a deadline of now plus
// the setting to @autofinish, a reply unsets it, and Sessions() reads both.
// The setting is stubbed (time.Hour): this proves the socket reaches it, not that the
// armed @autofinish equals a real Workspace value (main's autoExitAt tests cover that).
func TestHitlHookAutoExitRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-x", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-x:", "@bead", "mc-x").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	t.Setenv(paneVar, sock+","+strings.TrimSpace(string(pane)))
	deadline := func() time.Time {
		s, err := Sessions()
		if err != nil {
			t.Fatal(err)
		}
		return s["mc-x"].AutoExit
	}
	before := time.Now()
	var readSock string
	HitlHook(strings.NewReader(`{"hook_event_name":"Stop","cwd":"/nonexistent","last_assistant_message":"**The work for this session is finished.**"}`),
		func(s string) time.Duration { readSock = s; return time.Hour }, noGrace)
	if readSock != sock {
		t.Errorf("setting read for socket %q, want the pane's %q", readSock, sock)
	}
	if got := deadline(); got.Before(before.Add(time.Hour).Truncate(time.Second)) || got.After(time.Now().Add(time.Hour)) {
		t.Fatalf("armed deadline = %v, want about now+1h", got)
	}
	HitlHook(strings.NewReader(`{"hook_event_name":"UserPromptSubmit"}`), noAutoExit, noGrace)
	if got := deadline(); !got.IsZero() {
		t.Errorf("deadline after a reply = %v, want disarmed", got)
	}
}

// Finish against real tmux (Spec FR 2, FR 8): an armed session's @autofinish moves
// to now and Finish reports armed; an unarmed one is left unset and reports not.
func TestFinishRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	if out, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-x",
		";", "new-session", "-d", "-s", "mc-y").CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, out)
	}
	opt := func(s string) string {
		out, _ := tmuxCmd(sock, "display-message", "-p", "-t", "="+s+":", "#{@autofinish}").Output()
		return strings.TrimSpace(string(out))
	}
	tmuxCmd(sock, "set-option", "-t", "=mc-x:", "@autofinish", "1999999999").Run()
	before := time.Now().Unix()
	if armed, err := Finish(bd.Bead{ID: "mc-x"}); err != nil || !armed {
		t.Fatalf("Finish(armed) = %v, %v; want true, nil", armed, err)
	}
	if n, _ := strconv.ParseInt(opt("mc-x"), 10, 64); n < before || n > time.Now().Unix() {
		t.Errorf("@autofinish = %q, want about now", opt("mc-x"))
	}
	if armed, err := Finish(bd.Bead{ID: "mc-y"}); err != nil || armed {
		t.Errorf("Finish(unarmed) = %v, %v; want false, nil", armed, err)
	}
	if got := opt("mc-y"); got != "" {
		t.Errorf("unarmed @autofinish = %q after Finish, want unset", got)
	}
}

func TestCalledByAgent(t *testing.T) {
	for _, tc := range []struct {
		effort, pane string
		want         bool
	}{{"", "", false}, {"mc-x", "", true}, {"", "/s,%1", true}, {"mc-x", "/s,%1", true}} {
		t.Setenv(eventlog.EffortEnv, tc.effort)
		t.Setenv(paneVar, tc.pane)
		if got := CalledByAgent(); got != tc.want {
			t.Errorf("effort %q pane %q: %v, want %v", tc.effort, tc.pane, got, tc.want)
		}
	}
}

// A Stop or StopFailure is an ended turn: it stamps @turnat and keeps the first
// TurnMsgMax runes of the last assistant message on one line (ADR 0471). Any other
// event, and bad JSON, records nothing.
func TestTurnEdge(t *testing.T) {
	at := time.Unix(1760000000, 5)
	long := strings.Repeat("é", TurnMsgMax+40)
	for _, c := range []struct {
		name, event string
		want        string
		ok          bool
	}{
		{"stop", `{"hook_event_name":"Stop","last_assistant_message":"Which scope?\n\tPick one."}`, "Which scope? Pick one.", true},
		{"stop failure", `{"hook_event_name":"StopFailure"}`, "", true},
		{"long cut to the max in runes", `{"hook_event_name":"Stop","last_assistant_message":"` + long + `"}`, strings.Repeat("é", TurnMsgMax), true},
		{"prompt", `{"hook_event_name":"UserPromptSubmit"}`, "", false},
		{"bad json", `{`, "", false},
	} {
		gotAt, msg, ok := turnEdge([]byte(c.event), at)
		if ok != c.ok || msg != c.want || (ok && gotAt != "1760000000000000005") {
			t.Errorf("%s: turnEdge = (%q, %q, %v), want (1760000000000000005, %q, %v)", c.name, gotAt, msg, ok, c.want, c.ok)
		}
	}
}

// hitl-hook against real tmux (ADR 0471): each Stop records a new @turnat and the
// excerpt of its last message, which Sessions reads back as the turn's identity; a tool
// run records nothing, so the same turn reads the same.
func TestHitlHookRecordsTurnRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-t", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-t:", "@bead", "mc-t").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	t.Setenv(paneVar, sock+","+strings.TrimSpace(string(pane)))
	read := func() Info {
		s, err := Sessions()
		if err != nil {
			t.Fatal(err)
		}
		return s["mc-t"]
	}
	if s := read(); !s.TurnAt.IsZero() {
		t.Fatalf("a fresh session has TurnAt %v, want none", s.TurnAt)
	}
	HitlHook(strings.NewReader(`{"hook_event_name":"Stop","last_assistant_message":"Which scope?\nPick one."}`), noAutoExit, noGrace)
	first := read()
	if first.TurnAt.IsZero() || first.TurnMsg != "Which scope? Pick one." || first.Waiting != WaitTurn {
		t.Fatalf("after the first Stop: %+v, want a stamped turn with the one-line excerpt", first)
	}
	HitlHook(strings.NewReader(`{"hook_event_name":"PostToolUse"}`), noAutoExit, noGrace)
	if got := read(); got.TurnAt != first.TurnAt {
		t.Errorf("a tool run changed TurnAt %v -> %v", first.TurnAt, got.TurnAt)
	}
	time.Sleep(2 * time.Millisecond)
	HitlHook(strings.NewReader(`{"hook_event_name":"Stop","last_assistant_message":"Second turn."}`), noAutoExit, noGrace)
	if got := read(); !got.TurnAt.After(first.TurnAt) || got.TurnMsg != "Second turn." {
		t.Errorf("after the second Stop: %+v, want a later turn with its own excerpt", got)
	}
}

// cleanTurnMsg makes a message one safe tmux option value: control and format characters
// gone (a NUL would make exec refuse the whole hook call), whitespace folded, the cut at
// TurnMsgMax runes, trailing semicolons and backslashes trimmed.
func TestCleanTurnMsg(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"plain", "hello", "hello"},
		{"semicolon", "Should I proceed;", "Should I proceed"},
		{"only semicolon", ";", ""},
		{"backslash semicolon", `done\;`, "done"},
		{"semicolons after the cut", strings.Repeat("a", TurnMsgMax-1) + ";;;", strings.Repeat("a", TurnMsgMax-1)},
		{"nul", "a\x00b", "ab"},
		{"escape sequence", "x\x1b[31mred\x1b[0m", "x[31mred[0m"},
		{"bidi override", "a‮b", "ab"},
		{"unicode spaces", "a b c\u0085d\te\nf", "a b c d e f"},
		{"inner semicolon kept", "a; b", "a; b"},
		{"leading dash kept", "-t foo", "-t foo"},
		{"empty", "", ""},
	} {
		if got := cleanTurnMsg(c.in); got != c.want {
			t.Errorf("%s: cleanTurnMsg(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// Messages that broke the hook's tmux call before cleaning (ADR 0471): one ending in a
// semicolon cut the call short and left the old excerpt, and one holding a NUL made exec
// refuse it, so not even the waiting bit was set. On real tmux each Stop now sets the
// waiting bit and the turn's own, cleaned excerpt.
func TestHitlHookHostileMessagesRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-h", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-h:", "@bead", "mc-h").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	t.Setenv(paneVar, sock+","+strings.TrimSpace(string(pane)))
	for _, c := range []struct{ name, msg, want string }{
		{"plain", "hello", "hello"},
		{"trailing semicolon", "Should I proceed;", "Should I proceed"},
		{"only semicolon", ";", ""},
		{"backslash semicolon", `done\;`, "done"},
		{"leading dash", "-t foo", "-t foo"},
		{"nul", "a\x00b", "ab"},
		{"escape sequence", "x\x1b[31mred\x1b[0m", "x[31mred[0m"},
		{"format injection", "#{session_name} #(echo hi)", "#{session_name} #(echo hi)"},
		{"very long", strings.Repeat("x", 5000), strings.Repeat("x", TurnMsgMax)},
	} {
		ev, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "last_assistant_message": c.msg})
		HitlHook(strings.NewReader(string(ev)), noAutoExit, noGrace)
		s, err := Sessions()
		if err != nil {
			t.Fatal(err)
		}
		got := s["mc-h"]
		if got.Waiting != WaitTurn || got.TurnAt.IsZero() || got.TurnMsg != c.want {
			t.Errorf("%s: waiting=%q turnAt zero=%v msg=%q, want a turn ended with msg %q", c.name, got.Waiting, got.TurnAt.IsZero(), got.TurnMsg, c.want)
		}
		HitlHook(strings.NewReader(`{"hook_event_name":"UserPromptSubmit"}`), noAutoExit, noGrace)
	}
}

// Sessions reads the tmux-held clocks a loop restart cannot reset: when the session was
// created and when its window last produced output.
func TestSessionsReadCreatedAndActivityRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	if out, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-c", "sh", "-c", "echo hi; sleep 30",
		";", "set-option", "-t", "=mc-c:", "@bead", "mc-c").CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, out)
	}
	s, err := Sessions()
	if err != nil {
		t.Fatal(err)
	}
	got := s["mc-c"]
	if got.Created.IsZero() || got.Activity.IsZero() || time.Since(got.Created) > time.Minute {
		t.Errorf("Created=%v Activity=%v, want both read from tmux and recent", got.Created, got.Activity)
	}
}

// A UserPromptSubmit stamps the working turn's start; an ended turn or a tool run does not.
func TestTurnStartEdge(t *testing.T) {
	now := time.Unix(0, 1760000000123456789)
	if at, ok := turnStartEdge([]byte(`{"hook_event_name":"UserPromptSubmit"}`), now); !ok || at != "1760000000123456789" {
		t.Errorf("UserPromptSubmit = %q %v, want the nanosecond stamp", at, ok)
	}
	for _, ev := range []string{`{"hook_event_name":"Stop"}`, `{"hook_event_name":"PostToolUse"}`, `not json`, ``} {
		if _, ok := turnStartEdge([]byte(ev), now); ok {
			t.Errorf("%q stamped a turn start", ev)
		}
	}
}

// A permission request and an MCP elicitation both set the ask bit, but are told apart.
func TestAskKindEdge(t *testing.T) {
	for ev, want := range map[string]string{
		`{"hook_event_name":"PermissionRequest"}`:                                         "permission",
		`{"hook_event_name":"Notification","notification_type":"elicitation_dialog"}`:     "elicitation",
		`{"hook_event_name":"Notification","notification_type":"elicitation_url_dialog"}`: "elicitation",
	} {
		if kind, ok := askKindEdge([]byte(ev)); !ok || kind != want {
			t.Errorf("%s = %q %v, want %q", ev, kind, ok, want)
		}
	}
	for _, ev := range []string{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, `{"hook_event_name":"Stop"}`, `x`} {
		if _, ok := askKindEdge([]byte(ev)); ok {
			t.Errorf("%s set an ask kind", ev)
		}
	}
}

// On real tmux, the hook stamps @turnstart on a prompt submit and records what kind of
// ask is up, and Sessions reads both.
func TestHitlHookRecordsTurnStartAndAskKindRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-t", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-t:", "@bead", "mc-t").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	t.Setenv(paneVar, sock+","+strings.TrimSpace(string(pane)))
	read := func() Info {
		s, err := Sessions()
		if err != nil {
			t.Fatal(err)
		}
		return s["mc-t"]
	}
	if s := read(); !s.TurnStart.IsZero() || s.AskKind != "" {
		t.Fatalf("a fresh session = %+v, want no turn start and no ask kind", s)
	}
	HitlHook(strings.NewReader(`{"hook_event_name":"UserPromptSubmit"}`), noAutoExit, noGrace)
	first := read()
	if first.TurnStart.IsZero() || first.Waiting != NotWaiting {
		t.Fatalf("after a prompt submit: %+v, want a turn start", first)
	}
	HitlHook(strings.NewReader(`{"hook_event_name":"PermissionRequest"}`), noAutoExit, noGrace)
	if s := read(); s.Waiting != WaitAsk || s.AskKind != "permission" || s.TurnStart != first.TurnStart {
		t.Errorf("after a permission request: %+v", s)
	}
	HitlHook(strings.NewReader(`{"hook_event_name":"Notification","notification_type":"elicitation_dialog"}`), noAutoExit, noGrace)
	if s := read(); s.Waiting != WaitAsk || s.AskKind != "elicitation" {
		t.Errorf("after an elicitation: %+v", s)
	}
	time.Sleep(2 * time.Millisecond)
	HitlHook(strings.NewReader(`{"hook_event_name":"UserPromptSubmit"}`), noAutoExit, noGrace)
	if s := read(); !s.TurnStart.After(first.TurnStart) || s.Waiting != NotWaiting {
		t.Errorf("after the next prompt submit: %+v, want a later turn start", s)
	}
}

// ADR 0478 against real tmux: a lapsed grace period marks @bgwork beside @waiting=turn; every
// edge that ends the state clears it; an ask at the deadline and a deadline not yet passed
// mark nothing; a respawned pane starts clean.
func TestHitlHookBgworkRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-b", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-b:", "@bead", "mc-b").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	p := strings.TrimSpace(string(pane))
	t.Setenv(paneVar, sock+","+p)
	grace := func(string) time.Duration { return time.Hour }
	hook := func(ev string) { HitlHook(strings.NewReader(ev), noAutoExit, grace) }
	info := func() Info {
		s, err := Sessions()
		if err != nil {
			t.Fatal(err)
		}
		return s["mc-b"]
	}
	pending := `{"hook_event_name":"Stop","background_tasks":[{"id":"b1"}]}`
	lapse := func() { // the deadline passes: hitl-run's own tick
		tmuxCmd(sock, "set-option", "-t", p, "@grace", "1").Run()
		graceTick(sock, p)
	}

	hook(pending)
	if i := info(); i.Background || i.Waiting != NotWaiting {
		t.Fatalf("before the lapse: %+v, want neither waiting nor background", i)
	}
	tmuxCmd(sock, "set-option", "-t", p, "@grace", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)).Run()
	graceTick(sock, p) // control: deadline ahead
	if i := info(); i.Background || i.Waiting != NotWaiting {
		t.Fatalf("deadline ahead: %+v, want nothing marked", i)
	}
	tmuxCmd(sock, "set-option", "-t", p, "@waiting", "ask").Run()
	lapse() // control: an ask at the deadline
	if i := info(); i.Background || i.Waiting != WaitAsk {
		t.Fatalf("ask at the deadline: %+v, want ask and no background", i)
	}
	hook(`{"hook_event_name":"PostToolUse"}`) // the ask is answered
	lapse()
	if i := info(); !i.Background || i.Waiting != WaitTurn {
		t.Fatalf("after the lapse: %+v, want turn with background", i)
	}
	hook(`{"hook_event_name":"PermissionRequest"}`)
	hook(`{"hook_event_name":"PostToolUse"}`)
	if out, _ := tmuxCmd(sock, "show-options", "-v", "-t", p, "@bgwork").Output(); strings.TrimSpace(string(out)) == "" {
		// an ask raised and answered is not an edge that ends the state; the bit itself is unset, so Info reads not waiting
		t.Error("PermissionRequest and a tool run cleared @bgwork, want kept")
	}
	for _, ev := range []string{
		`{"hook_event_name":"UserPromptSubmit"}`,
		`{"hook_event_name":"Stop"}`,
		`{"hook_event_name":"StopFailure","background_tasks":[{"id":"b1"}]}`,
		pending, // a Stop with pending work starts a new period with the bit unset
	} {
		hook(pending)
		lapse()
		if !info().Background {
			t.Fatalf("setup before %s: not background", ev)
		}
		hook(ev)
		if out, _ := tmuxCmd(sock, "show-options", "-v", "-t", p, "@bgwork").Output(); strings.TrimSpace(string(out)) != "" {
			t.Errorf("after %s: @bgwork still set", ev)
		}
	}
	hook(pending)
	lapse()
	if err := runTmux(sock, unmarkArgs("mc-b")[1:]); err != nil {
		t.Fatal(err)
	}
	if out, _ := tmuxCmd(sock, "show-options", "-v", "-t", p, "@bgwork").Output(); strings.TrimSpace(string(out)) != "" {
		t.Error("after a respawn: @bgwork still set")
	}
}

// Control for the mapping: the option alone marks nothing once the bit is not turn.
func TestParseListBackground(t *testing.T) {
	row := func(id, w, bg string) string {
		f := make([]string, 18)
		f[0], f[3], f[6], f[17] = id, "0", w, bg
		return strings.Join(f, "\t") + "\n"
	}
	got := parseList(row("a", "turn", "1") + row("b", "turn", "") + row("c", "ask", "1") + row("d", "", "1"))
	if at := parseList(row("t", "turn", "1760000000123456789"))["t"]; !at.Background || !at.BackgroundAt.Equal(time.Unix(0, 1760000000123456789)) {
		t.Errorf("lapse time = %+v, want the mark's nanoseconds", at)
	}
	if at := got["a"]; !at.BackgroundAt.IsZero() {
		t.Errorf("a bare mark has lapse time %v, want none", at.BackgroundAt)
	}
	for id, want := range map[string]bool{"a": true, "b": false, "c": false, "d": false} {
		if got[id].Background != want {
			t.Errorf("%s Background = %v, want %v", id, got[id].Background, want)
		}
	}
}

// ADR 0478, the two interleavings of the hook and the grace clock, on a private socket.
func TestBgworkInterleavingsRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sock := filepath.Join(t.TempDir(), "s.sock")
	origSock := socket
	socket = func() (string, error) { return sock, nil }
	t.Cleanup(func() { socket = origSock; tmuxCmd(sock, "kill-server").Run() })
	pane, err := tmuxCmd(sock, "-f", "/dev/null", "new-session", "-d", "-s", "mc-i", "-P", "-F", "#{pane_id}",
		";", "set-option", "-t", "=mc-i:", "@bead", "mc-i").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, pane)
	}
	p := strings.TrimSpace(string(pane))
	t.Setenv(paneVar, sock+","+p)
	opt := func(name string) string {
		out, _ := tmuxCmd(sock, "show-options", "-v", "-t", p, name).Output()
		return strings.TrimSpace(string(out))
	}
	grace := func(string) time.Duration { return time.Hour }

	// The clock writes after a hook cleared @grace: the guarded write does nothing.
	tmuxCmd(sock, "set-option", "-u", "-t", p, "@grace").Run()
	settleGrace(sock, p, time.Unix(1, 0))
	if opt("@bgwork") != "" || opt("@waiting") != "" {
		t.Errorf("settle after the deadline was cleared set @bgwork=%q @waiting=%q, want nothing", opt("@bgwork"), opt("@waiting"))
	}
	// Control: with the deadline still set it writes the lapse time and the turn bit, and unsets @grace.
	// An ask raised between the clock's re-read and its write stays showing, mark unset, deadline kept.
	tmuxCmd(sock, "set-option", "-t", p, "@grace", "1", ";", "set-option", "-t", p, "@waiting", "ask").Run()
	settleGrace(sock, p, time.Unix(1, 0))
	if opt("@waiting") != "ask" || opt("@bgwork") != "" || opt("@grace") != "1" {
		t.Errorf("settle over an ask: @waiting=%q @bgwork=%q @grace=%q, want ask, none, 1", opt("@waiting"), opt("@bgwork"), opt("@grace"))
	}
	// A new pending Stop moved the deadline: the old deadline's write does nothing.
	tmuxCmd(sock, "set-option", "-t", p, "@grace", "5000000000", ";", "set-option", "-u", "-t", p, "@waiting").Run()
	settleGrace(sock, p, time.Unix(1, 0))
	if opt("@waiting") != "" || opt("@bgwork") != "" || opt("@grace") != "5000000000" {
		t.Errorf("settle over a moved deadline: @waiting=%q @bgwork=%q @grace=%q, want untouched", opt("@waiting"), opt("@bgwork"), opt("@grace"))
	}
	// Control: the deadline that was read, no ask.
	tmuxCmd(sock, "set-option", "-t", p, "@grace", "1").Run()
	settleGrace(sock, p, time.Unix(1, 0))
	if n, _ := strconv.ParseInt(opt("@bgwork"), 10, 64); n <= 1 || opt("@waiting") != "turn" || opt("@grace") != "" {
		t.Errorf("settle with the deadline set: @bgwork=%q @waiting=%q @grace=%q", opt("@bgwork"), opt("@waiting"), opt("@grace"))
	}

	// The clock fires between the hook's read and its write: the read was stale (nothing set), the
	// write still clears the mark and the deadline.
	orig := readHookOptions
	t.Cleanup(func() { readHookOptions = orig })
	readHookOptions = func(string, string) (time.Time, Waiting) { return time.Time{}, NotWaiting }
	for _, c := range []struct{ ev, waiting string }{
		{`{"hook_event_name":"Stop"}`, "turn"},
		{`{"hook_event_name":"StopFailure"}`, "turn"},
		{`{"hook_event_name":"UserPromptSubmit"}`, ""},
		{`{"hook_event_name":"Stop","background_tasks":[{"id":"b"}]}`, ""},
	} {
		ev := c.ev
		tmuxCmd(sock, "set-option", "-t", p, "@bgwork", "1760000000000000000", ";", "set-option", "-t", p, "@grace", "1", ";", "set-option", "-t", p, "@waiting", "turn").Run()
		HitlHook(strings.NewReader(ev), noAutoExit, grace)
		if opt("@bgwork") != "" || (opt("@grace") != "") != strings.Contains(ev, "background_tasks") {
			t.Errorf("%s with a stale read left @bgwork=%q @grace=%q", ev, opt("@bgwork"), opt("@grace"))
		}
		if got := opt("@waiting"); got != c.waiting {
			t.Errorf("%s with a stale read left @waiting=%q, want %q", ev, got, c.waiting)
		}
	}
}
