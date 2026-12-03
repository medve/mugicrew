package projecttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Worktrees makes a repo with committed fixture files and a detached checkout.
func Worktrees(t *testing.T, writePrimary func(string)) (primary, linked string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary, linked = filepath.Join(dir, "primary"), filepath.Join(dir, "linked")
	Git(t, dir, "init", "-q", "--template=", primary)
	writePrimary(primary)
	Commit(t, primary)
	Git(t, primary, "worktree", "add", "-q", "--detach", linked, "HEAD")
	return primary, linked
}

// Commit snapshots fixture files so native discovery can detect branch changes.
func Commit(t *testing.T, dir string) {
	t.Helper()
	Git(t, dir, "add", ".")
	Git(t, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Project guidance fixture")
}

// Git runs Git in a disposable fixture with caller routing and configuration isolated.
func Git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
