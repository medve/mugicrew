package zoro

import (
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

func adoptionRepo(t *testing.T) (git.Repo, string) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	if err := exec.Command("git", "init", "-qb", "main").Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "base").Run(); err != nil {
		t.Fatal(err)
	}
	repo := git.Repo(dir)
	base, err := repo.Head("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return repo, base
}

func rejectOldProposals(t *testing.T, cp, s bd.Bead, base, reason string) {
	t.Helper()
	for range 2 {
		if err := bd.AddComment(cp.ID, feedbackPrefix(s, base+string(cp.Metadata[bd.Adoption]))+reason); err != nil {
			t.Fatal(err)
		}
	}
}

// CLW-3350. A grouped adoption has a manifest independent of first use in
// Verify rows. A new base must not let a planner change AC10 to manual.
func TestAdoptReviewedCorpusMappingOnNewBase(t *testing.T) {
	repo, base := adoptionRepo(t)
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Labels: []string{"context:caselaw-corpus"}}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	b := bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: cp.ID}
	old := bd.AdoptedPlan{Base: "old", Methods: true, Rows: `Acceptance IDs: AC1 AC2 AC3 AC4 AC5 AC6 AC7 AC8 AC9 AC10
Verify AC1 AC3 AC4 AC7 | corpus-db | focused pgTAP checks
Verify AC2 AC5 AC6 AC8 | corpus-db | other database outcomes
Verify AC1 AC3 AC4 AC6 AC8 | ci | integration
Verify AC9 | deployed | release check
Verify AC10 | corpus-check | final local gate`}
	old.Digest = old.DigestFor(cp.ID, s)
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	cp.Metadata = bd.Meta{bd.Adoption: raw}
	f := bdtest.New(t, s, cp, bdtest.Claimed(b))
	rejectOldProposals(t, cp, s, base, "restore required check AC10/corpus-check")

	h := &recordingHarness{out: "PLAN APPROVED " + old.Digest}
	if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); err == nil || !bd.Adopted(f.Bead(cp.ID), s, "old") {
		t.Fatal("accepted stale review or lost previous mapping", err)
	}
	next := old
	next.Base = base
	h.out = "PLAN APPROVED " + next.DigestFor(cp.ID, s)
	got, err := Adopt(stubCtx{h}, b, cp, s, base, repo)
	if err != nil || !bd.Adopted(got, s, base) || len(h.invs) != 2 {
		t.Fatal("expected one independent review per attempt", err, len(h.invs))
	}
	for _, inv := range h.invs {
		if !inv.ReadOnly || !strings.HasSuffix(inv.Prompt, old.Rows) || !strings.Contains(inv.Prompt, base) {
			t.Fatal("review did not receive the exact prior mapping on the new base")
		}
	}
}

