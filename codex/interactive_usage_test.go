package codex

import "testing"

func TestExitUsage(t *testing.T) {
	const resume = "  codex resume 00000000-0000-0000-0000-000000000001\n"
	const summary = "Token usage so far: total=5,869 input=5,858 (+ 11,648 cached) output=11"
	for _, tc := range []struct {
		text            string
		in, cached, out int64
	}{
		{"To reconnect, run:\n" + resume + "Stop the current turn: run codex agents, select this task, and press x.\n" + summary, 5858, 11648, 11},
		{"Token usage: total=77,917 input=73,401 (+ 931,200 cached) output=4,516 (reasoning 324)\nTo continue this session, run:\n" + resume, 73401, 931200, 4516},
		{resume + "Token usage: total=42 input=39 output=3", 39, 0, 3},
		{resume + "Token usage: total=43 input=39 output=3", 0, 0, 0},
		{resume + resume + summary, 0, 0, 0}, {resume + summary + "\nmore output", 0, 0, 0},
		{summary, 0, 0, 0}, {resume + summary + "\n" + summary, 0, 0, 0}, {resume + "Token usage: total=0 input=0 output=0", 0, 0, 0},
	} {
		got, ok := ExitUsage(tc.text).Models["codex-default"]
		if ok != (tc.in > 0) || got.In != tc.in || got.CacheRead != tc.cached || got.Out != tc.out {
			t.Errorf("%q: %+v", tc.text, got)
		}
	}
}
