package franky

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
)

func runHostBuild(ctx contract.Ctx, id string, b bd.Bead) error {
	if !buildID.MatchString(id) || b.ID != id || !buildID.MatchString(b.Parent) || (b.Kind != contract.KindBuild && b.Kind != contract.KindCritique) {
		return fmt.Errorf("Build identity or parent mismatch")
	}
	host, err := os.Getwd()
	if err != nil {
		return err
	}
	workspace := os.Getenv(session.DispatchWorkspaceEnv)
	dir := host
	var child session.Child
	cp, err := bd.Show(b.Parent)
	if err != nil {
		return err
	}
	if repo, relative := contexts.RepoDirOf(cp); repo != "" {
		children := session.ProbeChildren(host)
		if len(children) != 1 || children[0].Effort != id || children[0].Dir != relative || children[0].Context != bd.ContextOf(cp) {
			return fmt.Errorf("expected exactly the declared child effort")
		}
		child = children[0]
		dir = string(child.Repo)
		workspace = filepath.Join(workspace, relative)
	}
	if err := checkBuildGit(dir); err != nil {
		return err
	}
	base, err := buildBase(dir, workspace, id, b.Parent)
	if err != nil {
		return err
	}
	packet, err := packetFor(id, base, b)
	if err != nil {
		return err
	}
	body, err := packet.prompt()
	if err != nil {
		return err
	}
	inv, err := contract.NewInvocation(id, body)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "mugicrew-worker-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	tmp, err = filepath.EvalSymlinks(tmp)
	if err != nil {
		return err
	}
	worker, err := newBuildCheckout(dir, tmp, packet.Branch, base)
	if err != nil {
		return err
	}
	if err := validateBuildPaths(worker, packet.Paths); err != nil {
		return err
	}
	patterns := ""
	if h, ok := ctx.Harness().(interface{ BuildGuidancePatterns() string }); ok {
		patterns = h.BuildGuidancePatterns()
	}
	if err := buildGuidance(dir, workspace, worker, patterns); err != nil {
		return err
	}
	before, err := buildManifest(worker)
	if err != nil {
		return err
	}
	admin := filepath.Join(tmp, "admin")
	metadata, err := buildManifest(admin)
	if err != nil {
		return err
	}
	checkTargets := func() error {
		cwd := dir
		if err := validateBuildPaths(cwd, packet.Paths); err != nil {
			return err
		}
		for _, p := range packet.Paths {
			attrs, err := buildGit(dir, "check-attr", "--all", "--", p)
			if err != nil {
				return err
			}
			if attrs != "" {
				return fmt.Errorf("inspect Git attributes for %s before publishing", p)
			}
			entry, exists := before[p]
			data, err := os.ReadFile(filepath.Join(dir, p))
			if !exists && errors.Is(err, fs.ErrNotExist) {
				ignored := exec.Command("git", "-C", dir, "check-ignore", "--quiet", "--", p).Run()
				var exit *exec.ExitError
				if !errors.As(ignored, &exit) || exit.ExitCode() != 1 {
					return fmt.Errorf("new Build path %s is ignored or cannot be checked", p)
				}
				continue
			}
			if err != nil || !exists || sha256.Sum256(data) != entry.hash {
				return fmt.Errorf("assigned file %s differs from the pinned checkout", p)
			}
		}
		return nil
	}
	if err := checkTargets(); err != nil {
		return err
	}
	inv.BuildWorktree = worker
	res, err := ctx.Harness().Run(ctx, inv)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(res.Output), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if strings.HasPrefix(line, "HOLD ") {
		return fmt.Errorf("worker requests attention: %.500q", strings.TrimPrefix(line, "HOLD "))
	}
	checkpointOnly := line == "CHECKPOINT "+id+" "+base
	if len(lines) < 3 || !buildEvidence(lines[len(lines)-3], "Checks: ") || !buildEvidence(lines[len(lines)-2], "Review: ") || res.Exit != 0 || (!checkpointOnly && line != "READY "+id+" "+base) {
		return fmt.Errorf("expected checked Build completion for %s at %s; worker reported %.500q", id, base, line)
	}
	after, err := buildManifest(admin)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(metadata, after) {
		return fmt.Errorf("worker Git metadata changed; return only unstaged working files")
	}
	edits, err := buildEdits(worker, before, packet.Paths)
	if err != nil {
		return err
	}

	recheck := func() error {
		cur, err := bd.Show(id)
		if err != nil {
			return err
		}
		if cur.Assignee != b.Assignee || !cur.Started.Equal(b.Started) {
			return fmt.Errorf("Build claim changed during worker run")
		}
		next, err := packetFor(id, base, cur)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(next, packet) {
			return fmt.Errorf("Build packet changed; re-dispatch against current intent")
		}
		return nil
	}
	var head string
	err = git.WithLandLock(func() error {
		if err := recheck(); err != nil {
			return err
		}
		if err := checkBuildGit(dir); err != nil {
			return err
		}
		got, err := buildBase(dir, workspace, id, b.Parent)
		if err != nil {
			return err
		}
		if got != base {
			return fmt.Errorf("base changed during Build")
		}
		if err := checkTargets(); err != nil {
			return err
		}
		head, err = commitBuild(dir, packet, edits, filepath.Join(tmp, "candidate-index"))
		return err
	})
	if err != nil {
		return err
	}
	if checkpointOnly {
		detail := strings.Join(lines[len(lines)-3:len(lines)-1], "\n")
		if err := bd.AddComment(id, "Verification pending on effort/"+id+" at "+head+"\n"+detail); err != nil {
			return err
		}
		if err := bd.Pause(id, bd.PausedNotBuilt); err != nil {
			return err
		}
		return fmt.Errorf("saved effort commit %s for verification; Checkpoint remains unchanged", head)
	}
	var output strings.Builder
	if code := session.IntegrateBuildAt(child, b, base, head, &output); code != session.ExitIntegrated {
		return fmt.Errorf("inspect effort/%s; integrate exited %d: %s", id, code, output.String())
	}
	// Integration may return success for a no-op. Verify the published tree,
	// single parent and standard trailer before the normal Build close.
	ref := "refs/heads/checkpoint/" + b.Parent
	tip, err := git.Repo(dir).Head(ref)
	if err != nil {
		return err
	}
	proof, err := buildGit(dir, "show", "-s", "--format=%P%n%T%n%(trailers:key="+strings.Title(string(b.Kind))+",valueonly)", tip)
	if err != nil {
		return err
	}
	tree, err := git.Repo(dir).Head(head + "^{tree}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(proof) != base+"\n"+tree+"\n"+id {
		return fmt.Errorf("inspect Checkpoint; expected a single Build squash at the validated base")
	}
	if err := recheck(); err != nil {
		return err
	}
	return finish(b)
}

