package codex

import (
	"strings"
	"testing"
)

func TestIdleCompletion(t *testing.T) {
	const done = `
• ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
  ✅ The work for this session is finished. You may close this chat.
  /exit or hit Ctrl+C twice to close.
  ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━

  Worked for 5m 11s • 18:30

› ` + "\x1b[2mAsk Codex to do anything\x1b[0m" + `

  GPT-6.2-Sol medium · /tmp/mugicrew-wt-1711077893/wt · Coordinate work through
  beads
  ← for agents · ? for shortcuts                      ⚠ 3 warnings · f2 to view
`
	for _, tc := range []struct {
		name, old, replacement string
		want                   bool
	}{
		{name: "observed Survey", want: true},
		{name: "short duration", old: "5m 11s", replacement: "4s", want: true},
		{name: "no warnings", old: "                      ⚠ 3 warnings · f2 to view", replacement: "", want: true},
		{name: "no status wrapping", old: "through\n  beads", replacement: "through beads", want: true},
		{name: "streaming", old: "Worked for 5m 11s • 18:30", replacement: "Working (5m 11s • esc to interrupt)"},
		{name: "permission prompt", old: "› \x1b[2mAsk Codex to do anything\x1b[0m", replacement: "› 1. Yes, proceed"},
		{name: "native question", old: "← for agents · ? for shortcuts", replacement: "Enter to submit answer"},
		{name: "typing", old: "\x1b[2mAsk Codex to do anything\x1b[0m", replacement: "I want to follow up"},
		{name: "typed placeholder", old: "\x1b[2mAsk Codex to do anything\x1b[0m", replacement: "Ask Codex to do anything"},
		{name: "old completed turn with new question", old: "Worked for", replacement: "Worked for 4m • 18:17\n• Which option should we use?\n  Worked for"},
		{name: "missing footer", old: "Worked for 5m 11s • 18:30", replacement: ""},
		{name: "missing closing instruction", old: "/exit or hit Ctrl+C twice to close.", replacement: "Continue after confirming the proposal."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := done
			if tc.old != "" {
				pane = strings.Replace(pane, tc.old, tc.replacement, 1)
			}
			if got := IdleCompletion(pane); got != tc.want {
				t.Errorf("IdleCompletion = %t, want %t", got, tc.want)
			}
		})
	}
}
