package franky

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/testqueue"
)

func TestReturnAfterSquash(t *testing.T) {
	dir := t.TempDir()
	repo := git.Repo(dir)
	run := func(args ...string) { projecttest.Git(t, dir, args...) }
	ref := func(name string) string {
		s, err := repo.Head(name)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	run("init", "-b", "main", "--template=")
	run("remote", "add", "origin", "https://gitlab.com/"+corpusRepo+".git")
	projecttest.WriteFile(t, filepath.Join(dir, "readme"), "base")
	projecttest.Commit(t, dir)
	base := ref("HEAD")
	run("checkout", "-b", "checkpoint/cp")
	projecttest.WriteFile(t, filepath.Join(dir, "apps/caselaw-corpus-api-db/src/V594.sql"), "change")
	projecttest.Commit(t, dir)
	first, tree := ref("HEAD"), ref("HEAD^{tree}")
	run("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--amend", "-m", "squash")
	head := ref("HEAD")
	if first == head || tree != ref("HEAD^{tree}") {
		t.Fatal("expected identical trees")
	}
	run("update-ref", git.CutRef("job"), head)
	run("checkout", "-b", "effort/job")
	b := bd.Bead{ID: "job", Parent: "cp", Kind: contract.KindCritique, Title: "The make -j check regression gate never passed"}
	cp := bd.Bead{ID: "cp", Labels: []string{bd.DeferredSuite, bd.DeferredCorpus}, Metadata: bd.Meta{}}
	spec := bd.Bead{ID: "spec", Metadata: bd.Meta{}}
	a := bd.AdoptedPlan{Base: base, Rows: "Verify FR1 | ci | `make -j check`"}
	a.Digest = a.DigestFor(cp.ID, spec)
	cp.Metadata[bd.Adoption], _ = json.Marshal(a)
	plan := []bd.PlannedCheck{{ID: "FR1", Method: "ci", Evidence: "`make -j check` and `make test-corpus-go`"}, {ID: "FR2", Method: "corpus-db"}}
	k := bd.Bead{ID: "done", Parent: "cp", Status: "closed", Kind: contract.KindBuild}
	f := bdtest.New(t, b, cp, k)
	if err := bd.RecordSuite(k.ID, bd.SuiteKey(cp, tree), true); err != nil {
		t.Fatal(err)
	}
	k = f.Bead(k.ID)
	// A full selection would run pgTAP. The approved return must not even
	// call the native resolver, and a changed head must still use it.
	bin := t.TempDir()
	tool := filepath.Join(bin, "python3")
	projecttest.WriteFile(t, tool, "#!/bin/sh\necho schema\n")
	if err := os.Chmod(tool, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	report := buildResult{Head: head, Status: "queue-test", Check: "@plan", Attempt: 1}
	resolve := func() verification {
		t.Helper()
		v, err := resolveChecks(repo, b, cp, spec, plan, report)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := resolve()
	want := []string{"make", "-j", "check"}
	if !v.reused || v.combined || len(v.commands) != 1 || !slices.Equal(v.commands[0], want) || !strings.Contains(v.guidance(nil), "@plan") {
		t.Fatal(v)
	}
	var y *contract.LocalTestYield
	if !errors.As(v.request(report, nil), &y) || !slices.Equal(y.Argv, want) {
		t.Fatal("wrong pending check")
	}
	report = buildResult{Head: head, Status: "verified", NoChange: &noChangeClaim{}}
	if !errors.As(resolve().request(report, nil), &y) {
		t.Fatal("no_change skipped gate")
	}
	r := &contract.LocalTestReceipt{Head: head, Results: map[string]contract.CheckReceipt{contract.CommandKey(want): {Passed: true, Attempt: 1}}}
	if err := resolve().request(report, r); err != nil {
		t.Fatal(err)
	}
	report = buildResult{Head: head, Status: "queue-test", Check: "@plan", Attempt: 1}
	if err := v.request(report, r); err == nil || errors.As(err, &y) {
		t.Fatal("repeated successful gate")
	}
	for _, bad := range []bd.Bead{{}, {Status: "open", Labels: k.Labels}, {Status: "closed", Labels: []string{bd.SuiteTree + bd.SuiteKey(cp, tree)}}} {
		bad.ID, bad.Parent, bad.Kind = k.ID, k.Parent, k.Kind
		f.Seed(bad)
		if got := resolve(); got.reused || got.combined || !got.database || len(got.commands) != 1 || !slices.Equal(got.commands[0], want) || !strings.Contains(got.guidance(nil), "deferred") {
			t.Fatal("missing proof replayed the entire branch instead of retaining only the assignment", len(got.commands))
		}
	}
	// No matching suite, no explicit database row or existing DB label.
	// The checkpoint diff itself requires SQL on the final owner.
	f.Seed(bd.Bead{ID: k.ID, Parent: k.Parent, Kind: k.Kind, Status: "closed"})
	originalPlan := plan
	plan = []bd.PlannedCheck{{Method: "corpus-connect"}}
	cp.Labels = []string{bd.DeferredSuite}
	b.Title = "check the unchanged head"
	if got := resolve(); got.reused || !got.pending || !got.database || len(got.commands) != 0 || !strings.Contains(got.guidance(nil), "deferred") || strings.Contains(got.guidance(r), "QUEUE COMPLETE") {
		t.Fatal("lost SQL obligation", got.database, len(got.commands))
	}
	if err := resolve().request(report, nil); err == nil || errors.As(err, &y) {
		t.Fatal("unchanged @plan scheduled the whole branch", err)
	}
	plan = originalPlan
	b.Title = "The make -j check regression gate never passed"
	cp.Labels = []string{bd.DeferredSuite, bd.DeferredCorpus}
	f.Seed(k)
	cp.Metadata = nil
	spec.Metadata[bd.ReviewedPlan], _ = json.Marshal(base + "/" + bd.PlanDigest(spec, base))
	if err := bd.RecordSuite(k.ID, tree, true); err != nil {
		t.Fatal(err)
	}
	if got := resolve(); got.reused || !got.pending {
		t.Fatal("bare tree is insufficient")
	}
	if err := bd.RecordSuite(k.ID, tree, true, bd.ReviewedTree(tree, bd.PlanDigest(spec, base))); err != nil {
		t.Fatal(err)
	}
	if resolve().reused {
		t.Fatal("pre-policy label accepted without named evidence")
	}
	if err := bd.RecordSuite(k.ID, tree, true, bd.ReviewedTree(tree, bd.SuiteDigest(spec, base))); err != nil {
		t.Fatal(err)
	}
	if !resolve().reused {
		t.Fatal("missing native reuse")
	}
	spec.Description = "changed"
	if _, err := resolveChecks(repo, b, cp, spec, plan, report); err == nil {
		t.Fatal("stale review")
	}
	spec.Description = ""
	b.Metadata = bd.Meta{"combined_verification": json.RawMessage(`"head"`)}
	if full := resolve(); full.reused || !full.combined || !slices.Equal(full.commands[0], []string{"make", "test-db"}) {
		t.Fatal(full)
	}
	b.Metadata = nil
	projecttest.WriteFile(t, filepath.Join(dir, "apps/caselaw-corpus-api-db/src/V595.sql"), "new")
	projecttest.Commit(t, dir)
	report.Head = ref("HEAD")
	if changed := resolve(); changed.reused || len(changed.commands) != 2 || !slices.Contains(changed.commands[0], "pgtap") || !slices.Equal(changed.commands[1], want) {
		t.Fatal(changed)
	}
}

func TestNamedRequests(t *testing.T) {
	dir := t.TempDir()
	corpus := filepath.Join(dir, "caselaw-corpus")
	project := filepath.Join(dir, "caselaw-project")
	for _, repo := range []string{corpus, project} {
		if err := os.Mkdir(repo, 0755); err != nil {
			t.Fatal(err)
		}
		projecttest.Git(t, repo, "init", "-b", "main", "--template=")
		projecttest.Git(t, repo, "remote", "add", "origin", "https://gitlab.com/caselaw-group/"+filepath.Base(repo)+".git")
		projecttest.WriteFile(t, filepath.Join(repo, "readme"), "base")
		projecttest.Commit(t, repo)
	}
	plan := []bd.PlannedCheck{
		{ID: "R1", Method: "project-regression", Evidence: "Paired baseline and candidate Compose projects. Fresh Hurl regression. One baseline DB is upgraded in place."},
		{ID: "R20", Method: "project-regression", Evidence: "Sender bytes captured"},
		{ID: "R20", Method: "manual", Evidence: "Nx lint, test and test-race for billing-ingest and billing-delivery-worker, plus worker integration."},
		{ID: "AC9", Method: "manual", Evidence: "A local probe run against migrated PostgREST verifies forwarded headers."},
	}
	repo := git.Repo(project)
	base, _ := repo.Head("HEAD")
	projecttest.Git(t, project, "checkout", "-b", "effort")
	projecttest.WriteFile(t, filepath.Join(project, "fixture.hurl"), "test")
	projecttest.Commit(t, project)
	changed, _ := repo.Head("HEAD")
	spec := bd.Bead{Description: "Acceptance IDs: A B C D\nVerify A B | project-paired | Compare responses\nVerify C | manual | A local probe run against migrated PostgREST verifies forwarded headers.\nVerify D | project-worker-integration | Verify delivery against Postgres."}
	raw, _ := json.Marshal(base + "/" + bd.PlanDigest(spec, base) + "/methods")
	spec.Metadata = bd.Meta{bd.ReviewedPlan: raw}
	rows, err := bd.EffectivePlan(spec)
	if err != nil {
		t.Fatal(err)
	}
	b := bd.Bead{Kind: contract.KindCritique, Description: "Queue: @paired:A", Metadata: bd.Meta{"combined_verification": []byte("true")}}
	resolved, err := resolveChecks(repo, b, bd.Bead{}, spec, rows, buildResult{Head: changed, Status: "queue-test"})
	if err != nil || len(resolved.named) != 0 || len(resolved.commands) != 2 || resolved.commands[0][3] != "paired" || !slices.Equal(resolved.commands[1], deliveryWorker("integration")) {
		t.Fatal("wrong typed operation", err, len(resolved.named), len(resolved.commands))
	}
	named, err := legacyChecks(git.Repo(project), projectRepo, "base", plan)
	if err != nil {
		t.Fatal(err)
	}
	v := verification{named: named}
	shared := buildResult{Status: "queue-test", Head: "head", Check: "@worker:R20", Attempt: 1}
	for _, id := range []string{"sibling-1", "sibling-2"} {
		v.commands, err = v.assigned(bd.Bead{ID: id, Kind: contract.KindCritique})
		var y *contract.LocalTestYield
		if err != nil || len(v.commands) != 0 || strings.Contains(v.guidance(nil), shared.Check) || errors.As(v.request(shared, nil), &y) {
			t.Fatal("unassigned shared check", id, err)
		}
	}
	v.commands, err = v.assigned(bd.Bead{Kind: contract.KindCritique, Description: "Queue: @worker:R20"})
	if err != nil || len(v.commands) != 1 || !strings.Contains(v.guidance(nil), shared.Check) {
		t.Fatal("missing targeted repair", err)
	}
	b.Description = ""
	v.commands, err = v.assigned(b)
	if err != nil || len(v.commands) != 4 {
		t.Fatal("combined owner lost or repeated checks", err, len(v.commands))
	}
	for _, name := range []string{"@paired:R1", "@upgrade:R1", "@browse:AC9", "@worker:R20"} {
		report := buildResult{Status: "queue-test", Check: name, Head: "head", Attempt: 1}
		var y *contract.LocalTestYield
		if err := v.request(report, nil); !errors.As(err, &y) {
			t.Fatal(name, err)
		}
		if name == "@worker:R20" {
			if !slices.Equal(y.Argv, deliveryWorker("pacer")) {
				t.Fatal("missing sender proof")
			}
		} else if name == "@browse:AC9" {
			pin, _ := git.Repo(corpus).Head("HEAD")
			if y.Argv[5] != pin || y.Argv[4] != corpus {
				t.Fatal("wrong Corpus revision")
			}
		} else if y.Argv[5] != "base" || slices.Contains(y.Argv, "--skip-regression") {
			t.Fatal(name)
		}
		r := &contract.LocalTestReceipt{Head: report.Head, Results: map[string]contract.CheckReceipt{contract.CommandKey(y.Argv): {ID: "12345678", Attempt: 1}}}
		if err := v.request(buildResult{Status: "verified", Head: "head"}, r); err == nil {
			t.Fatal("failed check accepted")
		}
		if err := v.request(report, r); err == nil || errors.As(err, &y) {
			t.Fatal("unexpected retry")
		}
		report.Attempt, report.Detail = 2, "12345678: restored local fixture image"
		if !errors.As(v.request(report, r), &y) || y.Attempt != 2 {
			t.Fatal("repair retry")
		}
	}
	for _, id := range []string{"@worker:R1", "@paired:R20", "@upgrade:AC9", "@browse:R1", "@paired:R1; id"} {
		var y *contract.LocalTestYield
		if err := v.request(buildResult{Status: "queue-test", Check: id}, nil); err == nil || errors.As(err, &y) {
			t.Fatal(id)
		}
	}
	if checks, err := legacyChecks(git.Repo(corpus), corpusRepo, "base", plan); err != nil || len(checks) != 0 {
		t.Fatal("wrong repository")
	}
	if err := os.Rename(corpus, corpus+".missing"); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyChecks(repo, projectRepo, base, plan); err == nil {
		t.Fatal("lost required Browse runner")
	}
}

func TestNamedManualOnly(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"caselaw-project", "caselaw-corpus"} {
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
		projecttest.Git(t, path, "init", "-b", "main", "--template=")
		projecttest.Git(t, path, "remote", "add", "origin", "https://gitlab.com/caselaw-group/"+name+".git")
		projecttest.WriteFile(t, filepath.Join(path, "readme"), "base")
		projecttest.Commit(t, path)
	}
	project := filepath.Join(dir, "caselaw-project")
	t.Chdir(project)
	projecttest.Git(t, project, "checkout", "-b", "effort/job")
	repo := git.Repo(project)
	head, _ := repo.Head("HEAD")
	b := bd.Bead{ID: "job", Parent: "cp", Kind: contract.KindBuild, Description: "Queue: @browse:AC9"}
	cp := bd.Bead{ID: "cp"}
	spec := bd.Bead{ID: "spec", Labels: []string{"context:caselaw-project"}, Metadata: bd.Meta{}, Description: "Acceptance IDs: AC9\nVerify AC9 | manual | committed probe against migrated PostgREST verifies forwarded headers"}
	review := func() { spec.Metadata[bd.ReviewedPlan], _ = json.Marshal(head + "/" + bd.PlanDigest(spec, head)) }
	review()
	f := bdtest.New(t, b, cp, spec)
	plan, err := bd.EffectivePlan(spec)
	if err != nil {
		t.Fatal(err)
	}
	report := buildResult{Head: head}
	if v, err := resolveChecks(repo, b, cp, spec, plan, report); err != nil || !strings.Contains(v.guidance(nil), "@browse:AC9") {
		t.Fatal("runner unavailable at start", err)
	}
	report.Status = "verified"
	ctx := queuedVerificationCtx{}
	var y *contract.LocalTestYield
	if _, err := enforcePlan(ctx, b, spec.ID, report); !errors.As(err, &y) {
		t.Fatal("skipped assigned verification", err)
	}
	ctx.receipt = contract.LocalTestReceipt{Head: head, Results: map[string]contract.CheckReceipt{contract.CommandKey(y.Argv): {Passed: true, Attempt: 1}}}
	if v, err := enforcePlan(ctx, b, spec.ID, report); v != nil || err != nil {
		t.Fatal("manual receipt became a deferred gate", err)
	}
	adopted := bd.AdoptedPlan{Base: head, Methods: true, Rows: "Acceptance IDs: AC9\nVerify AC9 | project-browse | forwarding probe"}
	adopted.Digest = adopted.DigestFor(cp.ID, spec)
	raw, _ := json.Marshal(adopted)
	updated := cp
	updated.Metadata = bd.Meta{bd.Adoption: raw}
	_, rows, err := bd.CheckpointPlan(updated, spec)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := resolveChecks(repo, b, updated, spec, rows, report); err != nil || v.combined || len(v.commands) != 0 {
		t.Fatal("expected final suite to own the old assignment", err)
	}
	final := b
	final.Kind, final.Metadata = contract.KindCritique, bd.Meta{"combined_verification": []byte("true")}
	if v, err := resolveChecks(repo, final, updated, spec, rows, report); err != nil || !v.combined || len(v.commands) != 1 || !slices.Equal(v.commands[0], y.Argv) {
		t.Fatal("lost adopted assignment", err)
	}
	t.Run("explicit Browse controls on retained HEAD", func(t *testing.T) {
		candidate := b
		candidate.Description = "Queue: @browse-missing-relation:AC9\nQueue: @browse-controls:AC9\nQueue: @browse-probe:AC9"
		v, err := resolveChecks(repo, candidate, updated, spec, rows, buildResult{Head: head, NoChange: &noChangeClaim{}})
		if err != nil || len(v.commands) != 3 {
			t.Fatal("assigned checks missing on retained HEAD", err)
		}
		for _, name := range []string{"browse-missing-relation", "browse-controls", "browse-probe"} {
			q := buildResult{Head: head, Status: "queue-test", Check: "@" + name + ":AC9", Attempt: 1}
			var yielded *contract.LocalTestYield
			if err := v.request(q, nil); !errors.As(err, &yielded) || testqueue.StackName(yielded.Argv) != name {
				t.Fatalf("%s did not yield its fixed operation: %v", name, err)
			}
		}
		projecttest.Git(t, project, "update-ref", git.CutRef(candidate.ID), head)
		t.Cleanup(func() { projecttest.Git(t, project, "update-ref", "-d", git.CutRef(candidate.ID)) })
		unchanged := buildResult{Head: head, Status: "verified", NoChange: &noChangeClaim{}}
		if v, err := resolveChecks(repo, candidate, updated, spec, rows, unchanged); err != nil || !v.combined || len(v.commands) != 3 {
			t.Fatal("sole Build left its explicit Browse work deferred", err)
		}
		candidate.Kind, candidate.Metadata = final.Kind, final.Metadata
		if v, err := resolveChecks(repo, candidate, updated, spec, rows, report); err != nil || len(v.commands) != 3 {
			t.Fatal("final suite duplicated the selected probe", err)
		}
		candidate.Description = "Queue: @browse-controls:AC8"
		if _, err := resolveChecks(repo, candidate, updated, spec, rows, report); err == nil {
			t.Fatal("accepted a control without a reviewed project-browse row")
		}
	})
	deferred := cp
	deferred.Labels = []string{bd.DeferredSuite}
	f.Seed(deferred)
	sibling := b
	sibling.Description = ""
	if v, err := enforcePlan(queuedVerificationCtx{}, sibling, spec.ID, report); err != nil || v == nil || v.combined {
		t.Fatal("manual evidence certified a deferred gate", err)
	}
	if _, err := enforcePlan(queuedVerificationCtx{}, final, spec.ID, report); !errors.As(err, &y) {
		t.Fatal("deferred owner skipped Browse", err)
	}
	if v, err := enforcePlan(ctx, final, spec.ID, report); err != nil || v == nil || !v.combined {
		t.Fatal("owner proof lost", err)
	}
	f.Seed(cp)
	b.Description = "Queue: @browse:AC8"
	if _, err := enforcePlan(ctx, b, spec.ID, report); err == nil {
		t.Fatal("unknown assignment ignored")
	}
	b.Description = ""
	for _, label := range []string{"context:caselaw-project", "context:caselaw-other"} {
		spec.Labels = []string{label}
		review()
		f.Seed(spec)
		if v, err := enforcePlan(queuedVerificationCtx{}, b, spec.ID, report); v != nil || err != nil {
			t.Fatal("unrelated Build inherited another owner's check", err)
		}
	}
	spec.Labels = []string{"context:caselaw-project"}
	cp.Metadata = bd.Meta{}
	a := bd.AdoptedPlan{Base: "old", Rows: "Acceptance IDs: AC9\nVerify AC9 | manual | inspect the report"}
	a.Digest = a.DigestFor(cp.ID, spec)
	cp.Metadata[bd.Adoption], _ = json.Marshal(a)
	f.Seed(cp, spec)
	if _, err := enforcePlan(ctx, b, spec.ID, report); err == nil || !strings.Contains(err.Error(), "verification base") {
		t.Fatal("stale manual plan accepted", err)
	}

	// No automatic SQL or Go job. An explicit failed gate is still pending.
	cp.Metadata = nil
	spec.Labels = []string{"context:caselaw-corpus"}
	spec.Description = "Acceptance IDs: AC9\nVerify AC9 | ci | `make -j check` passes"
	review()
	f.Seed(cp, spec)
	projecttest.Git(t, project, "remote", "set-url", "origin", "https://gitlab.com/"+corpusRepo+".git")
	projecttest.WriteFile(t, filepath.Join(project, "note.md"), "only docs")
	projecttest.Commit(t, project)
	bin := t.TempDir()
	tool := filepath.Join(bin, "python3")
	projecttest.WriteFile(t, tool, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(tool, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	report.Head, _ = repo.Head("HEAD")
	ctx.receipt = contract.LocalTestReceipt{Head: report.Head, Results: map[string]contract.CheckReceipt{contract.CommandKey([]string{"make", "-j", "check"}): {ID: "failed-result", Attempt: 1}}}
	if _, err := enforcePlan(ctx, b, spec.ID, report); err == nil || !strings.Contains(err.Error(), "failed-result") {
		t.Fatal("lost failed check", err)
	}
}
