package franky

import (
	"strings"
	"testing"
)

const verifiedHead = "0123456789abcdef0123456789abcdef01234567"

func verifiedLine(extra string) string {
	return `{"build_result":"verified","head":"` + verifiedHead + `","checks":[{"name":"c","status":"passed","evidence":"ok"}],"build_check":{"status":"passed","evidence":"ok"},"full_suite":{"status":"passed","evidence":"ok"},` + extra + `"self_review":{"status":"passed","evidence":"ok"}}`
}

func TestParseBuildResultNoChange(t *testing.T) {
	for name, tc := range map[string]struct {
		line string
		ok   bool
	}{
		"verified with evidence":     {verifiedLine(`"no_change":{"evidence":"commit abc1234"},`), true},
		"verified without a claim":   {verifiedLine(""), true},
		"blank evidence":             {verifiedLine(`"no_change":{"evidence":" "},`), false},
		"missing evidence":           {verifiedLine(`"no_change":{},`), false},
		"unknown field in the claim": {verifiedLine(`"no_change":{"evidence":"x","why":"y"},`), false},
		"on a retry":                 {`{"build_result":"retry","cause":"local-check","detail":"d","no_change":{"evidence":"x"}}`, false},
		"on a hold":                  {`{"build_result":"hold","detail":"d","no_change":{"evidence":"x"}}`, false},
		"on behind-mainline":         {`{"build_result":"behind-mainline","detail":"d","no_change":{"evidence":"x"}}`, false},
		"overlong evidence":          {verifiedLine(`"no_change":{"evidence":"` + strings.Repeat("x", 1025) + `"},`), false},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseBuildResult(tc.line); (err == nil) != tc.ok {
				t.Fatalf("parseBuildResult err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestNoChangeIsOfferedToBuildsButNotToPinnedCritiqueRewrites(t *testing.T) {
	build := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp"})
	if !strings.Contains(build, `"no_change"`) || !strings.Contains(build, "`No change:`") {
		t.Error("the Build prompt must offer the no_change claim")
	}
	pinned := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", Base: "b4se", Replace: true})
	if strings.Contains(pinned, "no_change") {
		t.Error("a pinned Critique rewrite must not be offered no_change")
	}
	conflict := conflictPrompt(promptArgs{BeadID: "mc-y", Base: "b4se"})
	if !strings.Contains(conflict, `"build_result":"hold"`) || !strings.Contains(conflict, "never carries `no_change`") {
		t.Error("the Conflict prompt must point to the hold report and refuse no_change")
	}
}
