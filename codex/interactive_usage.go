package codex

import (
	"regexp"
	"strconv"
	"strings"

	"jayulabs.org/mugicrew/contract"
)

// Read only the native exit footer. Displayed input excludes the separately
// reported cached tokens. Reasoning is already included in output.
const number = "([0-9]{1,3}(?:,[0-9]{3})*|[0-9]+)"

var usageLine = regexp.MustCompile(`^Token usage(?: so far)?: total=` + number + ` input=` + number + `(?: \(\+ ` + number + ` cached\))? output=` + number + `(?: \(reasoning ` + number + `\))?$`)
var resumeLine = regexp.MustCompile(`^codex resume [a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

// ExitUsage is advisory telemetry. Never use terminal contents to decide
// whether a stage succeeded, or retain the pane or thread ID.
func ExitUsage(screen string) contract.Metered {
	var empty contract.Metered
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	var match []string
	resume := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if resumeLine.MatchString(line) {
			if resume {
				return empty
			}
			resume = true
		} else if strings.HasPrefix(line, "Token usage") {
			if match != nil {
				return empty
			}
			match = usageLine.FindStringSubmatch(line)
			if match == nil {
				return empty
			}
		} else if resume || match != nil {
			switch {
			case line == "", line == "To continue this session, run:", line == "Stop the current turn: run codex agents, select this task, and press x.", strings.HasPrefix(line, "Or run codex resume and select "):
			default:
				return empty
			}
		}
	}
	if !resume || match == nil {
		return empty
	}
	var n [5]int64
	for i, raw := range match[1:] {
		if raw == "" {
			continue
		}
		value, err := strconv.ParseInt(strings.ReplaceAll(raw, ",", ""), 10, 48)
		if err != nil {
			return empty
		}
		n[i] = value
	}
	if n[0] != n[1]+n[3] || n[4] > n[3] || n[0] == 0 {
		return empty
	}
	return contract.Metered{Cost: contract.Cost{Models: map[string]contract.ModelCost{"codex-default": {In: n[1], CacheRead: n[2], Out: n[3]}}}}
}
