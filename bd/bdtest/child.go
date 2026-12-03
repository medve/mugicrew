package bdtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// InitChildGraph provisions a fresh graph for an opted-in fixture. It returns
// the unfenced PATH for the supplied child environment. The caller supplies
// an isolated environment and owns the graph's server lifetime.
func InitChildGraph(repo string, env []string, prefix string, serverArgs ...string) (string, error) {
	graph := filepath.Join(repo, ".beads")
	if !filepath.IsAbs(repo) || envValue(env, "BEADS_DIR") != graph {
		return "", fmt.Errorf("child requires its scratch BEADS_DIR: refusing to write")
	}
	if err := os.Mkdir(graph, 0700); err != nil {
		return "", fmt.Errorf("create fresh child graph directory: %w", err)
	}
	path := unfencedPath(envValue(env, "PATH"))
	run := childBd(repo, append(append([]string(nil), env...), "PATH="+path))
	// Bootstrap has no discoverable graph yet. Check and use the same explicit
	// database path for init, then check normal bd discovery before handing off.
	dbPath := filepath.Join(graph, "beads.db")
	if err := verifyChildRoute(run, graph, "--db", dbPath); err != nil {
		return "", err
	}
	args := []string{"--db", dbPath, "init", "--server", "--prefix", prefix, "--non-interactive", "--stealth", "--skip-agents", "--skip-hooks"}
	if _, err := run(append(args, serverArgs...)...); err != nil {
		return "", err
	}
	if err := verifyChildGraph(run, graph, prefix); err != nil {
		return "", err
	}
	return path, nil
}

// UseChildGraph lifts the fence in a re-exec only after bd resolves the pinned
// scratch graph from the child's working directory (which may be a worktree).
func UseChildGraph(repo, prefix string) (restore func(), err error) {
	graph := filepath.Join(repo, ".beads")
	if !filepath.IsAbs(repo) || os.Getenv("BEADS_DIR") != graph {
		return nil, fmt.Errorf("child requires its scratch BEADS_DIR: refusing to write")
	}
	if info, err := os.Lstat(graph); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("child requires its scratch graph directory: refusing to write")
	}
	old := os.Getenv("PATH")
	path := unfencedPath(old)
	if err := verifyChildGraph(childBd("", append(os.Environ(), "PATH="+path)), graph, prefix); err != nil {
		return nil, err
	}
	if err := os.Setenv("PATH", path); err != nil {
		return nil, err
	}
	return func() { os.Setenv("PATH", old) }, nil
}

func verifyChildGraph(run func(...string) (string, error), graph, prefix string) error {
	if err := verifyChildRoute(run, graph); err != nil {
		return err
	}
	got, err := run("config", "get", "issue_prefix")
	return checkScratchPrefix(got, err, prefix)
}

func verifyChildRoute(run func(...string) (string, error), graph string, flags ...string) error {
	out, err := run(append(flags, "where", "--json")...)
	if err != nil {
		return err
	}
	var where struct{ Path string }
	if err := json.Unmarshal([]byte(out), &where); err != nil {
		return fmt.Errorf("decode child graph path: %w", err)
	}
	return checkScratchRoute(where.Path, graph)
}

func childBd(dir string, env []string) func(...string) (string, error) {
	return func(args ...string) (string, error) {
		for _, bin := range filepath.SplitList(envValue(env, "PATH")) {
			if !filepath.IsAbs(bin) {
				continue
			}
			path, err := exec.LookPath(filepath.Join(bin, "bd"))
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, path, args...)
			cmd.Dir, cmd.Env = dir, env
			cmd.WaitDelay = 2 * time.Second
			out, err := cmd.Output()
			if exit, ok := err.(*exec.ExitError); ok {
				return "", fmt.Errorf("bd %s: %w\n%s\n%s", strings.Join(args, " "), err, out, exit.Stderr)
			}
			return string(out), err
		}
		return "", fmt.Errorf("no bd on the fixture PATH")
	}
}

func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], key+"="); ok {
			return value
		}
	}
	return ""
}
