package contexts

import (
	"path/filepath"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

// A tip is on mainline through the local branch or, under a Forge strategy only, through
// its tracked upstream. Work ahead of both never is.
func TestEvidenceOnlyReadsMainlineAndItsUpstream(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	projecttest.Git(t, dir, "config", "user.name", "Fixture")
	projecttest.Git(t, dir, "config", "user.email", "fixture@example.invalid")
	commit := func(value string) string {
		t.Helper()
		projecttest.WriteFile(t, filepath.Join(dir, "file"), value)
		projecttest.Commit(t, dir)
		sha, err := git.Repo(dir).Head("HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	local := commit("local")
	projecttest.Git(t, dir, "checkout", "-b", "side")
	forge := commit("forge")
	projecttest.Git(t, dir, "update-ref", "refs/remotes/origin/main", forge)
	ahead := commit("ahead")
	t.Chdir(dir)

	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true}
	marked := bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: cp.ID, Status: "closed", CloseReason: bd.BuiltReason, Metadata: bd.Meta{bd.EvidenceOnlyKey: []byte(`"x"`)}}
	reopened := marked
	reopened.Status = "open"
	for _, tc := range []struct {
		name, strategy, pin string
		build               bd.Bead
		want                bool
	}{
		{"on local mainline", git.LandStrategyLocal, local, marked, true},
		{"on the Forge's mainline", git.LandStrategyGitlab, forge, marked, true},
		{"Forge ref ignored under local", git.LandStrategyLocal, forge, marked, false},
		{"code ahead", git.LandStrategyGitlab, ahead, marked, false},
		{"no pin", git.LandStrategyLocal, "", marked, false},
		{"accepted Build reopened", git.LandStrategyLocal, local, reopened, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := git.LandStrategyName
			t.Cleanup(func() { git.LandStrategyName = prev })
			git.LandStrategyName = func() (string, error) { return tc.strategy, nil }
			bdtest.New(t, cp, tc.build)
			if got, err := EvidenceOnly(cp, tc.pin); err != nil || got != tc.want {
				t.Fatalf("EvidenceOnly = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
	t.Run("unreadable pin is an error", func(t *testing.T) {
		bdtest.New(t, cp, marked)
		if got, err := EvidenceOnly(cp, "not-a-commit"); err == nil || got {
			t.Fatalf("EvidenceOnly = %v, %v; want an error", got, err)
		}
	})
}
