package franky

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/dispatch"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/jinbe"
	"jayulabs.org/mugicrew/route"
	"jayulabs.org/mugicrew/selfexe"
	"jayulabs.org/mugicrew/session"
)

type buildWorker struct {
	recordingHarness
	edit func(contract.Invocation) (contract.Result, error)
}

func (*buildWorker) HostIntegratesBuild() bool { return true }
func (h *buildWorker) Run(_ contract.Ctx, i contract.Invocation) (contract.Result, error) {
	return h.edit(i)
}

func buildRepo(t *testing.T, b bd.Bead, config string) (main, base string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	main = t.TempDir()
	projecttest.Git(t, main, "init", "--template=", "-b", "main")
	projecttest.Git(t, main, "config", "user.name", "Fixture")
	projecttest.Git(t, main, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(main, "slice.txt"), "old\n")
	projecttest.WriteFile(t, filepath.Join(main, ".gitignore"), ".hidden\n")
	if config != "" {
		projecttest.WriteFile(t, filepath.Join(main, ".mugicrew", "config.toml"), config)
	}
	if config == "" {
		projecttest.WriteFile(t, filepath.Join(main, ".beads", "fixture.json"), "fixture export")
	}
	projecttest.Commit(t, main)
	t.Chdir(main)
	base, err := git.Repo("").Head("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	projecttest.Git(t, main, "branch", "checkpoint/"+b.Parent)
	return
}

func buildFixture(t *testing.T, b bd.Bead) (main, base string) {
	t.Helper()
	main, base = buildRepo(t, b, "")
	t.Setenv(session.DispatchWorkspaceEnv, main)
	d, err := route.Route(b)
	if err != nil {
		t.Fatal(err)
	}
	wt, cleanup, err := session.CutTree(b.ID, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Chdir(wt)
	return
}

func TestHostBuild(t *testing.T) {
	for _, tc := range []string{"success", "extra ignored file", "symlink", "dirty assigned tree", "changed intent", "moved checkpoint", "wrong receipt", "staged worker edit", "project hook", "no scope", "unapproved amendment", "nested host"} {
		t.Run(tc, func(t *testing.T) {
			b := openBuild()
			b.Description = "Implement the fixture.\nBuild path: slice.txt\nBuild path: new.txt"
			if tc == "no scope" {
				b.Description = "An ambiguous slice"
			}
			f := cpGraph(t, true, b)
			f.Mutate("ws-spec", func(s *bd.Bead) { s.Description = "effective fixture spec"; s.CloseReason = bd.SlicedReason + " ws-cp" })
			pv := bd.Bead{ID: "fixture-pivot", Kind: contract.KindPivot, Status: "closed", CloseReason: "amended: refine the fixture", Related: []string{"ws-spec"}}
			if tc == "unapproved amendment" {
				pv.Status = "open"
			}
			f.Seed(pv)
			if err := bd.AddComment("ws-spec", "AMENDMENT (fixture-pivot): accepted fixture decision"); err != nil {
				t.Fatal(err)
			}
			main, base := buildFixture(t, b)
			switch tc {
			case "dirty assigned tree":
				projecttest.WriteFile(t, "new.txt", "existing")
			case "project hook":
				projecttest.Git(t, main, "config", "core.hooksPath", "local-hooks")
			case "nested host":
				projecttest.Git(t, ".", "switch", "--detach")
			}
			called := false
			h := &buildWorker{edit: func(i contract.Invocation) (contract.Result, error) {
				called = true
				if _, err := os.Lstat(filepath.Join(i.BuildWorktree, ".beads")); !os.IsNotExist(err) {
					t.Fatalf("worker contains graph files: %v", err)
				}
				if i.BuildWorktree == "" || !strings.Contains(i.Prompt, "effective fixture spec") || !strings.Contains(i.Prompt, "accepted fixture decision") || !strings.Contains(i.Prompt, b.Description[:15]) {
					t.Fatalf("missing packet: %s", i.Prompt)
				}
				projecttest.WriteFile(t, filepath.Join(i.BuildWorktree, "slice.txt"), "built\n")
				projecttest.WriteFile(t, filepath.Join(i.BuildWorktree, "new.txt"), "fixture\n")
				r := contract.Result{Output: "Checks: fixture suite passed\nReview: compared implementation to slice\nREADY " + b.ID + " " + base}
				switch tc {
				case "extra ignored file":
					projecttest.WriteFile(t, filepath.Join(i.BuildWorktree, ".hidden"), "unexpected")
				case "symlink":
					p := filepath.Join(i.BuildWorktree, "new.txt")
					if err := os.Remove(p); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(filepath.Join(main, "slice.txt"), p); err != nil {
						t.Fatal(err)
					}
				case "changed intent":
					f.Mutate(b.ID, func(b *bd.Bead) { b.Description += "\nnew requirement" })
				case "moved checkpoint":
					projecttest.Git(t, main, "commit", "--allow-empty", "-m", "other")
					projecttest.Git(t, main, "branch", "-f", "checkpoint/"+b.Parent, "HEAD")
				case "staged worker edit":
					projecttest.Git(t, i.BuildWorktree, "add", "slice.txt")
				case "wrong receipt":
					r.Output = "HOLD independent review required"
				}
				return r, nil
			}}
			ctx, err := dispatch.Sessions(stubCtx{h}, b)
			if err != nil {
				t.Fatal(err)
			}
			err = (Franky{}).Run(ctx, contract.Bead{ID: b.ID, Kind: b.Kind})
			if tc == "success" {
				if err != nil {
					t.Fatal(err)
				}
				checkBuildLifecycle(t, b, base)
				return
			}
			if err == nil || !strings.Contains(err.Error(), "on hold") {
				t.Fatalf("expected hold, got %v", err)
			}
			if !f.Bead(b.ID).Open() {
				t.Fatal("refused Build was closed")
			}
			head, err := git.Repo("").Head("refs/heads/effort/" + b.ID)
			if err != nil || head != base {
				t.Fatalf("refusal changed effort: %s %v", head, err)
			}
			preflight := tc == "project hook" || tc == "no scope" || tc == "dirty assigned tree" || tc == "unapproved amendment" || tc == "nested host"
			if called == preflight {
				t.Fatalf("worker called = %v for preflight = %v", called, preflight)
			}
		})
	}
}

func checkBuildLifecycle(t *testing.T, b bd.Bead, base string) {
	t.Helper()
	got, err := bd.Show(b.ID)
	if err != nil || got.Status != "closed" || got.CloseReason != bd.BuiltReason {
		t.Fatalf("Build close = %+v, %v", got, err)
	}
	main, err := git.Repo("").Head("refs/heads/main")
	if err != nil || main != base {
		t.Fatalf("main advanced: %s %v", main, err)
	}
	tip := "refs/heads/checkpoint/" + b.Parent
	gotBody, err := buildGit(".", "show", tip+":slice.txt")
	if err != nil || gotBody != "built" {
		t.Fatalf("Checkpoint content = %q %v", gotBody, err)
	}
	gotProof, err := buildGit(".", "show", "-s", "--format=%P%n%(trailers:key=Build,valueonly)", tip)
	if err != nil || strings.TrimSpace(gotProof) != base+"\n"+b.ID {
		t.Fatalf("Checkpoint parent/trailer = %q %v", gotProof, err)
	}
	refs, err := git.Repo("").EffortRefs()
	if err != nil {
		t.Fatal(err)
	}
	review, err := bd.ReviewDue(b.Parent, refs, git.ApprovedAtHead)
	if err != nil || !review {
		t.Fatalf("expected ordinary Review to be due: %v %v", review, err)
	}
}

// Exercises real bd claim/close, the dispatch harness wrapper, CutTree and
// stock squash. Only the worker is deterministic unless live mode is selected.
func TestDisposableBuildLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux Build adapter")
	}
	if os.Getenv("MUGICREW_BD_TEST") == "" {
		t.Skip("requires disposable real Beads graph")
	}
	binary := filepath.Join(t.TempDir(), "mugicrew")
	cmd := exec.Command("go", "build", "-o", binary, "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOPROXY=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build disposable CLI: %v: %s", err, out)
	}
	t.Cleanup(selfexe.Stub(binary))
	loginHome := os.Getenv("HOME")
	loginConfig := os.Getenv("XDG_CONFIG_HOME")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	bdtest.RealBd(t)()
	create := func(args ...string) string {
		t.Helper()
		out, err := bd.RunIn(filepath.Dir(os.Getenv("BEADS_DIR")), append([]string{"create", "--silent", "--no-inherit-labels"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	spec := create("--type", "task", "--labels", "kind:spec", "--title", "Fixture Spec", "--description", "Write exactly the word built and a newline to slice.txt.")
	cp := create("--deps", "caused-by:"+spec, "--type", "epic", "--labels", "kind:checkpoint", "--title", "Disposable checkpoint")
	if err := bd.Close(spec, bd.SlicedReason+" "+cp); err != nil {
		t.Fatal(err)
	}
	pivot := create("--type", "task", "--labels", "kind:pivot", "--title", "Fixture amendment", "--deps", "related:"+spec)
	if err := bd.AddComment(spec, "AMENDMENT ("+pivot+"): Use the lowercase spelling."); err != nil {
		t.Fatal(err)
	}
	if err := bd.Close(pivot, bd.AmendedCloseReason("lowercase fixture")); err != nil {
		t.Fatal(err)
	}
	id := create("--type", "task", "--labels", "kind:build", "--parent", cp, "--title", "Update fixture", "--description", "Replace slice.txt with exactly the lowercase word built followed by a newline. Check the result by reading it. This text fixture has no other tests.\nBuild path: slice.txt")
	if err := bd.Claim(id); err != nil {
		t.Fatal(err)
	}
	b, err := bd.Show(id)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the actual adapter even offline. The substitute CLI edits its
	// cwd and emits the same terminal JSON events as native codex exec.
	profile := fmt.Sprintf("MUGICREW_CODEX_HOST_BUILD = \"1\", HOME = %q, XDG_CONFIG_HOME = %q", loginHome, loginConfig)
	if os.Getenv("MUGI_CODEX_BUILD_LIVE") != "1" {
		dir := t.TempDir()
		script := `#!/bin/sh
set -eu
case " $* " in *" mcp list --json "*) printf '%s\n' '[]'; exit 0 ;; esac
case "$1" in exec) ;; *) exit 1 ;; esac
test -z "${BEADS_DIR:-}" && test -z "${MUGICREW_PUBLISH:-}" || exit 2
branch=$(git symbolic-ref --short HEAD)
case "$branch" in effort/*) ;; *) exit 3 ;; esac
id=${branch#effort/}
base=$(git rev-parse HEAD)
cat >/dev/null
printf 'built\n' > slice.txt
printf '%s\n' '{"type":"thread.started","thread_id":"fixture"}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"Checks: verified fixture\nReview: checked slice\nREADY '"$id $base"'"}}'
printf '%s\n' '{"type":"turn.completed"}'
`
		if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		profile += `, MUGICREW_CODEX_BEADS_SOCKET = "/unavailable", MUGICREW_CODEX_APPROVE_FOR_ME = "1"`
	}
	config := "[kind_profiles]\nbuild = \"worker\"\n[profiles.worker]\nharness = \"codex\"\nenv = { " + profile + " }\n"
	_, base := buildRepo(t, b, config)
	var log bytes.Buffer
	if _, err := dispatch.Dispatch(nil, Franky{}, b, &log, dispatch.NewEffortID(), nil); err != nil {
		t.Fatalf("dispatch: %v\n%s", err, log.String())
	}
	if git.Repo("").HasBranch(git.EffortBranch(id)) {
		t.Fatal("backstop retained an integrated effort")
	}
	checkBuildLifecycle(t, b, base)
	if err := bd.Claim(cp); err != nil {
		t.Fatal(err)
	}
	if err := (jinbe.Jinbe{}).Run(nil, contract.Bead{ID: cp, Kind: contract.KindCheckpoint}); err != nil {
		t.Fatal(err)
	}
	reviews, err := bd.ChildrenOfKind(cp, contract.KindReview)
	if err != nil || len(reviews) != 1 || !reviews[0].Open() {
		t.Fatalf("expected one open Review: %+v, %v", reviews, err)
	}
	for _, kind := range []contract.Kind{contract.KindApproval, contract.KindLanding} {
		kids, err := bd.ChildrenOfKind(cp, kind)
		if err != nil || len(kids) != 0 {
			t.Fatalf("unexpected %s before review: %+v %v", kind, kids, err)
		}
	}

}

func TestBuildPathAuthority(t *testing.T) {
	for _, p := range []string{"", "/tmp/file", "a/../b", ".git/config", "src/.beads/db", "src/*.go", "src/a\x00b", "scripts/hooks/run", "AGENTS.md", "docs/CODEOWNERS", "file\nBuild path: file"} {
		if _, err := slicePaths("Build path: " + p); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
	if _, err := slicePaths(strings.Repeat("Build path: very-long-name", 12)); err == nil {
		t.Error("accepted oversized path")
	}
}

func TestNestedCritiqueWritesOnlyTheDeclaredChild(t *testing.T) {
	b := openBuild()
	b.Kind = contract.KindCritique
	b.Labels = []string{"kind:critique"}
	b.Description = "Correct the regression.\nBuild path: slice.txt"
	f := cpGraph(t, true, b)
	f.Mutate("ws-cp", func(cp *bd.Bead) { cp.Labels = append(cp.Labels, "context:child", "repo:child") })
	f.Mutate("ws-spec", func(s *bd.Bead) { s.Description = "Correct the fixture"; s.CloseReason = bd.SlicedReason + " ws-cp" })
	main, _ := buildRepo(t, b, "[context.child]\nrepo = \"child\"\n")
	projecttest.WriteFile(t, filepath.Join(main, ".gitignore"), "child/\n")
	projecttest.Commit(t, main)
	child := filepath.Join(main, "child")
	if err := os.Mkdir(child, 0755); err != nil {
		t.Fatal(err)
	}
	projecttest.Git(t, child, "init", "--template=", "-b", "main")
	projecttest.Git(t, child, "config", "user.name", "Fixture")
	projecttest.Git(t, child, "config", "user.email", "fixture@example.invalid")
	projecttest.WriteFile(t, filepath.Join(child, "slice.txt"), "child baseline\n")
	projecttest.Commit(t, child)
	projecttest.Git(t, child, "branch", "checkpoint/"+b.Parent)
	t.Setenv(session.DispatchWorkspaceEnv, main)
	d, err := route.Route(b)
	if err != nil {
		t.Fatal(err)
	}
	wt, cleanup, err := session.CutTree(b.ID, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Chdir(wt)
	base, err := git.Repo(child).Head("main")
	if err != nil {
		t.Fatal(err)
	}
	h := &buildWorker{edit: func(i contract.Invocation) (contract.Result, error) {
		projecttest.WriteFile(t, filepath.Join(i.BuildWorktree, "slice.txt"), "fixed\n")
		return contract.Result{Output: "Checks: read fixture\nReview: verified fix\nREADY " + b.ID + " " + base}, nil
	}}
	if err := (Franky{}).Run(stubCtx{h: h}, contract.Bead{ID: b.ID, Kind: b.Kind}); err != nil {
		t.Fatal(err)
	}
	got, err := buildGit(child, "show", "checkpoint/"+b.Parent+":slice.txt")
	if err != nil || got != "fixed" {
		t.Fatalf("child file %q, %v", got, err)
	}
	got, err = buildGit(main, "show", "checkpoint/"+b.Parent+":slice.txt")
	if err != nil || got != "old" {
		t.Fatalf("host file %q, %v", got, err)
	}
}
