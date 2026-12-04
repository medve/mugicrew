package franky

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
)

// All argv is controller-owned. No worker response is interpreted as Git
// arguments. Preserve the project's Git configuration and refuse callbacks.
func buildGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--literal-pathspecs"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var e *exec.ExitError
		if errors.As(err, &e) {
			return "", fmt.Errorf("git %s: %w: %.500s", args[0], err, e.Stderr)
		}
		return "", err
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func checkBuildGit() error {
	// A host hook, filter, signing program or filesystem monitor can execute
	// checkout code outside the worker sandbox. Leave these for the operator.
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT"} {
		if os.Getenv(key) != "" {
			return fmt.Errorf("remove Git routing override %s for the assigned Build", key)
		}
	}
	keys, err := buildGit(".", "config", "--name-only", "--list")
	if err != nil {
		return err
	}
	for key := range strings.SplitSeq(keys, "\n") {
		k := strings.ToLower(key)
		switch {
		case strings.HasPrefix(k, "filter."), strings.HasPrefix(k, "submodule."), strings.HasPrefix(k, "url."), strings.HasSuffix(k, ".driver"), strings.HasSuffix(k, ".promisor"):
		case k == "core.fsmonitor", k == "core.hookspath", k == "commit.gpgsign", k == "core.attributesfile", k == "core.sparsecheckout", k == "core.splitindex", k == "gc.recentobjectshook", k == "core.worktree", k == "extensions.partialclone":
		default:
			continue
		}

		return fmt.Errorf("inspect %s with a human; this Build handoff requires a plain local Git checkout", key)
	}
	hooks, err := buildGit(".", "rev-parse", "--git-path", "hooks")
	if err != nil {
		return err
	}
	files, err := os.ReadDir(hooks)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, entry := range files {
		if strings.HasSuffix(entry.Name(), ".sample") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !entry.IsDir() && (info.Mode()&0111 != 0 || info.Mode()&os.ModeSymlink != 0) {
			return fmt.Errorf("project hook %s requires operator verification", entry.Name())
		}
	}
	return nil
}

func buildBase(id, cp string) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	top, err := git.WorktreeTop()
	if err != nil || dir != top {
		return "", fmt.Errorf("start at the assigned worktree root")
	}
	workspace := os.Getenv(session.DispatchWorkspaceEnv)
	if !filepath.IsAbs(workspace) {
		return "", fmt.Errorf("run the Build through worktree dispatch so the originating repository is known")
	}
	holder, ok, err := git.Repo(workspace).WorktreeOn(git.EffortBranch(id))
	if err != nil || !ok || holder.Prunable || holder.Path != top {
		return "", fmt.Errorf("expected the dispatch workspace's registered effort/%s checkout; nested host/child layouts are unsupported", id)
	}
	common, err := git.CommonDirOf(top)
	if err != nil {
		return "", err
	}
	origin, err := git.CommonDirOf(workspace)
	if err != nil {
		return "", err
	}
	repo, err := os.Stat(common)
	if err != nil {
		return "", err
	}
	expected, err := os.Stat(origin)
	if err != nil || !os.SameFile(expected, repo) {
		return "", fmt.Errorf("effort does not belong to the dispatch repository")
	}
	admin, err := buildGit(".", "rev-parse", "--absolute-git-dir")
	if err != nil || filepath.Dir(admin) != filepath.Join(common, "worktrees") {
		return "", fmt.Errorf("expected a linked effort checkout; primary and nested host/child checkouts are unsupported")
	}
	ref, err := buildGit(".", "symbolic-ref", "--quiet", "HEAD")
	if err != nil || ref != "refs/heads/effort/"+id {
		return "", fmt.Errorf("expected effort/%s; detached and nested host/child Builds are unsupported", id)
	}
	for _, state := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer", "index.lock"} {
		if _, err := os.Lstat(filepath.Join(admin, state)); !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("resolve Git state %s before dispatch", state)
		}
	}
	head, err := git.Repo("").Head("HEAD")
	if err != nil {
		return "", err
	}
	for _, ref := range []string{git.CutRef(id), "refs/heads/checkpoint/" + cp} {
		value, err := git.Repo("").Head(ref)
		if err != nil || value != head {
			return "", fmt.Errorf("reconcile existing effort commits or moved base: HEAD must equal %s", ref)
		}
	}
	status, err := buildGit(".", "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return "", err
	}
	if status != "" {
		return "", fmt.Errorf("clean the assigned effort index and worktree before dispatch")
	}
	// An ignored local instruction or hook would be absent from the replica.
	ignored, err := buildGit(".", "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return "", err
	}
	if ignored != "" {
		return "", fmt.Errorf("assigned checkout contains ignored local files; inspect it before dispatch")
	}
	flags, err := buildGit(".", "ls-files", "-v", "-z", "--stage")
	if err != nil {
		return "", err
	}
	for row := range strings.SplitSeq(flags, "\x00") {
		if row != "" && !(strings.HasPrefix(row, "H 100644 ") || strings.HasPrefix(row, "H 100755 ") || strings.HasPrefix(row, "H 120000 ")) {
			return "", fmt.Errorf("submodule, unmerged, sparse or assume-unchanged index is unsupported")
		}
	}
	return head, nil
}

