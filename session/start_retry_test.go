package session

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
)

func TestHitlStartRetryKeepsOwnershipAndDrafts(t *testing.T) {
	origRun := runAgent
	t.Cleanup(func() { runAgent = origRun })
	exit := exec.Command("sh", "-c", "exit 1").Run()
	for _, tc := range []struct {
		name      string
		first     error
		token     string
		pause     bool
		wantCalls int
	}{
		{"same live claim", &os.PathError{Op: "fork/exec", Path: "codex", Err: syscall.EAGAIN}, "cOWN", false, 2},
		{"owner changed", &os.PathError{Op: "fork/exec", Path: "codex", Err: syscall.EAGAIN}, "cOTHER", false, 1},
		{"parent paused", &os.PathError{Op: "fork/exec", Path: "codex", Err: syscall.EAGAIN}, "cOWN", true, 1},
		{"process exited", exit, "cOWN", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eventlogtest.Capture(t)
			g := bdtest.New(t)
			b := claimedBead("g", "cOWN")
			b.Parent = "p"
			g.Seed(b, bd.Bead{ID: "p", Status: "open"}, bdtest.Draft("g", bd.Bead{ID: "d", Kind: contract.KindResearch}))
			t.Setenv(bd.ClaimTokenEnv, "cOWN")
			t.Setenv("TMUX", "")
			t.Setenv("TMUX_PANE", "")
			calls := 0
			runAgent = func([]string, <-chan struct{}) error {
				calls++
				if calls != 1 {
					return exit
				}
				owner := claimedBead("g", tc.token)
				owner.Parent = b.Parent
				g.Seed(owner)
				if tc.pause {
					if err := bd.Pause("p", bd.PausedManual); err != nil {
						t.Fatal(err)
					}
				}
				return tc.first
			}
			if rc := HitlRun([]string{"--bead=g", argvArg(t, "codex")}, meter(t)); rc != 1 || calls != tc.wantCalls {
				t.Fatalf("exit=%d calls=%d, want exit=1 calls=%d", rc, calls, tc.wantCalls)
			}
			cur, draft, parent := g.Bead("g"), g.Bead("d"), g.Bead("p")
			if cur.Status != "in_progress" || bd.ClaimTokenOf(cur) != tc.token ||
				draft.Status != "deferred" || bd.PausedBy(parent, bd.PausedManual) != tc.pause {
				t.Fatalf("startup changed claim=%s/%q draft=%s parent labels=%v", cur.Status, bd.ClaimTokenOf(cur), draft.Status, parent.Labels)
			}
		})
	}
}