// CLW-3772. A pre-method Manage Spec assigns unsupported Corpus and Project
// runners. Several checks will share manual with existing review obligations.
func TestAdoptManageOnlyReplacesUnsupportedMethods(t *testing.T) {
	repo, base := adoptionRepo(t)
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Labels: []string{"context:caselaw-manage"}, Description: `Acceptance IDs: AC1 AC2 AC3 AC4 AC5 AC6 AC7 AC8
Verify AC1 | corpus-db | pgTAP 32 and 34 and case one
Verify AC2 | corpus-db | pgTAP 32 and 34 and case two
Verify AC3 | corpus-db | pgTAP 32 and 34 and case three
Verify AC4 | corpus-db | pgTAP case four
Verify AC8 | corpus-db | pgTAP 32 and 34 and type comparison
Verify AC1 | corpus-api | CI Hurl one
Verify AC2 | corpus-api | CI Hurl two
Verify AC3 | corpus-api | CI Hurl three
Verify AC8 | corpus-api | CI Hurl eight
Verify AC5 | corpus-db | pgTAP case five
Verify AC6 | project-full | web specs
Verify AC7 | project-files | sibling web specs
Verify AC8 | project-files | final validate.sh
Verify AC1 | manual | review one
Verify AC2 | manual | review two
Verify AC3 | manual | review three
Verify AC4 | manual | review four
Verify AC5 | manual | review five
Verify AC6 | manual | review six`}
	review, err := json.Marshal("old/" + bd.PlanDigest(s, "old"))
	if err != nil {
		t.Fatal(err)
	}
	s.Metadata = bd.Meta{bd.ReviewedPlan: review}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	b := bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: cp.ID}
	f := bdtest.New(t, s, cp, bdtest.Claimed(b))
	rejectOldProposals(t, cp, s, base, "missing pgTAP 32 and 34")
	want := strings.NewReplacer("corpus-db", "manual", "corpus-api", "ci", "project-full", "manage-web", "project-files | sibling", "manage-web | sibling", "project-files", "manage-validate").Replace(s.Description)
	next := bd.AdoptedPlan{Base: base, Methods: true, Rows: want}
	h := &recordingHarness{out: strings.Replace(want, "pgTAP 32 and 34 and ", "", 1)}
	if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); err == nil || len(h.invs) != 1 || f.Bead(cp.ID).Metadata[bd.Adoption] != nil {
		t.Fatal("allowed rewriting evidence", err)
	}
	h.lay = func() {
		h.out = "1 manual\n2 manual\n3 manual\n4 manual\n5 manual\n6 ci\n7 ci\n8 ci\n9 ci\n10 manual\n11 manage-web\n12 manage-web\n13 manage-validate"
		if len(h.invs) == 3 {
			h.out = "PLAN APPROVED " + next.DigestFor(cp.ID, s)
		}
	}
	got, err := Adopt(stubCtx{h}, b, cp, s, base, repo)
	if err != nil || len(h.invs) != 3 || !strings.HasSuffix(h.invs[2].Prompt, want) || !bd.Adopted(got, s, base) {
		t.Fatal("missing independent review of intact obligations", err)
	}
	ids, checks, err := bd.CheckpointPlan(got, s)
	expected, _ := bd.AdoptionRows(s, want)
	if err != nil || !slices.Equal(ids, strings.Fields("AC1 AC2 AC3 AC4 AC5 AC6 AC7 AC8")) || !slices.Equal(checks, expected) || len(checks) != 19 {
		t.Fatal("lost compound outcomes or supported methods", err, checks)
	}
}

func TestAdoptKeepsUnchangedLegacyBudget(t *testing.T) {
	for name, body := range map[string]string{
		"no rows":              "Observe changes",
		"newly supported mode": "Acceptance IDs: A\nVerify A | local | run tests",
		"distinct results":     "Acceptance IDs: A\nVerify A | ci | lint\nVerify A | ci | unit tests",
	} {
		t.Run(name, func(t *testing.T) {
			repo, base := adoptionRepo(t)
			s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: body}
			cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
			b := bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: cp.ID}
			bdtest.New(t, s, cp, bdtest.Claimed(b))
			rejectOldProposals(t, cp, s, base, "missing coverage")
			h := &recordingHarness{}
			if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); !errors.Is(err, ErrAdoptionExhausted) || len(h.invs) != 0 {
				t.Fatal("unchanged free-form proposal got a new budget", err)
			}
		})
	}
}

func TestAdoptPartialLegacyPlan(t *testing.T) {
	for _, project := range []string{"caselaw-manage", "caselaw-corpus"} {
		t.Run(project, func(t *testing.T) { testPartialPlan(t, project) })
	}
}

