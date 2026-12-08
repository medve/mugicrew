package loop

import (
	"regexp"
	"strings"
	"unicode"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
)

// The Errand gate (ADR 0471 item 21): which Errand bodies need a human, and which have
// nothing to check. Both read normalized text, because the body is hand-written
// Markdown and a gate that only matched the canonical spelling would let a variant
// through: bullets, numbering, emphasis, a quote mark, a space before the colon or
// inside the brackets, full-width characters, escapes, CRLF and other line breaks.

// ProgressionAutoLabel is the positive opt-in of an Errand: the policy launches an Errand
// only when it carries this label, so an Errand nobody marked as safe stays a human's.
// The marker gate (HumanGate) is the second gate, and both must pass.
const ProgressionAutoLabel = "progression:auto"

var (
	// a marker of crew doc errand-body.md as the author writes it or varies it: inside
	// square or round brackets, within 40 characters of the opening bracket (a space, a
	// colon, a reason after the word). A variant is still the author saying a human is needed.
	markerRE = regexp.MustCompile(`[\[(][^\])]{0,40}\b(irreversible|elevated|secret)\b`)
	// an Ask: step: the word at the start of a line or after anything that is not a letter
	// or digit (a sentence, a colon, a comma, a dash, a quote, a bracket), with or without a
	// space before the colon. It errs toward the gate: "see docs/ask:x" also matches.
	askRE   = regexp.MustCompile(`(^|[^a-z0-9])ask\s*:`)
	checkRE = regexp.MustCompile(`^check\s*:\s*(.*)$`)
)

// placeholders are the Check values that say nothing to run: a runnable Check names a
// command or an observable result.
var placeholders = map[string]bool{
	"tbd": true, "tba": true, "todo": true, "to do": true, "n/a": true, "na": true,
	"none": true, "nil": true, "?": true, "??": true, "-": true, "...": true, "…": true,
	"not applicable": true, "no check": true, "no checks": true, "pending": true,
}

// gateFields is every free-text field of b that can carry a step: the body, and the
// notes, design and acceptance criteria beside it.
func gateFields(b bd.Bead) []string {
	return []string{b.Description, b.Notes, b.Design, b.AcceptanceCriteria}
}

// normLine is one line in the form the gate matches: full-width characters folded to
// ASCII, spaces unified, control and format characters, backslashes and emphasis
// marks dropped, lower case, leading list markers, quote marks, heading marks and
// numbering stripped, whitespace collapsed.
func normLine(s string) string {
	line, _ := normLineQ(s)
	return line
}

// normLineQ is normLine, and whether a quote mark (>) was among the leading marks it
// stripped: the line is quoted text, someone else's words.
func normLineQ(s string) (line string, quoted bool) {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E: // full-width ASCII
			r -= 0xFEE0
		case unicode.IsSpace(r):
			r = ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			continue
		}
		switch r {
		case '\\', '*', '_', '`', '~':
			continue
		}
		sb.WriteRune(unicode.ToLower(r))
	}
	line = strings.Join(strings.Fields(sb.String()), " ")
	for {
		before := line
		trimmed := strings.TrimLeft(line, "-+>#•· ")
		if strings.Contains(line[:len(line)-len(trimmed)], ">") {
			quoted = true
		}
		line = trimmed
		if i := numberingLen(line); i > 0 {
			line = line[i:]
		}
		if line == before {
			return line, quoted
		}
	}
}

// numberingLen is the length of a leading "12." or "3)" and the space after it, 0 when
// the line does not start with numbering.
func numberingLen(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(s) || (s[i] != '.' && s[i] != ')') {
		return 0
	}
	i++
	for i < len(s) && s[i] == ' ' {
		i++
	}
	return i
}

// splitLines is s cut at every line break Markdown renderers and editors honour: LF, CR,
// vertical tab, form feed, NEL, and the Unicode line and paragraph separators.
func splitLines(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == 0x85 || r == 0x2028 || r == 0x2029
	})
}

