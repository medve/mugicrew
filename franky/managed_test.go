package franky

import (
	"encoding/json"
	"errors"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPlanCutAndCombined(t *testing.T) {
	dir := t.TempDir()
	repo := git.Repo(dir)
	b := bd.Bead{ID: "job", Parent: "cp", Kind: contract.KindCritique}
	run := func(args ...string) { projecttest.Git(t, dir, args...) }
	add := func(file string) {
		projecttest.WriteFile(t, filepath.Join(dir, file), "change")
		projecttest.Commit(t, dir)
	}
	head := func() string { sha, _ := repo.Head("HEAD"); return sha }
	run("init", "-b", "main", "--template=")
	run("remote", "add", "origin", "https://gitlab.com/caselaw-group/caselaw-project.git")
	add("readme")
	base := head()
	run("checkout", "-b", "checkpoint/cp")
	add("old.ts")
	run("update-ref", git.CutRef("job"), head())
	run("checkout", "-b", "effort/job")
	add("fix.ts")
	add("fix.spec.ts")
	plan := []bd.PlannedCheck{{Method: "project-regression"}, {Method: "project-files"}, {Method: "project-full"}}
	check := func(final bool, plan []bd.PlannedCheck) verification {
		project, err := repo.ForgeProject()
		if err != nil {
			t.Fatal(err)
		}
		v, err := scopedCommands(repo, project.Path(), b, bd.Bead{}, base, head(), plan, final)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := check(false, plan)
	if v.combined || len(v.commands) != 1 || !slices.Equal(v.commands[0], []string{"tools/dev-helpers/test-run.sh", ".", "--files", "fix.spec.ts", "fix.ts"}) {
		t.Fatal(v)
	}
	full := check(true, plan)
	if !full.combined || len(full.commands) != 2 || !slices.Contains(full.commands[0], base) || !slices.Contains(full.commands[0], "old.ts") || !slices.Contains(full.commands[1], "--full") {
		t.Fatal(full)
	}
	projecttest.WriteFile(t, filepath.Join(dir, "apps/service/project.json"), `{"name":"service","targets":{"test":{}}}`)
	add("apps/service/work.go")
	add("apps/service/work_test.go")
	add("scripts/ci/alpha.bats")
	mixed := check(false, plan)
	if len(mixed.commands) != 2 || !slices.Equal(mixed.commands[0], []string{"scripts/ci/bin/test-shell", "scripts/ci/alpha.bats"}) || !slices.Contains(mixed.commands[1], "apps/service/work_test.go") {
		t.Fatal(mixed)
	}
	add("scripts/ci/ci-runtime.bats")
	mixed = check(false, plan)
	if len(mixed.commands) != 2 || !slices.Contains(mixed.commands[0], "scripts/ci/ci-runtime.bats") {
		t.Fatal("missing Bats input")
	}
	run("branch", "-f", "checkpoint/cp", head())
	run("update-ref", git.CutRef("job"), head())
	add("apps/service/fix_test.go")
	if v := check(false, plan); v.combined || len(v.commands) != 1 || !slices.Equal(v.commands[0], []string{"tools/dev-helpers/test-run.sh", ".", "--files", "apps/service/fix_test.go"}) {
		t.Fatal(v)
	}
	run("update-ref", "-d", git.CutRef("job"))
	if !slices.Contains(check(false, plan).commands[1], "old.ts") {
		t.Fatal("unknown cut lost scope")
	}
	add("apps/db/src/V1.sql")
	mixed = check(false, plan)
	if mixed.combined || len(mixed.commands) != 2 || !slices.Contains(mixed.commands[1], "apps/db/src/V1.sql") {
		t.Fatal(mixed)
	}
	full = check(true, plan)
	if len(full.commands) != 3 || !slices.Contains(full.commands[1], "apps/db/src/V1.sql") || slices.Contains(full.commands[2], "apps/db/src/V1.sql") || !slices.Contains(full.commands[2], "--full") {
		t.Fatal(full)
	}
	helper := filepath.Join(dir, "tools/dev-helpers/test-run.sh")
	projecttest.WriteFile(t, helper, "#!/bin/sh\ncase \"$*\" in *sql*) exit 3;; *'--full --dry-run') echo \"$MAPPED\";; *) exit 4;; esac\n")
	if err := os.Chmod(helper, 0755); err != nil {
		t.Fatal(err)
	}
	for _, mapped := range []string{"", "dry-run: pnpm nx run one:test\ndry-run:   test module:one"} {
		t.Setenv("MAPPED", mapped)
		if ok, err := hasModuleSuite(repo, base); err != nil || ok != (mapped != "") {
			t.Fatal("unexpected mapper preview", ok, err)
		}
	}
	run("remote", "set-url", "origin", "https://gitlab.com/caselaw-group/caselaw-corpus.git")
	bin := t.TempDir()
	for tool, script := range map[string]string{"python3": "[ \"$3\" = --base ] || exit 7; printf '%s\\n' schema connect", "go": "printf '%s\\n' \"$PWD/${@: -1}\" | sed 's|/\\./|/|;s|/integration$||'"} {
		f := filepath.Join(bin, tool)
		projecttest.WriteFile(t, f, "#!/bin/bash\n"+script+"\n")
		if err := os.Chmod(f, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	cp := bd.Bead{Labels: []string{bd.DeferredSuite, bd.DeferredCorpus}}
	if gate, err := scopedCommands(repo, corpusRepo, b, cp, base, head(), nil, true); err != nil || !gate.combined || !gate.database || len(gate.commands) != 1 || !slices.Equal(gate.commands[0], []string{"make", "test-db"}) {
		t.Fatal("lost inherited database obligation", gate, err)
	}
	add("apps/caselaw-corpus-api-db/src/V1.sql")
	run("branch", "-f", "checkpoint/cp", head())
	run("update-ref", git.CutRef("job"), head())
	add("apps/connect-corpus-image/connect/pacerprep/fix.go")
	add("apps/connect-corpus-image/connect/pacerprep/testdata/fix.html")
	plan = []bd.PlannedCheck{{Method: "pacerprep"}, {Method: "pacerexec"}, {Method: "pacerprep"}}
	v = check(false, plan)
	if !v.database || v.combined || len(v.commands) != 2 || !slices.Equal(v.commands[0], connectCommand()) || !strings.HasSuffix(strings.Join(v.commands[1], " "), "--run pacerprep") || slices.Contains(v.commands[1], "pacerexec") || slices.Contains(v.commands[1], "pgtap") {
		t.Fatal(v)
	}
	add("apps/caselaw-corpus-api-db/src/V2.sql")
	if v = check(false, plan); len(v.commands) != 2 || !slices.Contains(v.commands[1], "pgtap") {
		t.Fatal(v)
	}
	full = check(true, plan)
	if !full.combined || len(full.commands) != 2 || !slices.Equal(full.commands[1], []string{"make", "test-db"}) {
		t.Fatal(full)
	}
	run("remote", "set-url", "origin", "https://gitlab.com/caselaw-group/caselaw-infra-repos.git")
	infra := []bd.PlannedCheck{{Method: "project-files"}, {Method: "project-regression", Evidence: "`make all` in workspace"}, {Method: "ci"}, {Method: "deployed"}}
	v = check(false, infra)
	if !v.combined || len(v.commands) != 1 || !slices.Equal(v.commands[0], []string{"env", "CASELAW_CI_ROOT=" + filepath.Join(filepath.Dir(dir), "caselaw-ci"), "make", "all"}) {
		t.Fatal(v)
	}
	typed := []bd.PlannedCheck{{Method: "infra-check", Evidence: "Every root validates"}}
	if early, late := check(false, typed), check(true, typed); early.combined || len(early.commands) != 0 || len(late.commands) != 1 || !slices.Equal(late.commands[0], v.commands[0]) {
		t.Fatal(early, late)
	}
	infra[1].Evidence = "make all reports fmt, validate and every root test passing"
	if plain := check(false, infra); len(plain.commands) != 1 || !slices.Equal(plain.commands[0], v.commands[0]) {
		t.Fatal(plain)
	}
	for _, bad := range [][]bd.PlannedCheck{infra[:1], {{Method: "project-regression", Evidence: "make apply"}}, {{Method: "project-regression", Evidence: "make allow"}}, plan} {
		if _, err := scopedCommands(repo, infraRepo, b, bd.Bead{}, base, head(), bad, false); err == nil {
			t.Fatal("unexpected infra plan", bad)
		}
	}
}

func TestDiagnosticScope(t *testing.T) {
	cmd := strings.Fields("tools/dev-helpers/test-run.sh . --files one.ts two.ts --base pinned")
	v := verification{commands: [][]string{cmd, {"scripts/ci/bin/test-shell", "a.bats", "b.bats"}, {"make", "test-db"}}}
	for _, line := range []string{"tools/dev-helpers/test-run.sh . --files two.ts", "scripts/ci/bin/test-shell a.bats"} {
		if !v.diagnostic(strings.Fields(line), nil, "") {
			t.Fatal(line)
		}
	}
	for _, line := range []string{"custom-light", "make test-db", "tools/dev-helpers/test-run.sh . --files unknown.ts", "tools/dev-helpers/test-run.sh . --files --full", "tools/dev-helpers/test-run.sh . --files pinned", "scripts/ci/bin/test-shell other.bats"} {
		if v.diagnostic(strings.Fields(line), nil, "") {
			t.Fatal(line)
		}
	}
	if noLocalChecks(buildResult{Status: "queue-test", Command: []string{"custom-light"}}) == nil {
		t.Fatal("reviewed empty plan leaked a command")
	}
}

func TestRequiredReceipt(t *testing.T) {
	cmd := connectCommand()
	v := verification{commands: [][]string{cmd}}
	report := buildResult{Head: "new", Status: "verified"}
	receipt := &contract.LocalTestReceipt{Head: "old", Results: map[string]contract.CheckReceipt{contract.CommandKey(cmd): {Passed: true}}}
	var yield *contract.LocalTestYield
	if !errors.As(v.next(report, receipt), &yield) {
		t.Fatal("accepted stale result")
	}
	receipt.Head = "new"
	if err := v.next(report, receipt); err != nil {
		t.Fatal(err)
	}
	receipt.Results[contract.CommandKey(cmd)] = contract.CheckReceipt{Passed: true, Unmapped: []string{"fix.go"}}
	if err := v.next(report, receipt); err == nil || errors.As(err, &yield) {
		t.Fatal("unmapped file credited or repeated")
	}
	report.Checks = []buildCheck{{Name: "fix.go", Status: "passed", Evidence: "go test ./... log"}}
	if err := v.next(report, receipt); err != nil {
		t.Fatal(err)
	}
	receipt.Results[contract.CommandKey(cmd)] = contract.CheckReceipt{ID: "mixed", Alternate: true, Unmapped: []string{"fix.go", "wallet.hurl"}}
	if err := v.next(report, receipt); err == nil || !strings.Contains(err.Error(), "wallet.hurl") {
		t.Fatal("missing Hurl verification accepted", err)
	}
	queued := report
	queued.Status = "queue-test"
	if err := v.next(queued, receipt); err == nil || !strings.Contains(err.Error(), "2 unmapped files in receipt mixed") {
		t.Fatal("missing instructions for exhausted plan", err)
	}
	report.Checks = append(report.Checks, buildCheck{Name: "wallet.hurl", Status: "passed", Evidence: "Hurl run on disposable database"})
	if err := v.next(report, receipt); err != nil {
		t.Fatal(err)
	}
	receipt.Results[contract.CommandKey(cmd)] = contract.CheckReceipt{Attempt: 1}
	if err := v.next(report, receipt); err == nil || errors.As(err, &yield) {
		t.Fatal("failed check repeated or credited")
	}
}

func TestSchemaBatchSharesOneBootstrap(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	wrapper := filepath.Join(bin, "python3")
	projecttest.WriteFile(t, wrapper, "#!/bin/sh\n[ \"$1\" = scripts/pgtap_scope/scope.py ] || exit 7\nprintf '%s' \"$SCOPE\"\n")
	if err := os.Chmod(wrapper, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "apps/caselaw-corpus-api-db-e2e"), 0755); err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, filepath.Join(root, "scripts/local/e2e-compose-test.sh"), "printf 'bootstrap %s [%s]\\n' \"$*\" \"${PGTAP_FILES-unfiltered}\"\n")
	for _, scope := range []string{"a.sql\nb.sql", "ALL", ""} {
		cmd := exec.Command("bash", "-ec", schemaBatch, "schema", "base", "head", "--run", "pgtap", "--run", "pacerprep", "--run", "pacerexec")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "SCOPE="+scope, "PGTAP_FILES=stale.sql")
		out, err := cmd.CombinedOutput()
		if scope == "" {
			if err == nil || len(out) != 0 {
				t.Fatal("empty scope widened")
			}
			continue
		}
		want := "a.sql b.sql"
		if scope == "ALL" {
			want = "unfiltered"
		}
		if err != nil || string(out) != "bootstrap --up api-db --run pgtap --run pacerprep --run pacerexec ["+want+"]\n" {
			t.Fatal(string(out), err)
		}
	}
}

func TestFailedServiceDoesNotReplaySQLOrPassFullGate(t *testing.T) {
	full := []string{"make", "test-db"}
	v := verification{commands: [][]string{full}, combined: true, database: true}
	report := buildResult{Status: "queue-test", Head: "tree", Check: "@plan", Attempt: 2}
	r := &contract.LocalTestReceipt{Head: "tree", Results: map[string]contract.CheckReceipt{
		contract.CommandKey(full): {Attempt: 1, Services: &contract.ServiceProgress{Completed: []string{"pgtap", "historylock", "pacerexec", "reviewcopy"}, Remaining: []string{"pacerprep", "prodshape"}}},
	}}
	var y *contract.LocalTestYield
	if !errors.As(v.next(report, r), &y) || y.Attempt != 1 || !slices.Equal(y.Argv[6:], []string{"--run", "pacerprep", "--run", "prodshape"}) {
		t.Fatal(y)
	}
	r.Results[contract.CommandKey(y.Argv)] = contract.CheckReceipt{Passed: true}
	report.Status = "verified"
	if err := v.next(report, r); err == nil || errors.As(err, &y) {
		t.Fatal("diagnostic accepted or automatically replayed", err)
	}
	report.Head = "other"
	if !errors.As(v.next(report, r), &y) || y.Argv[5] != "other" || !slices.Equal(y.Argv[6:], []string{"--run", "pacerprep", "--run", "prodshape"}) {
		t.Fatal("repaired head did not focus first", y)
	}
	fresh := &contract.LocalTestReceipt{Head: "other", Argv: y.Argv, Results: map[string]contract.CheckReceipt{contract.CommandKey(y.Argv): {Passed: true}}}
	if !errors.As(v.next(report, fresh), &y) || !slices.Equal(y.Argv, full) {
		t.Fatal("repaired head missing full proof", y)
	}
}

func TestManagedAlternateReceiptGuidance(t *testing.T) {
	cmd := []string{"tools/dev-helpers/test-run.sh", ".", "--files", "delivery.go"}
	stack := []string{"bash", "stack"}
	v := verification{commands: [][]string{cmd}, named: []namedCheck{{id: "@paired:A", argv: stack}}}
	r := &contract.LocalTestReceipt{ID: "newer", Results: map[string]contract.CheckReceipt{
		contract.CommandKey(cmd):   {ID: "helper", Alternate: true, Unmapped: []string{"delivery.go"}},
		contract.CommandKey(stack): {ID: "pair", Passed: true},
	}}
	if p := v.guidance(r); !strings.Contains(p, `Names: ["delivery.go"]`) || !strings.Contains(p, "Reuse @paired:A from receipt pair") {
		t.Fatal(p)
	}
	v.commands = nil
	if p := v.guidance(r); strings.Contains(p, "Separate proof required") {
		t.Fatal(p)
	}
}

func TestProjectReceiptNextAction(t *testing.T) {
	v := verification{commands: [][]string{{"test"}}}
	r := &contract.LocalTestReceipt{Results: map[string]contract.CheckReceipt{}}
	if !strings.Contains(v.receiptGuidance(r), "attempt 1") {
		t.Fatal("lost pending command")
	}
	key := contract.CommandKey(v.commands[0])
	r.Results[key] = contract.CheckReceipt{Attempt: 1}
	if !strings.Contains(v.receiptGuidance(r), "attempt 2") {
		t.Fatal("lost environment retry")
	}
	r.Results[key] = contract.CheckReceipt{Alternate: true}
	if !strings.Contains(v.receiptGuidance(r), "QUEUE COMPLETE") {
		t.Fatal("queued skipped files again")
	}
}

func TestUnchangedCheckNeedsRepair(t *testing.T) {
	cmd := []string{"make", "test-api"}
	prev := contract.CheckReceipt{ID: strings.Repeat("a", 64), Attempt: 1}
	v := verification{commands: [][]string{cmd}}
	r := &contract.LocalTestReceipt{Head: "same", Results: map[string]contract.CheckReceipt{contract.CommandKey(cmd): prev}}
	report := buildResult{Status: "queue-test", Head: r.Head, Attempt: 2}
	var y *contract.LocalTestYield
	for _, detail := range []string{"", "retry", "aaaaaaaa: retry", "bbbbbbbb: restarted the database"} {
		report.Detail = detail
		if err := v.next(report, r); err == nil || errors.As(err, &y) {
			t.Fatal("replayed unchanged command", detail)
		}
	}
	report.Detail = "aaaaaaaa: restored the local database"
	if !errors.As(v.next(report, r), &y) || y.Attempt != 2 || y.RetryReason != report.Detail {
		t.Fatal(y)
	}
	prev.Passed = true
	r.Results[contract.CommandKey(cmd)] = prev
	if err := v.next(report, r); err == nil || errors.As(err, &y) {
		t.Fatal("repeated passed check", err)
	}
}

func TestStaleDiagnosticDoesNotBlockRepair(t *testing.T) {
	cmd := strings.Fields("tools/dev-helpers/test-run.sh . --files a b")
	subset := strings.Fields("tools/dev-helpers/test-run.sh . --files b")
	v := verification{commands: [][]string{cmd}}
	r := &contract.LocalTestReceipt{Head: "same", Results: map[string]contract.CheckReceipt{
		contract.CommandKey(cmd):    {ID: "parent", Attempt: 1, Completed: []string{"a"}, Remaining: subset},
		contract.CommandKey(subset): {ID: "0123456789", Attempt: 1, Passed: true},
	}}
	if !strings.Contains(v.receiptGuidance(r), "attempt 2") {
		t.Fatal(v.receiptGuidance(r))
	}
	report := buildResult{Status: "queue-test", Head: r.Head, Attempt: 2, Detail: "01234567: repaired the Docker socket"}
	var y *contract.LocalTestYield
	if !errors.As(v.next(report, r), &y) || !slices.Equal(y.Argv, subset) || y.Attempt != 2 {
		t.Fatal(y)
	}
}

func TestFreshCheckoutOnlyInstallsForOutstandingProjectWork(t *testing.T) {
	args := []string{"tools/dev-helpers/test-run.sh", ".", "--files", "wallet.sql", "--base", "base"}
	v := verification{commands: [][]string{args}}
	report := buildResult{Head: "same", Status: "verified"}
	r := &contract.LocalTestReceipt{Head: report.Head, Results: map[string]contract.CheckReceipt{
		contract.CommandKey(args): {Passed: true},
	}}
	if err := v.next(report, r); err != nil || !strings.Contains(v.receiptGuidance(r), "QUEUE COMPLETE") {
		t.Fatal("an already verified helper should not require installation", err)
	}
	args[len(args)-1] = "other-base"
	var y *contract.LocalTestYield
	if !errors.As(v.next(report, r), &y) || !slices.Equal(y.Argv, args) {
		t.Fatal("prepared checkout must run the missing scope", y)
	}
}

func TestEnvironmentRepairCannotRetryConclusiveFailure(t *testing.T) {
	cmd := []string{"tools/dev-helpers/test-run.sh", ".", "--files", "wallet.sql", "--base", "base"}
	v := verification{commands: [][]string{cmd}}
	r := &contract.LocalTestReceipt{Head: "same", Results: map[string]contract.CheckReceipt{contract.CommandKey(cmd): {ID: "01234567", Attempt: 1, NeedsChange: true}}}
	report := buildResult{Head: "same", Status: "queue-test", Check: "@plan", Attempt: 2, Detail: "01234567: reinstalled dependencies on checkout"}
	var y *contract.LocalTestYield
	if err := v.next(report, r); err == nil || errors.As(err, &y) || !strings.Contains(v.receiptGuidance(r), "Do not retry") {
		t.Fatal(err)
	}
	report.Head = "repaired"
	if !errors.As(v.next(report, r), &y) || !slices.Equal(y.Argv, cmd) {
		t.Fatal("changed version cannot start verification")
	}
}

func TestContinuationRequiresCompletePlanReceipt(t *testing.T) {
	first, second := []string{"first"}, []string{"second"}
	v := verification{continuation: "current", commands: [][]string{first, second}}
	key := contract.CommandKey(first)
	r := &contract.LocalTestReceipt{Head: "head", Argv: first, ID: "proof", Results: map[string]contract.CheckReceipt{key: {ID: "proof", Passed: true}}}
	for _, binding := range []string{"", "other"} {
		r.Continuation = binding
		if v.resume(r) != nil {
			t.Fatal("continued without a current plan")
		}
	}
	r.Continuation = "current"
	if y := v.resume(r); y == nil || !slices.Equal(y.Argv, second) {
		t.Fatal(y)
	}
	for _, c := range []contract.CheckReceipt{{ID: "other", Passed: true}, {ID: "proof"}, {ID: "proof", Passed: true, Unmapped: []string{"x"}}, {ID: "proof", Alternate: true}} {
		r.Results[key] = c
		if v.resume(r) != nil {
			t.Fatal("continued on incomplete evidence", c)
		}
	}
}

func TestReviewedRepairContinuation(t *testing.T) {
	first, second := []string{"first"}, []string{"second"}
	v := verification{commands: [][]string{first, second}, continuation: "bound"}
	key := contract.CommandKey(first)
	r := &contract.LocalTestReceipt{Head: "same", Results: map[string]contract.CheckReceipt{key: {ID: "01234567", Attempt: 1}}}
	req := buildResult{Head: r.Head, Status: "queue-test", Check: "@plan", Attempt: 2}
	var y *contract.LocalTestYield
	if errors.As(v.request(req, r), &y) {
		t.Fatal("retry without repair")
	}
	req.Detail = "01234567: restored the missing database fixture"
	if !errors.As(v.request(req, r), &y) || y.Attempt != 2 || y.Continuation != "bound" {
		t.Fatal(y)
	}
	r.Argv, r.ID, r.Continuation = y.Argv, "repaired", y.Continuation
	r.Results[key] = contract.CheckReceipt{ID: r.ID, Attempt: 2, Passed: true}
	if next := v.resume(r); next == nil || next.Attempt != 1 || !slices.Equal(next.Argv, second) {
		t.Fatal(next)
	}
	r.Results[contract.CommandKey(second)] = contract.CheckReceipt{ID: "later", Attempt: 1}
	if v.resume(r) != nil {
		t.Fatal("implicit retry of another failure")
	}
}

func TestVerificationPromptScope(t *testing.T) {
	for _, repo := range []string{"", "caselaw-project", "caselaw-corpus", "caselaw-manage"} {
		p := implementPrompt(promptArgs{VerificationRepo: repo})
		manage := repo == "caselaw-manage"
		if !strings.Contains(p, "Verification scope") || strings.Contains(p, "CaseLaw Project:") != (repo != "caselaw-corpus" && !manage) || strings.Contains(p, "CaseLaw Ingest and Corpus:") != (repo != "caselaw-project" && !manage) || strings.Contains(p, "- Manage:") != (repo == "" || manage) {
			t.Fatal(repo)
		}
		if manage && (!strings.Contains(p, "local-pgtap") || !strings.Contains(p, "review-app Hurl") || !strings.Contains(p, "report\n  that specific verification gap")) {
			t.Fatal("missing Manage local/CI evidence guidance")
		}
	}
	p := managedPrompt([]bd.PlannedCheck{{ID: "AC1", Method: "manual", Evidence: "first observation"}, {ID: "AC2", Method: "manual", Evidence: "first observation"}, {ID: "AC2", Method: "manual", Evidence: "second observation"}})
	if strings.Count(p, "first observation") != 1 || !strings.Contains(p, "AC1 AC2 manual") || !strings.Contains(p, "AC2 manual — second observation") {
		t.Fatal(p)
	}
}

func TestManageVerificationQueue(t *testing.T) {
	dir := t.TempDir()
	repo := git.Repo(dir)
	run := func(args ...string) { projecttest.Git(t, dir, args...) }
	put := func(file string) { projecttest.WriteFile(t, filepath.Join(dir, file), "test input") }
	pin := func() string {
		head, err := repo.Head("HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return head
	}
	run("init", "-b", "main", "--template=")
	run("remote", "add", "origin", "https://gitlab.com/"+manageRepo+".git")
	const web = "apps/caselaw-manage-web/src/app/accounts/"
	put(web + "account-overview.component.spec.ts")
	projecttest.Commit(t, dir)
	base := pin()
	if _, err := manageCommands(repo, base, base, []bd.PlannedCheck{{Method: "manage-web"}}, true); err == nil {
		t.Fatal("accepted empty final web selection")
	}
	run("checkout", "-b", "effort/job")
	put(web + "account-overview.component.ts")
	put(web + "account-pacer-markup.component.spec.ts")
	put("apps/caselaw-manage-web-e2e/src/unrelated.spec.ts")
	projecttest.Commit(t, dir)
	head := pin()
	const manifest = "Acceptance IDs: AC1 AC6 AC8\n"
	spec := bd.Bead{ID: "spec", Labels: []string{"context:caselaw-manage", "repo:caselaw-manage"}, Description: manifest + "Verify AC1 | corpus-db | pgTAP\nVerify AC6 | project-full | unit and browser\nVerify AC8 | project-files | validate"}
	badge := "combined_verification"
	b := bd.Bead{ID: "job", Parent: "cp", Kind: contract.KindCritique, Metadata: bd.Meta{badge: []byte("true")}}
	cp := bd.Bead{ID: "cp"}
	report := buildResult{Head: head, Status: "verified"}
	invalid, err := bd.EffectivePlan(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveChecks(repo, b, cp, spec, invalid, report); err == nil || !strings.Contains(err.Error(), "unavailable for caselaw-manage") {
		t.Fatal("legacy methods could bypass review", err)
	}
	a := bd.AdoptedPlan{Base: base, Methods: true, Rows: manifest + "Verify AC1 | manual | disposable database receipt\nVerify AC1 | ci | test-pg and review-app Hurl\nVerify AC6 | manage-web | affected component specs\nVerify AC6 | ci | browser-e2e\nVerify AC8 | manage-validate | flags off and repository checks"}
	a.Digest = a.DigestFor(cp.ID, spec)
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	cp.Metadata = bd.Meta{bd.Adoption: raw}
	_, plan, err := bd.CheckpointPlan(cp, spec)
	if err != nil {
		t.Fatal(err)
	}
	v, err := resolveChecks(repo, b, cp, spec, plan, report)
	files := []string{"./src/app/accounts/account-overview.component.spec.ts", "./src/app/accounts/account-pacer-markup.component.spec.ts"}
	if err != nil || !v.combined || len(v.commands) != 2 || !slices.Equal(v.commands[0][4:], files) || !slices.Equal(v.commands[1][len(v.commands[1])-2:], []string{"bash", "scripts/validate.sh"}) {
		t.Fatal("missing reviewed Manage commands", v, err)
	}
	var yield *contract.LocalTestYield
	if !errors.As(v.request(report, nil), &yield) || !slices.Equal(yield.Argv, v.commands[0]) {
		t.Fatal("missing component receipt was accepted")
	}
	receipt := &contract.LocalTestReceipt{Head: head, Results: map[string]contract.CheckReceipt{contract.CommandKey(yield.Argv): {Attempt: 1, Passed: true}}}
	if !errors.As(v.request(report, receipt), &yield) || !slices.Equal(yield.Argv, v.commands[1]) {
		t.Fatal("missing combined validation receipt was accepted")
	}
	delete(b.Metadata, badge)
	interim, err := scopedCommands(repo, manageRepo, b, cp, base, head, plan, false)
	if err != nil || interim.combined || len(interim.commands) != 1 {
		t.Fatal("intermediate scope triggered final gate", interim, err)
	}
	manual := []bd.PlannedCheck{{Method: "manual"}, {Method: "ci"}}
	if legacy, err := resolveChecks(repo, b, bd.Bead{}, spec, manual, report); err != nil || len(legacy.commands) != 0 {
		t.Fatal("manual/CI-only Manage plan gained an automatic gate", legacy, err)
	}
	run("remote", "set-url", "origin", "https://gitlab.com/"+projectRepo+".git")
	if _, err := resolveChecks(repo, b, cp, spec, plan, report); err == nil || !strings.Contains(err.Error(), "does not match checkout") {
		t.Fatal("admitted Manage commands in another repository", err)
	}
}