// Construct the candidate from the pinned tree and verified bytes in a
// private index. No worker-supplied Git objects, patch, paths or command are
// accepted. The only effort ref write names the assignment and compares its
// old value; it never commits through a mutable symbolic HEAD.
func commitBuild(dir string, p buildPacket, edits map[string][]byte, index string) (string, error) {
	run := func(input []byte, args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"--literal-pathspecs"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("preparing Build: git %s: %w: %.500s", args[0], err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run(nil, "read-tree", p.Base); err != nil {
		return "", err
	}
	for _, name := range p.Paths {
		data, ok := edits[name]
		if !ok {
			continue
		}
		blob, err := run(data, "hash-object", "-w", "--no-filters", "--stdin")
		if err != nil {
			return "", err
		}
		if _, err := run(nil, "update-index", "--add", "--cacheinfo", "100644", blob, name); err != nil {
			return "", err
		}
	}
	tree, err := run(nil, "write-tree")
	if err != nil {
		return "", err
	}
	head, err := buildGit(dir, "commit-tree", tree, "-p", p.Base, "-m", "feat("+p.Slice.ID+"): "+p.Slice.Title)
	if err != nil {
		return "", err
	}
	if _, err := buildGit(dir, "read-tree", "-u", "-m", p.Base, head); err != nil {
		return "", err
	}
	for name, want := range edits {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(want, got) {
			return "", fmt.Errorf("checkout transform changed %s; inspect the effort before retrying", name)
		}
	}
	if got, err := buildGit(dir, "write-tree"); err != nil || got != tree {
		return "", fmt.Errorf("assigned index changed; inspect the effort before retrying")
	}
	if _, err := buildGit(dir, "update-ref", "--no-deref", "refs/heads/"+p.Branch, head, p.Base); err != nil {
		return "", err
	}
	return head, nil
}

func buildEvidence(line, prefix string) bool {
	value, ok := strings.CutPrefix(line, prefix)
	return ok && len(value) <= 1024 && strings.TrimSpace(value) != ""
}
