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
// inside the brackets, full-width characters, escapes, CRLF.

// ProgressionAutoLabel is the positive opt-in of an Errand: the policy launches an Errand
// only when it carries this label, so an Errand nobody marked as safe stays a human's.
// The marker gate (HumanGate) is the second gate, and both must pass.
const ProgressionAutoLabel = "progression:auto"

var (
	// a marker of crew doc errand-body.md, with a space inside the brackets, a colon, or
	// round brackets tolerated: a variant is still the author saying a human is needed.
	markerRE = regexp.MustCompile(`[\[(]\s*(irreversible|elevated|secret)\s*:?\s*[\])]`)
	// an Ask: step line, or one that follows a sentence on the same line (a Do: that ends
	// ". Ask: ..."), with or without a space before the colon.
	askRE   = regexp.MustCompile(`(^|[.;!?)\]]\s*)ask\s*:`)
	checkRE = regexp.MustCompile(`^check\s*:\s*\S`)
)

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
	line := strings.Join(strings.Fields(sb.String()), " ")
	for {
		before := line
		line = strings.TrimLeft(line, "-+>#•· ")
		if i := numberingLen(line); i > 0 {
			line = line[i:]
		}
		if line == before {
			return line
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

// lines is s split into normalized lines.
func normLines(s string) []string {
	var out []string
	for _, l := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' }) {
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
// or after a sentence. Another kind has no gate here. Pure.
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

// HasCheckLine is whether b's description has a runnable Check: line (one with text after
// the colon). An Errand with none has nothing to verify, so "every Check passed" would be
// true of any work: the policy never launches it. Pure.
func HasCheckLine(b bd.Bead) bool {
	for _, line := range normLines(b.Description) {
		if checkRE.MatchString(line) {
			return true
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
