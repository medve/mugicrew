package usopp

import (
	"encoding/json"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/internal/projecttest"
	"path/filepath"
	"testing"
)

func TestPacketReviewRejectsIncompleteResults(t *testing.T) {
	p := reviewPacket{Review: "ws-review", Head: "abc"}
	clean := reviewDecision{Review: p.Review, Head: p.Head, Standards: "Reviewed the repository rules.", Spec: "Compared the changed behavior to the requirement.", Verdict: "clean", Findings: []reviewFinding{}}
	for _, test := range []struct {
		name  string
		edit  func(*reviewDecision)
		valid bool
	}{
		{"clean", func(d *reviewDecision) {}, true},
		{"changes", func(d *reviewDecision) {
			d.Verdict = "changes"
			d.Findings = []reviewFinding{{"Fix duplicate charge", "The retry path charges twice."}}
		}, true},
		{"stale", func(d *reviewDecision) { d.Head = "older" }, false},
		{"incomplete", func(d *reviewDecision) { d.Spec = "" }, false},
		{"missing findings", func(d *reviewDecision) { d.Findings = nil }, false},
		{"changes without findings", func(d *reviewDecision) { d.Verdict = "changes" }, false},
		{"contradictory", func(d *reviewDecision) { d.Findings = []reviewFinding{{"x", "y"}} }, false},
		{"hold", func(d *reviewDecision) { d.Verdict = "hold" }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := clean
			test.edit(&d)
			body, _ := json.Marshal(d)
			_, err := readDecision(string(body), p)
			if (err == nil) != test.valid {
				t.Fatalf("valid=%t err=%v", test.valid, err)
			}
		})
	}
}

type packetHarness struct {
	recordingHarness
	verdict string
}

func (*packetHarness) HostRecordsReview() bool { return true }
func (h *packetHarness) Run(_ contract.Ctx, i contract.Invocation) (contract.Result, error) {
	if !i.ReadOnly {
		panic("review must run read-only")
	}
	d := reviewDecision{Review: i.BeadID, Head: "beefcafe", Verdict: h.verdict, Standards: "Checked conventions", Spec: "Checked implementation", Findings: []reviewFinding{}}
	if h.verdict == "changes" {
		d.Findings = append(d.Findings, reviewFinding{"Duplicate invoice", "Retry sends another invoice."})
	}
	out, _ := json.Marshal(d)
	return contract.Result{Output: string(out)}, nil
}
func TestOfflineReviewDispatch(t *testing.T) {
	for _, verdict := range []string{"clean", "changes", "hold"} {
		t.Run(verdict, func(t *testing.T) {
			dir := t.TempDir()
			projecttest.Git(t, dir, "init", "-q", "-b", "main")
			projecttest.WriteFile(t, filepath.Join(dir, "fixture"), "data")
			projecttest.Commit(t, dir)
			t.Chdir(dir)
			stubGit(t, "beefcafe")
			f := reviewGraph(t)
			ctx := stubCtx{h: &packetHarness{verdict: verdict}}
			err := (Usopp{}).Run(ctx, contract.Bead{ID: "ws-rev", Kind: contract.KindReview})
			if verdict == "hold" {
				if err == nil || !f.Bead("ws-rev").Open() || len(approvals(t)) != 0 || !f.Bead("ws-rev").HasLabel("paused:failing") {
					t.Fatalf("invalid hold: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (len(approvals(t)) == 1) != (verdict == "clean") || f.Bead("ws-rev").Open() {
				t.Fatalf("wrong transition for %s", verdict)
			}
		})
	}
}
