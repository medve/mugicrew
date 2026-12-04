package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"jayulabs.org/mugicrew/internal/projecttest"
)

// Exercise the filesystem boundary a controller-owned Build handoff needs,
// independently of model authentication, the graph and the socket transport.
func TestLiveBuildWorktreeBoundary(t *testing.T) {
	if os.Getenv("MUGI_CODEX_SANDBOX_TEST") != "1" {
		t.Skip("set MUGI_CODEX_SANDBOX_TEST=1 to exercise the native Linux sandbox")
	}
	primary, worker := projecttest.Worktrees(t, func(dir string) {
		projecttest.WriteFile(t, filepath.Join(dir, "slice.txt"), "original\n")
	})
	projecttest.Git(t, primary, "branch", "checkpoint/fixture")
	projecttest.Git(t, worker, "switch", "-qc", "effort/fixture", "checkpoint/fixture")
	controllerFile := filepath.Join(filepath.Dir(primary), "controller-intent")
	projecttest.WriteFile(t, controllerFile, "controller\n")

	t.Setenv("CODEX_HOME", t.TempDir())
	b := Backend{}
	exe, err := b.executableIn(worker)
	if err != nil {
		t.Fatal(err)
	}
	opts := buildOptions(&b)
	loader := instructionLoader{cwd: worker, exe: exe, env: b.commandEnv(), configArgs: opts.probeArgs()}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const edit = `set -eu
printf 'worker\n' > slice.txt
for protected do
	if (: >> "$protected") 2>/dev/null; then
		echo "sandbox allowed a write to $protected" >&2
		exit 1
	fi
done`
	// Opening the assigned ref for append tests write access without altering it.
	ref := filepath.Join(primary, ".git", "refs", "heads", "effort", "fixture")
	if _, err := os.Stat(ref); err != nil {
		t.Fatalf("expected a loose effort ref: %v", err)
	}
	args := append(loader.sandboxCommand(ctx), "/bin/sh", "-c", edit, "worktree-probe", controllerFile, ref)
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir, cmd.Env = worker, loader.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("native sandboxed worktree edit: %v\n%s", err, out)
	}
	for path, want := range map[string]string{
		filepath.Join(worker, "slice.txt"):  "worker\n",
		filepath.Join(primary, "slice.txt"): "original\n",
		controllerFile:                      "controller\n",
	} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s after worker exit = %q (%v), want %q", path, got, err, want)
		}
	}
}
