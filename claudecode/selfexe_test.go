package claudecode

import (
	"strings"
	"testing"

	"jayulabs.org/mugicrew/selfexe"
)

func TestHITLSettingsUseStartupPath(t *testing.T) {
	defer selfexe.Stub("/startup/path/mugicrew")()
	got, err := hitlSettings()
	if err != nil || !strings.Contains(got, "'/startup/path/mugicrew' hitl-hook") {
		t.Errorf("hitlSettings = %q, %v; want the startup path in the hitl-hook command", got, err)
	}
}

// Extra allow rules ride after the Crew doc grant in permissions.allow; none leaves the grant alone.
func TestHITLSettingsAddsExtraAllowRules(t *testing.T) {
	defer selfexe.Stub("/startup/path/mugicrew")()
	plain, err := hitlSettings()
	if err != nil {
		t.Fatal(err)
	}
	got, err := hitlSettings("Bash(mugicrew reconcile:*)")
	if err != nil || !strings.Contains(got, `"Bash(mugicrew reconcile:*)"]`) {
		t.Errorf("hitlSettings = %q, %v; want the rule last in permissions.allow", got, err)
	}
	if strings.Contains(plain, "reconcile") {
		t.Errorf("a human launch carries no extra rule: %q", plain)
	}
}