// A private checkout lets the controller re-read Beads and run integration
// from its original, untouched worktree. The clone's admin dir lives outside
// the writable checkout. No checkout-local config or remote is inherited.
func newBuildCheckout(dir, branch, base string) (string, error) {
	common, err := git.CommonDir()
	if err != nil {
		return "", err
	}
	worker := filepath.Join(dir, "worker")
	_, err = buildGit(".", "clone", "--no-checkout", "--local", "--shared", "--template=", "--separate-git-dir="+filepath.Join(dir, "admin"), "--single-branch", "--no-tags", "--branch", branch, "--", common, worker)
	if err != nil {
		return "", err
	}
	// Some repositories track Beads exports or routing files. Materialize
	// ordinary source files without a checkout-local graph or Dolt store.
	if _, err := buildGit(worker, "sparse-checkout", "set", "--no-cone", "/*", "!.beads", "!.dolt"); err != nil {
		return "", err
	}
	if _, err := buildGit(worker, "checkout", branch); err != nil {
		return "", err
	}
	if _, err := buildGit(worker, "remote", "remove", "origin"); err != nil {
		return "", err
	}
	head, err := buildGit(worker, "rev-parse", "HEAD")
	if err != nil || head != base {
		return "", fmt.Errorf("effort moved while preparing the checkout")
	}
	return worker, nil
}

const maxFileBytes = 2 << 20

type buildFile struct {
	mode fs.FileMode
	hash [32]byte
}

// Hash the private checkout without following symlinks or opening devices.
// This includes hidden and ignored files, even the private .git pointer.
func buildManifest(dir string) (map[string]buildFile, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	result := map[string]buildFile{}
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if len(result) >= 65536 {
			return fmt.Errorf("checkout exceeds 65536 entries")
		}
		entry := buildFile{mode: info.Mode()}
		switch {
		case info.IsDir():
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := root.Readlink(name)
			if err != nil {
				return err
			}
			entry.hash = sha256.Sum256([]byte(link))
		case info.Mode().IsRegular():
			total += info.Size()
			if total > 512<<20 {
				return fmt.Errorf("checkout exceeds 512 MiB")
			}
			f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			st, err := f.Stat()
			if err != nil || !os.SameFile(info, st) || st.Sys().(*syscall.Stat_t).Nlink != 1 {
				return fmt.Errorf("unstable or hardlinked file %s", name)
			}
			h := sha256.New()
			n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
			if err != nil || n != info.Size() {
				return fmt.Errorf("file changed during handoff: %s", name)
			}
			copy(entry.hash[:], h.Sum(nil))
		default:
			return fmt.Errorf("special file in checkout: %s", name)
		}
		result[name] = entry
		return nil
	})
	return result, err
}

func validateBuildPaths(dir string, paths []string) error {
	for _, p := range paths {
		full := filepath.Join(dir, p)
		parent := filepath.Dir(full)
		resolved, err := filepath.EvalSymlinks(parent)
		if err != nil || resolved != parent {
			return fmt.Errorf("Build path %s requires an existing nonsymlink parent", p)
		}
		st, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 != 0 || st.Size() > maxFileBytes || st.Sys().(*syscall.Stat_t).Nlink != 1 {
			return fmt.Errorf("Build path %s requires a small nonexecutable regular file", p)
		}
	}
	return nil
}

func buildEdits(dir string, before map[string]buildFile, paths []string) (map[string][]byte, error) {
	if err := validateBuildPaths(dir, paths); err != nil {
		return nil, err
	}
	after, err := buildManifest(dir)
	if err != nil {
		return nil, err
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			return nil, fmt.Errorf("deletion of %s needs a separate handoff", p)
		}
	}
	edits := map[string][]byte{}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for p, v := range after {
		old, exists := before[p]
		if exists && old == v {
			continue
		}
		if !slices.Contains(paths, p) || !v.mode.IsRegular() || (exists && old.mode != v.mode) {
			return nil, fmt.Errorf("unexpected change to %s; restrict the edit to declared regular files", p)
		}
		f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		f.Close()
		if err != nil || len(data) > maxFileBytes || sha256.Sum256(data) != v.hash {
			return nil, fmt.Errorf("unstable or oversized edit to %s", p)
		}
		edits[p] = data
	}
	if len(edits) == 0 {
		return nil, fmt.Errorf("worker returned no changes")
	}
	return edits, nil
}
