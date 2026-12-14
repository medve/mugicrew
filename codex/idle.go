package codex

import (
	"regexp"
	"strings"

	"jayulabs.org/mugicrew/contract"
)

var (
	terminalStyle  = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	dimPlaceholder = regexp.MustCompile(`\x1b\[(?:[0-9]+;)*2mAsk Codex to do anything`)
	workedFooter   = regexp.MustCompile(`^Worked for (?:[0-9]+[hms] )+• [0-9]{1,2}:[0-9]{2}$`)
	idleShortcuts  = regexp.MustCompile(`^← for agents · \? for shortcuts(?: +⚠ [0-9]+ warnings? · f2 to view)?$`)
)

// IdleCompletion recognizes the native Codex TUI's completed-turn footer and
// dim, empty composer immediately after MugiCrew's four closing lines. The
// input is the visible pane with SGR styles, without its scrollback history.
func IdleCompletion(pane string) bool {
	type row struct{ plain, styled string }
	var rows []row
	for _, styled := range strings.Split(pane, "\n") {
		if plain := strings.TrimSpace(terminalStyle.ReplaceAllString(styled, "")); plain != "" {
			rows = append(rows, row{plain: plain, styled: styled})
		}
	}
	if len(rows) < 8 || !idleShortcuts.MatchString(rows[len(rows)-1].plain) {
		return false
	}
	// The status row below the composer can wrap at a narrow width. It starts
	// with the model and separates it from the workspace with a middle dot.
	for statusRows := 1; statusRows <= 2; statusRows++ {
		prompt := len(rows) - 2 - statusRows
		if prompt < 5 || rows[prompt].plain != "› Ask Codex to do anything" ||
			!dimPlaceholder.MatchString(rows[prompt].styled) || !strings.Contains(rows[prompt+1].plain, " · ") {
			continue
		}
		const bar = "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
		return rows[prompt-5].plain == "• "+bar &&
			rows[prompt-4].plain == "✅ "+contract.ClosingPhrase+" You may close this chat." &&
			rows[prompt-3].plain == "/exit or hit Ctrl+C twice to close." &&
			rows[prompt-2].plain == bar && workedFooter.MatchString(rows[prompt-1].plain)
	}
	return false
}
