package codex

import (
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/contract"
)

var (
	terminalStyle  = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	dimPlaceholder = regexp.MustCompile(`\x1b\[(?:[0-9]+;)*2mAsk Codex to do anything`)
	workedFooter   = regexp.MustCompile(`^Worked for (?:[0-9]+[hms] )+• [0-9]{1,2}:[0-9]{2}$`)
	idleShortcuts  = regexp.MustCompile(`^← for agents · \? for shortcuts(?: +⚠ [0-9]+ warnings? · f2 to view)?$`)
)

type terminalRow struct{ plain, styled string }

func visibleRows(pane string) []terminalRow {
	var rows []terminalRow
	for _, styled := range strings.Split(pane, "\n") {
		if plain := strings.TrimSpace(terminalStyle.ReplaceAllString(styled, "")); plain != "" {
			rows = append(rows, terminalRow{plain: plain, styled: styled})
		}
	}
	return rows
}

// IdleCompletion recognizes the native Codex TUI's completed-turn footer and
// dim, empty composer immediately after MugiCrew's four closing lines. The
// input is the visible pane with SGR styles, without its scrollback history.
func IdleCompletion(pane string) bool {
	return idleComposer(visibleRows(pane)) >= 0
}

func idleComposer(rows []terminalRow) int {
	if len(rows) < 8 || !idleShortcuts.MatchString(rows[len(rows)-1].plain) {
		return -1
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
		if rows[prompt-5].plain == "• "+bar &&
			rows[prompt-4].plain == "✅ "+contract.ClosingPhrase+" You may close this chat." &&
			rows[prompt-3].plain == "/exit or hit Ctrl+C twice to close." &&
			rows[prompt-2].plain == bar && workedFooter.MatchString(rows[prompt-1].plain) {
			return prompt
		}
	}
	return -1
}

// ExitDraft confirms the submitted text would be the native slash command on
// the same finished turn. The composer can scroll the top of the pane.
func ExitDraft(idle, current string) bool {
	before, after := visibleRows(idle), visibleRows(current)
	prompt := idleComposer(before)
	if prompt < 0 {
		return false
	}
	sameText := func(a, b terminalRow) bool { return a.plain == b.plain }
	for index, row := range after {
		if row.plain != "› /exit" || index < 5 || index > prompt ||
			!slices.EqualFunc(before[prompt-index:prompt], after[:index], sameText) {
			continue
		}
		rest := after[index+1:]
		if slices.EqualFunc(rest, before[prompt+1:], sameText) {
			return true
		}
	}
	return false
}