func testPartialPlan(t *testing.T, project string) {
	repo, base := adoptionRepo(t)
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Labels: []string{"context:" + project}, Description: "Acceptance IDs: A B\nVerify A | corpus-db | pgTAP 32 and 34"}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	b := bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: cp.ID}
	bdtest.New(t, s, cp, bdtest.Claimed(b))
	a := bd.AdoptedPlan{Base: base, Methods: true, Rows: "Acceptance IDs: A B\nVerify A | manual | pgTAP 32 and 34\nVerify B | ci | Hurl"}
	if err := bd.AddComment(cp.ID, feedbackPrefix(s, base+"\nAcceptance IDs: A B")+"retain both suites"); err != nil {
		t.Fatal(err)
	}
	if project == "caselaw-corpus" {
		a.Rows = strings.Replace(a.Rows, "manual", "corpus-db", 1)
	}
	h := &recordingHarness{out: strings.Replace(a.Rows, "32 and 34", "32", 1)}
	if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); err == nil || !strings.Contains(err.Error(), "restore required check") {
		t.Fatal("dropped a known outcome", err)
	}
	if !strings.Contains(h.invs[0].Prompt, "retain both suites") {
		t.Fatal("lost earlier feedback on partial plan")
	}
	h.lay = func() {
		h.out = a.Rows
		if len(h.invs) == 3 {
			h.out = "PLAN APPROVED " + a.DigestFor(cp.ID, s)
		}
	}
	if got, err := Adopt(stubCtx{h}, b, cp, s, base, repo); err != nil || !bd.Adopted(got, s, base) {
		t.Fatal("could not complete a partial legacy plan", err)
	}
}

func TestAdoptSupplementalGates(t *testing.T) {
	t.Run("recover blank separators", func(t *testing.T) { supplementalGates(t, false) })
	t.Run("retain substantive rejections", func(t *testing.T) { supplementalGates(t, true) })
}

func supplementalGates(t *testing.T, exhausted bool) {
	repo, base := adoptionRepo(t)
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Labels: []string{"context:caselaw-manage"}, Description: "Acceptance IDs: A B\nVerify A | corpus-db | pgTAP\nVerify A | ci | Hurl\nVerify B | project-full | component"}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	b := bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Parent: cp.ID}
	f := bdtest.New(t, s, cp, bdtest.Claimed(b))
	ids, prior, err := bd.CheckpointPlan(cp, s)
	if err != nil {
		t.Fatal(err)
	}
	_, request := replacementSlots(bd.PlanRepo(s), prior)
	old := base + "\x00" + retainedRows(ids, prior) + "\x00" + request
	for _, note := range []string{"missing test-pg", "missing browser"} {
		if err := bd.AddComment(cp.ID, feedbackPrefix(s, old)+note); err != nil {
			t.Fatal(err)
		}
	}
	const methods = "1 manual\n2 manage-web"
	const extra = "\nVerify A | ci | test-pg\nVerify B | ci | browser"
	for range 2 {
		if err := bd.AddComment(cp.ID, feedbackPrefix(s, old+"\x00supplemental-verify-rows")+`expected slot and replacement method, got ""`); err != nil {
			t.Fatal(err)
		}
	}
	h := &recordingHarness{out: methods + "\nVerify C | ci | unrelated"}
	if exhausted {
		for _, note := range []string{"missing CI coverage", "missing API checks"} {
			if err := bd.AddComment(cp.ID, feedbackPrefix(s, old+"\x00supplemental-verify-rows")+note); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); !errors.Is(err, ErrAdoptionExhausted) || len(h.invs) != 0 {
			t.Fatal("substantive rejections should still stop dispatch", err)
		}
		return
	}
	if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); err == nil || !strings.Contains(err.Error(), "undeclared") || len(h.invs) != 1 {
		t.Fatal("unexpected review", err)
	}
	want := bd.AdoptedPlan{Base: base, Rows: strings.NewReplacer("corpus-db", "manual", "project-full", "manage-web").Replace(s.Description) + extra, Methods: true}
	h.lay = func() {
		h.out = methods + "\n \t\r\n" + extra
		if len(h.invs) == 3 {
			h.out = "PLAN APPROVED " + want.DigestFor(cp.ID, s)
		}
	}
	got, err := Adopt(stubCtx{h}, b, cp, s, base, repo)
	if err != nil || len(h.invs) != 3 || !bd.Adopted(got, s, base) || !strings.HasSuffix(h.invs[2].Prompt, want.Rows) || f.Bead(s.ID).Description != s.Description {
		t.Fatal("expected independent review of full plan", err)
	}
	for _, part := range []string{"missing test-pg", "missing browser", "undeclared"} {
		if !strings.Contains(h.invs[1].Prompt, part) {
			t.Fatal("lost feedback", part)
		}
	}
}

