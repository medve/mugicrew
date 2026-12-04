package franky

import (
	"jayulabs.org/mugicrew/internal/projecttest"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildGuidanceRequiresThePrimaryCopy(t *testing.T) {
	primary, tree := projecttest.Worktrees(t, func(d string) { projecttest.WriteFile(t, filepath.Join(d, ".gitignore"), "GUIDANCE.md\n") })
	projecttest.WriteFile(t, filepath.Join(primary, "GUIDANCE.md"), "Primary guidance")
	projecttest.WriteFile(t, filepath.Join(tree, "GUIDANCE.md"), "Changed guidance")
	worker := t.TempDir()
	if err := buildGuidance(tree, primary, worker, "GUIDANCE.md"); err == nil {
		t.Fatal("accepted modified local guidance")
	}
	projecttest.WriteFile(t, filepath.Join(tree, "GUIDANCE.md"), "Primary guidance")
	if err := buildGuidance(tree, primary, worker, ""); err == nil {
		t.Fatal("accepted unregistered ignored file")
	}
	if err := buildGuidance(tree, primary, worker, "GUIDANCE.md"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(worker, "GUIDANCE.md"))
	if err != nil || string(got) != "Primary guidance" {
		t.Fatal(err)
	}
}
