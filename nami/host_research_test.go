package nami

import (
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
)

func TestHostResearchPromptKeepsAgentOffPublication(t *testing.T) {
	p := hostResearchPrompt("test-123")
	for _, want := range []string{"test-123", "exactly one file", "dispatcher will validate", researchDocPointer} {
		if !strings.Contains(p, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, unwanted := range []string{"Then run", "mugicrew chart append", "%!", "bd close"} {
		if strings.Contains(p, unwanted) {
			t.Errorf("unexpected %q", unwanted)
		}
	}
}

func TestHostResearchRejectsUnsafePointers(t *testing.T) {
	b := bd.Bead{ID: "test-123", Parent: "test-456"}
	for _, doc := range []string{"/docs/research/x.md", "../docs/research/x.md", "a/../docs/research/x.md", "a\\b/docs/research/x.md"} {
		err := publishHostResearch(b, "Wrote "+doc+": finding")
		if err == nil || !strings.Contains(err.Error(), "invalid document pointer") {
			t.Errorf("%q: %v", doc, err)
		}
	}
}