func TestSupplementCannotHideMissingOrCollapsedChecks(t *testing.T) {
	for _, answer := range []string{"\n \t\n", "1 manual\nVerify A | ci | extra", "1 ci\nAcceptance IDs: A", "Verify A | ci | extra", "1 ci\n1 manual"} {
		prior := []bd.PlannedCheck{{ID: "A", Method: "corpus-db", Evidence: "pgTAP"}, {ID: "A", Method: "manual", Evidence: "pgTAP"}}
		if _, err := replaceMethods(prior, map[string]int{"1": 0}, answer); err == nil {
			t.Fatal("accepted", answer)
		}
	}
}

func TestCorrectionSharesReviewBudget(t *testing.T) {
	repo, base := adoptionRepo(t)
	const body = "Acceptance IDs: A\nVerify A | ci | first check"
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: body}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	b := bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Parent: cp.ID}
	bdtest.New(t, s, cp, bdtest.Claimed(b))
	h := &recordingHarness{out: "SUPPLEMENT\nVerify A | ci | second check"}
	h.lay = func() {
		if len(h.invs) == 2 {
			h.err = errors.New("interrupted")
		}
	}
	if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); err == nil || len(h.invs) != 2 {
		t.Fatal("missing interruption", err)
	}
	h = &recordingHarness{out: "still incomplete"}
	for range 2 {
		if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); !errors.Is(err, ErrAdoptionExhausted) {
			t.Fatal(err)
		}
		if len(h.invs) != 1 || !strings.HasSuffix(h.invs[0].Prompt, body+"\nVerify A | ci | second check") {
			t.Fatal("unexpected candidate or extra review", len(h.invs))
		}
	}
	if err := exec.Command("git", "branch", "checkpoint/ws-cp").Run(); err != nil {
		t.Fatal(err)
	}
	ids, prior, _ := bd.CheckpointPlan(cp, s)
	input, _, _, _, _, _ := proposalInput(cp, s, base, ids, prior)
	key := bd.PlanDigest(s, input)
	submit := func(rows string) error { return SubmitVerification([]string{cp.ID, key}, strings.NewReader(rows)) }
	if submit(body+"\nVerify A | ci | second   check") == nil || submit("Acceptance IDs: A\nVerify A | ci | unrelated") == nil {
		t.Fatal("accepted rejected or weakened proposal")
	}
	a := bd.AdoptedPlan{Base: base, Rows: body + "\nVerify A | ci | third check", Methods: true}
	if err := submit(a.Rows); err != nil {
		t.Fatal(err)
	}
	h.out = "PLAN APPROVED " + a.DigestFor(cp.ID, s)
	for range 2 {
		if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.invs) != 2 {
		t.Fatal("sibling repeated approval")
	}
}