// normLines is s split into normalized, non-empty lines.
func normLines(s string) []string {
	var out []string
	for _, l := range splitLines(s) {
		if n := normLine(l); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// HumanGate is why an Errand's body needs a human, "" when it does not: a step marked
// [irreversible], [elevated] or [secret] (crew doc errand-body.md's markers), or an Ask:
// line, a step nothing can probe and only a person's word settles. It reads the
// description, notes, design and acceptance criteria, each line normalized, and errs
// toward the gate: a marker anywhere counts, and so does an Ask: at the start of a line
// or after any non-alphanumeric character, a quoted line included. Another kind has no
// gate here. Pure.
func HumanGate(b bd.Bead) string {
	if b.Kind != contract.KindErrand {
		return ""
	}
	for _, f := range gateFields(b) {
		for _, line := range normLines(f) {
			if m := markerRE.FindStringSubmatch(line); m != nil {
				return m[1] + "-step"
			}
			if askRE.MatchString(line) {
				return "ask-step"
			}
		}
	}
	return ""
}

// hardLines is s cut at the line breaks that end a Markdown line (LF, CR); the other
// separators splitLines honours (VT, FF, NEL, U+2028, U+2029) end nothing in Markdown, so
// a quote or a pasted block carries on past them.
func hardLines(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' })
}

// softParts is one hard line cut at the remaining separators.
func softParts(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '\v' || r == '\f' || r == 0x85 || r == 0x2028 || r == 0x2029 })
}

// fenceLine is whether a raw line opens or closes a fenced block; indentedBlock whether it is part of a
// Markdown code block (a tab or four spaces of indent): pasted text, not the Errand's own step.
func fenceLine(raw string) bool {
	t := strings.TrimSpace(raw)
	return strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")
}

func indentedBlock(raw string) bool {
	return strings.HasPrefix(raw, "\t") || strings.HasPrefix(raw, "    ")
}

// isPlaceholder is whether a Check's value says nothing to run: empty, TBD, TODO, N/A,
// none, pending, "no check", "not applicable", a bare mark, any of them in brackets or with
// a trailing stop or ellipsis, or a template in angle brackets ("<what to run>").
func isPlaceholder(val string) bool {
	val = strings.TrimSpace(val)
	if strings.HasPrefix(val, "<") && strings.HasSuffix(val, ">") {
		return true
	}
	val = strings.TrimSpace(strings.TrimRight(strings.Trim(val, "()[]{}<> "), ".!…:; "))
	if val == "" || placeholders[val] || !strings.ContainsFunc(val, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return true
	}
	w, _, _ := strings.Cut(val, " ")
	return w == "tbd" || w == "todo" || w == "tba" // "TODO write the check"
}

// HasCheckLine is whether b's description has a runnable Check: line: one at the start of
// a line that is the Errand's own and whose value is something to run or observe. Not the
// Errand's own: quoted text (a bot's or reviewer's note, the quote carrying on past a
// vertical tab, NEL or Unicode line separator), a fenced block, an indented code block.
// Not runnable: an empty value or a placeholder (isPlaceholder). An Errand with none has
// nothing to verify, so "every Check passed" would be true of any work: the policy never
// launches it. Pure.
func HasCheckLine(b bd.Bead) bool {
	fenced := false
	for _, hard := range hardLines(b.Description) {
		if fenceLine(hard) {
			fenced = !fenced
			continue
		}
		if fenced || indentedBlock(hard) {
			continue
		}
		_, quoted := normLineQ(hard)
		if quoted {
			continue
		}
		for _, part := range softParts(hard) {
			line, _ := normLineQ(part)
			if m := checkRE.FindStringSubmatch(line); m != nil && !isPlaceholder(m[1]) {
				return true
			}
		}
	}
	return false
}

// errandLaunchGate is the reason the policy must not launch Errand b, "" when it may: a
// human step in the body (HumanGate), no Check: line, or no opt-in label. Pure; the one
// reading the launch's re-read under the claim uses too.
func errandLaunchGate(b bd.Bead) string {
	if b.Kind != contract.KindErrand {
		return ""
	}
	if why := HumanGate(b); why != "" {
		return "human-gate:" + why
	}
	if !HasCheckLine(b) {
		return "human-gate:no-check-line"
	}
	if !b.HasLabel(ProgressionAutoLabel) {
		return "human-launch-only:no-progression-auto-label"
	}
	return ""
}
