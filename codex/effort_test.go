package codex

import (
	"slices"
	"testing"
)

func TestProfileReasoningEffort(t *testing.T) {
	for _, effort := range []string{"medium", "xhigh"} {
		for _, runtime := range []string{"", "workspace"} {
			b := Backend{Env: map[string]string{"MUGICREW_CODEX_EFFORT": effort, containerRuntimeEnv: runtime}}
			opts, err := b.containerOrSocketProfile(b.options(false), func(string) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{opts.launchArgs(), opts.probeArgs()} {
				if !slices.Contains(args, `model_reasoning_effort="`+effort+`"`) {
					t.Fatal(args)
				}
			}
		}
	}
	b := Backend{Env: map[string]string{"MUGICREW_CODEX_EFFORT": "bogus"}}
	if _, err := b.ResumeCommand("id", false); err == nil {
		t.Fatal("invalid effort accepted")
	}
}