func TestSubmitPinnedEffortAfterCheckpointMoved(t *testing.T) {
	_, base := adoptionRepo(t)
	const body = "Acceptance IDs: A\nVerify A | ci | first check"
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: body}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	b := bd.Bead{ID: "ws-b", Kind: contract.KindCritique, Parent: cp.ID, Status: "open", Description: git.TipPin(base)}
	bdtest.New(t, s, cp, b)
	for _, args := range [][]string{{"branch", git.EffortBranch(b.ID)}, {"-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "move"}, {"branch", "checkpoint/ws-cp"}} {
		if err := exec.Command("git", args...).Run(); err != nil {
			t.Fatal(err)
		}
	}
	ids, prior, _ := bd.CheckpointPlan(cp, s)
	input, _, _, _, _, _ := proposalInput(cp, s, base, ids, prior)
	if err := bd.AddComment(cp.ID, feedbackPrefix(s, input)+"missing check"); err != nil {
		t.Fatal(err)
	}
	if err := SubmitVerification([]string{cp.ID, bd.PlanDigest(s, input)}, strings.NewReader(body+"\nVerify A | ci | second check")); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitCorrectionCannotRestartItsBudget(t *testing.T) {
	repo, base := adoptionRepo(t)
	const body = "Acceptance IDs: A\nVerify A | ci | first check"
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: body}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	b := bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Parent: cp.ID}
	bdtest.New(t, s, cp, bdtest.Claimed(b))
	if err := exec.Command("git", "branch", "checkpoint/ws-cp").Run(); err != nil {
		t.Fatal(err)
	}
	h := &recordingHarness{out: "missing coverage"}
	if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); !errors.Is(err, ErrCorrection) {
		t.Fatal(err)
	}
	ids, prior, _ := bd.CheckpointPlan(cp, s)
	input, _, _, _, _, _ := proposalInput(cp, s, base, ids, prior)
	if err := SubmitVerification([]string{cp.ID, bd.PlanDigest(s, input)}, strings.NewReader(body+"\nVerify A | ci | second check")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := Adopt(stubCtx{h}, b, cp, s, base, repo); !errors.Is(err, ErrAdoptionExhausted) || len(h.invs) != 2 {
			t.Fatal(err, len(h.invs))
		}
	}
}

func TestPinnedSupplementUsesRewriteTarget(t *testing.T) {
	repo, tip := adoptionRepo(t)
	const body = "Acceptance IDs: A\nVerify A | ci | first check"
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: body}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: s.ID}
	for _, args := range [][]string{{"branch", "checkpoint/ws-cp"}, {"-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "target"}} {
		if err := exec.Command("git", args...).Run(); err != nil {
			t.Fatal(err)
		}
	}
	base, err := repo.Head("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	b := bd.Bead{ID: "ws-b", Kind: contract.KindCritique, Parent: cp.ID, Status: "open", Description: git.TipPin(tip) + "\n" + git.BasePin(base)}
	f := bdtest.New(t, s, cp, b)
	ids, prior, _ := bd.CheckpointPlan(cp, s)
	input, _, _, _, _, _ := proposalInput(cp, s, base, ids, prior)
	if err := bd.AddComment(cp.ID, feedbackPrefix(s, input)+"missing check"); err != nil {
		t.Fatal(err)
	}
	submit := func() error {
		return SubmitVerification([]string{b.ID, bd.PlanDigest(s, input)}, strings.NewReader(body+"\nVerify A | ci | second check"))
	}
	if err := submit(); err != nil {
		t.Fatal(err)
	}
	var got proposal
	if err := json.Unmarshal(f.Bead(cp.ID).Metadata[proposalKey], &got); err != nil || got.Base != base || got.Input != bd.PlanDigest(s, input) || got.Digest == "" {
		t.Fatal("wrong proposal on parent", got, err)
	}
	if err := exec.Command("git", "branch", "-f", "checkpoint/ws-cp", base).Run(); err != nil {
		t.Fatal(err)
	}
	h := &recordingHarness{}
	if _, err := Adopt(stubCtx{h}, b, f.Bead(cp.ID), s, base, repo); !errors.Is(err, git.ErrOffPin) || len(h.invs) != 0 {
		t.Fatal("reviewed stale rewrite", err)
	}
	if err := submit(); !errors.Is(err, git.ErrOffPin) {
		t.Fatal("stale tip", err)
	}
}
