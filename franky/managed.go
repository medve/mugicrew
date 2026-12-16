package franky

import (
	"context"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/testqueue"
)

// The cut follows this effort through retries. Never use HEAD^ or the
// previous worker's diff. An unknown or rewritten cut costs a larger check.
func effortBase(repo git.Repo, b bd.Bead, base, head string) string {
	cut, err := repo.Head(git.CutRef(b.ID))
	if err != nil || cut == head || !repo.IsAncestor(base, cut) || !repo.IsAncestor(cut, head) || !repo.IsAncestor(cut, git.BranchName("checkpoint", b.Parent)) {
		return base
	}
	return cut
}

type verification struct {
	continuation string
	review       string
	reused       bool
	pending      bool
	named        []namedCheck
	commands     [][]string
	combined     bool
	database     bool
}

const schemaBatch = testqueue.SchemaBatch

// Project owns file mapping. Its supported Bats runner takes files directly.
func projectInputs(files []string) ([][]string, []string) {
	var bats, mapped []string
	for _, file := range files {
		if path.Ext(file) == ".bats" {
			bats = append(bats, file)
		} else {
			mapped = append(mapped, file)
		}
	}
	if len(bats) > 0 {
		return [][]string{append([]string{"scripts/ci/bin/test-shell"}, bats...)}, mapped
	}
	return nil, mapped
}

// Full pgTAP belongs to CI. Keep SQL in the focused and baseline inputs.
func moduleSuite(files []string) []string {
	argv := []string{"tools/dev-helpers/test-run.sh", ".", "--files"}
	for _, file := range files {
		if !strings.HasSuffix(file, ".sql") {
			argv = append(argv, file)
		}
	}
	if len(argv) == 3 {
		return nil
	}
	return append(argv, "--full")
}

// Ask the actual mapper before approving or reusing a module gate. In full
// mode it discards unmapped inputs and can exit zero with no jobs at all.
func hasModuleSuite(repo git.Repo, base string) (bool, error) {
	head, err := repo.Head("HEAD")
	if err != nil || head == base {
		return true, err // no implementation yet
	}
	_, live, err := plannedPaths(repo, base, head)
	if err != nil {
		return false, err
	}
	_, mapped := projectInputs(live)
	argv := moduleSuite(mapped)
	if argv == nil {
		return false, nil
	}
	plan, err := testqueue.PreviewProject(string(repo), argv[1:])
	return err == nil && len(plan.Tests) > 0, err
}

// Ask the fleet's own resolver for manifest ownership and reverse dependencies.
// Never execute the CI commands or infer a smaller scope after a resolver error.
func affectedUnits(repo git.Repo, base string) ([]string, error) {
	common, err := selectionGit(repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	planner := filepath.Join(strings.TrimSpace(common), "..", "..", "caselaw-ci", "scripts", "native", "affected.py")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-B", planner, "--base", base)
	cmd.Dir = string(repo)
	data, err := cmd.Output()
	if err != nil {
		var detail []byte
		if e, ok := err.(*exec.ExitError); ok {
			detail = e.Stderr
		}
		return nil, fmt.Errorf("Corpus affected.py --base %s: %w %.400s", base, err, detail)
	}
	return strings.Fields(string(data)), nil
}

// The native schema unit includes several Go integrations. Only narrow
// a pure module change when Go can resolve the actual test dependencies.
func touchesService(repo git.Repo, paths []string, service string) bool {
	const root = "apps/connect-corpus-image/connect/"
	if service == "prodshape" {
		return !onlyModule(paths)
	}
	if !onlyModule(paths) {
		return true
	}
	pkg := "./" + service
	if service != "historylock" && service != "verifiedciting" {
		pkg += "/integration"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "list", "-mod=vendor", "-deps", "-test", "-f", "{{.Dir}}", pkg)
	cmd.Dir = filepath.Join(string(repo), root)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return true
	}
	dirs := strings.Split(string(out), "\n")
	for _, p := range paths {
		dir, _, _ := strings.Cut(p, "/testdata/")
		if dir == p {
			dir = path.Dir(p)
		}
		// Tests of an imported package are not linked into the consumer.
		if strings.HasSuffix(p, "_test.go") && dir != path.Join(root, pkg) {
			continue
		}
		if slices.Contains(dirs, filepath.Join(string(repo), dir)) {
			return true
		}
	}
	return false
}

func onlyModule(paths []string) bool {
	for _, p := range paths {
		if !strings.HasPrefix(p, "apps/connect-corpus-image/connect/") || (!strings.HasSuffix(p, ".go") && !strings.Contains(p, "/testdata/")) || strings.Contains(p, "/vendor/") {
			return false
		}
	}
	return len(paths) > 0
}

const (
	infraRepo  = "caselaw-group/caselaw-infra-repos"
	manageRepo = "caselaw-group/caselaw-manage"
)

func corpusSQL(p string) bool { return corpusDBPath(p) && strings.HasSuffix(p, ".sql") }

func corpusDatabaseRequired(cp bd.Bead, plan []bd.PlannedCheck, all []string) bool {
	return cp.HasLabel(bd.DeferredCorpus) || slices.ContainsFunc(plan, func(c bd.PlannedCheck) bool { return c.Method == "corpus-db" }) || slices.ContainsFunc(all, corpusSQL)
}

func scopedCommands(repo git.Repo, project string, b, cp bd.Bead, base, head string, plan []bd.PlannedCheck, final bool) (verification, error) {
	var v verification
	from := base
	if !final {
		from = effortBase(repo, b, base, head)
	}
	if project == manageRepo {
		return manageCommands(repo, from, head, plan, final)
	}
	if project == infraRepo {
		// Only the reviewed offline Makefile gate. Never derive argv from plan prose.
		gate := false
		for _, row := range plan {
			switch row.Method {
			case "manual", "ci", "deployed", "project-files":
			case "infra-check":
				if !final {
					return v, nil
				}
				gate = true
			case "project-regression": // Legacy infra Specs.
				if !strings.Contains(row.Evidence, "`make all`") && !strings.HasPrefix(row.Evidence+" ", "make all ") {
					return v, fmt.Errorf("infra regression requires an explicit make all plan")
				}
				gate = true
			default:
				return v, fmt.Errorf("unsupported infra method %s", row.Method)
			}
		}
		if !gate {
			return v, fmt.Errorf("missing infra-check method")
		}
		common, err := git.CommonDirOf(string(repo))
		if err != nil {
			return v, err
		}
		ci := filepath.Join(filepath.Dir(filepath.Dir(common)), "caselaw-ci")
		v.commands = [][]string{{"env", "CASELAW_CI_ROOT=" + ci, "make", "all"}}
		v.combined = true
		return v, nil
	}
	methods := map[string]bool{}
	for _, row := range plan {
		switch row.Method {
		case "manual", "ci", "deployed":
			continue
		}
		if row.Method == "infra-check" || strings.HasPrefix(row.Method, "manage-") || strings.HasPrefix(row.Method, "project-") != (project == projectRepo) {
			return v, fmt.Errorf("verification method %s does not match checkout", row.Method)
		}
		methods[row.Method] = true
	}
	if project == projectRepo && !methods["project-files"] && !methods["project-full"] && !methods["project-regression"] {
		v.combined = final
		return v, nil
	}
	paths, live, err := plannedPaths(repo, from, head)
	if err != nil {
		return v, err
	}
	v.combined = final || from == base
	if project == projectRepo {
		v.commands, live = projectInputs(live)
		if len(live) == 0 {
			if methods["project-regression"] || methods["project-full"] {
				v.combined = false
				if final {
					return v, fmt.Errorf("no inputs for the planned Project helper gate")
				}
			}
			return v, nil
		}
		args := append([]string{"tools/dev-helpers/test-run.sh", ".", "--files"}, live...)
		if methods["project-regression"] {
			if final {
				args = append(args, "--base", base)
			} else {
				v.combined = false
			}
		}
		v.commands = append(v.commands, args)
		if methods["project-full"] {
			if final {
				suite := moduleSuite(live)
				if suite == nil {
					return v, fmt.Errorf("project-full needs a non-SQL module")
				}
				v.commands = append(v.commands, suite)
			} else {
				v.combined = false
			}
		}
		return v, nil
	}
	all, err := repo.PathsBetween(base, head)
	if err != nil {
		return v, err
	}
	// Every local Corpus method runs the same named target regardless of
	// slice size. Reuse an exact-tree pass when no combined gate remains.
	units, err := affectedUnits(repo, from)
	if err != nil {
		return v, err
	}
	v.combined = true
	v.database = corpusDatabaseRequired(cp, plan, all)
	if methods["corpus-connect"] || slices.ContainsFunc(all, corpusConnectPath) {
		if final || slices.Contains(units, "connect") {
			v.commands = append(v.commands, connectCommand())
		} else {
			v.combined = false
		}
	}
	if final && v.database {
		v.commands = append(v.commands, []string{"make", "test-db"})
	} else {
		if v.database {
			v.combined = false
		}
		scope := "-"
		var runs []string
		if slices.ContainsFunc(paths, corpusSQL) {
			scope = from
			runs = append(runs, "--run", "pgtap")
		}
		for _, service := range []string{"historylock", "pacerexec", "reviewcopy", "pacerprep", "prodshape"} {
			if !methods[service] {
				continue
			}
			if final || slices.Contains(units, "schema") && touchesService(repo, paths, service) {
				runs = append(runs, "--run", service)
			} else {
				v.combined = false
			}
		}
		if len(runs) > 0 {
			v.commands = append(v.commands, append([]string{"bash", "-ec", schemaBatch, "schema", scope, head}, runs...))
		}
	}
	if methods["corpus-api"] {
		if final {
			v.commands = append(v.commands, []string{"make", "test-api"})
		} else {
			v.combined = false
		}
	}
	return v, nil
}

func manageCommands(repo git.Repo, from, head string, plan []bd.PlannedCheck, final bool) (verification, error) {
	var v verification
	if err := bd.ValidatePlanMethods("caselaw-manage", plan); err != nil {
		return v, err
	}
	if slices.ContainsFunc(plan, func(row bd.PlannedCheck) bool { return row.Method == "manage-web" }) {
		var specs []string
		if from != head {
			_, files, err := plannedPaths(repo, from, head)
			if err != nil {
				return v, err
			}
			for _, file := range files {
				relative, found := strings.CutPrefix(file, "apps/caselaw-manage-web/")
				if !found || !strings.HasPrefix(relative, "src/") {
					continue
				}
				spec := file
				if !strings.HasSuffix(spec, ".spec.ts") {
					switch ext := path.Ext(file); ext {
					case ".ts", ".html", ".css", ".scss":
						spec = strings.TrimSuffix(file, ext) + ".spec.ts"
						if !repo.PathAt(head, spec) {
							continue
						}
					default:
						continue
					}
				}
				specs = append(specs, "./"+strings.TrimPrefix(spec, "apps/caselaw-manage-web/"))
			}
		}
		if len(specs) > 0 {
			slices.Sort(specs)
			v.commands = append(v.commands, manageWebCommand(slices.Compact(specs)))
		} else if final {
			return v, fmt.Errorf("manage-web has no affected Manage web specs; review a scoped runner or CI proof for the required cases")
		}
	}
	if final && slices.ContainsFunc(plan, func(row bd.PlannedCheck) bool { return row.Method == "manage-validate" }) {
		v.commands = append(v.commands, []string{"env", "-u", "GITLAB_CI", "-u", "E2E", "HURLFMT_REQUIRED=1", "bash", "scripts/validate.sh"})
	}
	v.combined = final
	return v, nil
}

func manageWebCommand(files []string) []string {
	// Validate installs dependencies via the same repository entry point. A
	// focused job may be the first check in a fresh effort checkout.
	const run = `if [ ! -x node_modules/.bin/vitest ]; then bash scripts/install.sh; fi
exec pnpm --fail-if-no-match --filter @caselaw-manage/web test "$@"`
	return append([]string{"bash", "-ec", run, "manage-web"}, files...)
}

// One retry rule for managed checks, diagnostics and explicit commands.
func requestCheck(report buildResult, argv []string, prev contract.CheckReceipt) error {
	if prev.NeedsChange {
		return invalidResult(fmt.Sprintf("a changed test in %s passed on the base. Fix the regression test or its reviewed scope before another run", prev.ID))
	}
	if prev.Passed || prev.Alternate {
		return invalidResult("reuse the completed check on this revision")
	}
	test := contract.LocalTest{Head: report.Head, Argv: argv, Attempt: 1}
	if prev.Attempt > 0 {
		if report.Status != "queue-test" || report.Attempt != prev.Attempt+1 || !contract.RetryExplained(prev.ID, report.Detail) {
			return invalidResult(fmt.Sprintf("check %s requires repair before attempt %d. Include detail with the receipt ID and concrete repair", prev.ID, prev.Attempt+1))
		}
		test.Attempt, test.RetryReason = report.Attempt, report.Detail
	}
	return &contract.LocalTestYield{LocalTest: test}
}

func resultFor(r *contract.LocalTestReceipt, head string, argv []string) contract.CheckReceipt {
	if r != nil && r.Head == head {
		return r.Results[contract.CommandKey(argv)]
	}
	return contract.CheckReceipt{}
}

// CheckResults already applied every usable subset. A remaining command
// may have an older diagnostic receipt that predates its current failure.
func (v verification) outstanding(r *contract.LocalTestReceipt, cmd []string) ([]string, contract.CheckReceipt) {
	c := r.Results[contract.CommandKey(cmd)]
	if len(c.Remaining) == 0 {
		return cmd, c
	}
	cmd = c.Remaining
	prev := r.Results[contract.CommandKey(cmd)]
	return cmd, contract.CheckReceipt{ID: prev.ID, Attempt: prev.Attempt, NeedsChange: prev.NeedsChange}
}

func (v verification) next(report buildResult, r *contract.LocalTestReceipt) error {
	// Use previous failure locations as hints after a repair. Neither a changed
	// head nor a successful diagnostic carries a full proof.
	if r != nil && v.database && v.combined {
		gate := r.Results[contract.CommandKey([]string{"make", "test-db"})]
		if failed := gate.Services; failed != nil && len(failed.Completed) > 0 && len(failed.Remaining) > 0 {
			diag := []string{"bash", "-ec", schemaBatch, "schema", "-", report.Head}
			for _, name := range failed.Remaining {
				diag = append(diag, "--run", name)
			}
			prev := resultFor(r, report.Head, diag)
			if !prev.Passed {
				return requestCheck(report, diag, prev)
			}
		}
		if len(r.Argv) > 6 && r.Argv[2] == schemaBatch && r.Exit != 0 && r.Argv[4] == "-" {
			diag := slices.Clone(r.Argv)
			diag[5] = report.Head
			return requestCheck(report, diag, resultFor(r, report.Head, diag))
		}
	}
	var unmatched *contract.CheckReceipt
	if r == nil || r.Head != report.Head {
		r = &contract.LocalTestReceipt{}
	}
	for _, argv := range v.commands {
		argv, result := v.outstanding(r, argv)
		if !result.Passed && !result.Alternate {
			err := requestCheck(report, argv, result)
			if y, ok := err.(*contract.LocalTestYield); ok && unmatched == nil && report.Status == "queue-test" && report.Check == "@plan" {
				// requestCheck already validated any explicit repair. Its success
				// may continue the plan, but resume never authorizes another retry.
				y.Continuation = v.continuation
			}
			return err
		}
		if len(result.Unmapped) > 0 {
			unmatched = &result
		}
		if report.Status == "verified" {
			for _, file := range result.Unmapped {
				if !slices.ContainsFunc(report.Checks, func(c buildCheck) bool { return c.Name == file && c.Status == "passed" && shortEvidence(c.Evidence) }) {
					return invalidResult("missing separate verification for unmapped file " + file)
				}
			}
		}
	}
	if report.Status == "queue-test" {
		if unmatched != nil {
			return invalidResult(fmt.Sprintf("planned checks exhausted; do not request @plan again. Provide separate checks named by exact path for %d unmapped files in receipt %s. Cite executed checks for Go and Hurl. If blocked, return hold with detail naming the missing proof", len(unmatched.Unmapped), unmatched.ID))
		}
		return invalidResult("planned checks already covered or no local command applies; use the recorded results")
	}
	return nil
}

// Continue only an explicit @plan handoff. The same selector still owns the
// next command. Repairs, incomplete evidence and final judgment need a worker.
func (v verification) resume(r *contract.LocalTestReceipt) *contract.LocalTestYield {
	if r == nil || v.continuation == "" || r.Continuation != v.continuation || r.Exit != 0 || r.Error != "" {
		return nil
	}
	last := r.Results[contract.CommandKey(r.Argv)]
	if last.ID != r.ID || !last.Passed || len(last.Unmapped) != 0 || len(last.Remaining) != 0 {
		return nil
	}
	err := v.next(buildResult{Head: r.Head, Status: "queue-test", Check: "@plan"}, r)
	if y, ok := err.(*contract.LocalTestYield); ok && y.Attempt == 1 && y.Continuation != "" {
		return y
	}
	return nil
}

func (v verification) receiptGuidance(r *contract.LocalTestReceipt) string {
	for _, cmd := range v.commands {
		cmd, c := v.outstanding(r, cmd)
		if c.NeedsChange {
			return fmt.Sprintf("\nA changed test in %s passed on the base. Inspect the comparison, correct the test or report the gap in regression coverage. Do not retry after environment setup.\n", c.ID)
		}
		if c.Attempt == 0 && !c.Passed && !c.Alternate {
			return fmt.Sprintf("\nNext automatic check: %s. Submit @plan attempt 1 for the outstanding scope.\n", cmd[0])
		}
		if !c.Passed && !c.Alternate {
			return fmt.Sprintf("\nCheck %s lacks proof. After repairing the environment request @plan attempt %d with detail naming this receipt and the repair.\n", c.ID, c.Attempt+1)
		}
	}
	return "\nAUTOMATIC QUEUE COMPLETE for this HEAD. Do not submit @plan again. Use named queue checks for outstanding stack evidence. Report remaining per-path evidence or hold.\n"
}

func managedPrompt(plan []bd.PlannedCheck) string {
	var out strings.Builder
	out.WriteString(`
Reviewed verification plan. Submit {"build_result":"queue-test","head":"<commit>","check":"@plan","attempt":1} for remaining local work. The engine chooses the scoped commands. Use @failed only if a focused retry is explicitly offered in the current receipt. On unchanged HEAD the engine keeps passing tests. For a repeat after a real repair, request the next attempt with "detail":"<previous receipt ID>: <what you fixed and how>". For diagnostics use the focused retry when offered or submit a subset of files from a planned Project or Bats command for diagnostics. Use a listed named check instead of @plan for its specific evidence only. Never launch a broad suite, migration or Compose stack directly, including for unmapped files. Use existing same-revision receipts. If a required heavy operation has no listed runner, report the gap. Read each result and address failures. After an observed service failure use @plan for the failed and remaining services. A diagnostic does not replace a mandatory final gate. Keep mandatory per-change tests, manual evidence, CI and deployed checks separate. For each unmapped source in a skip row provide a separate passed checks entry named by the exact file path with actual alternate test or inspection evidence. For Go code and test files cite an executed approved check covering each path. If none is available, report a verification gap. Skipped tests remain pending. Use full_suite.status deferred on intermediate work. Report passed when all cumulative checks have passed. The engine assigns outstanding combined checks once. If there are no local targets, report the applicable evidence directly.
`)
	for len(plan) > 0 {
		first := plan[0]
		plan = plan[1:]
		out.WriteString(first.ID)
		for len(plan) > 0 && plan[0].Method == first.Method && plan[0].Evidence == first.Evidence {
			out.WriteString(" " + plan[0].ID)
			plan = plan[1:]
		}
		fmt.Fprintf(&out, " %s — %s\n", first.Method, first.Evidence)
	}
	return out.String()
}

func noLocalChecks(report buildResult) error {
	if report.Status == "queue-test" {
		return invalidResult("no local command applies to this reviewed plan")
	}
	return nil
}

// Only a subset of an actual planned file list can be a diagnostic.
// A resource classification is never permission to execute a command.
func (v verification) diagnostic(argv []string, r *contract.LocalTestReceipt, head string) bool {
	for _, cmd := range v.commands {
		var prefix int
		switch cmd[0] {
		case "tools/dev-helpers/test-run.sh":
			prefix = 3
		case "scripts/ci/bin/test-shell":
			prefix = 1
		default:
			continue
		}
		if len(argv) <= prefix || len(argv) >= len(cmd) || !slices.Equal(argv[:prefix], cmd[:prefix]) {
			continue
		}
		files := cmd[prefix:]
		if i := slices.IndexFunc(files, func(s string) bool { return strings.HasPrefix(s, "--") }); i >= 0 {
			files = files[:i]
		}
		if len(argv)-prefix >= len(files) {
			continue
		}
		if !slices.ContainsFunc(argv[prefix:], func(s string) bool { return !slices.Contains(files, s) }) {
			// Once the parent command has run, @plan owns its remaining scope.
			return resultFor(r, head, cmd).Attempt == 0
		}
	}
	return false
}

func enforcePlan(ctx contract.Ctx, b bd.Bead, specID string, report buildResult) (*verification, error) {
	if specID == "" || b.Kind == contract.KindConflict {
		return nil, nil
	}
	spec, err := bd.VerificationSpec(specID)
	if err != nil {
		return nil, err
	}
	cp, err := bd.Show(b.Parent)
	if err != nil {
		return nil, err
	}
	if spec.Metadata[bd.ReviewedPlan] == nil && cp.Metadata[bd.Adoption] == nil {
		if bd.NativeContext(spec) {
			return nil, fmt.Errorf("missing reviewed plan for %s", cp.ID)
		}
		return nil, nil
	}
	_, plan, err := bd.CheckpointPlan(cp, spec)
	if err != nil {
		return nil, err
	}
	manualOnly := !bd.HasLocalMethod(plan) && bd.ContextOf(spec) != "caselaw-corpus"
	if manualOnly && cp.Metadata[bd.Adoption] == nil && !strings.Contains(b.Description, "Queue: @") {
		legacy := !bd.ExplicitMethods(cp, spec) && bd.ContextOf(spec) == "caselaw-project"
		if !legacy || !slices.ContainsFunc(plan, browseRow) && !slices.ContainsFunc(plan, workerRow) {
			return nil, noLocalChecks(report)
		}
	}
	repo, err := effortRepo(b.ID)
	if err != nil {
		return nil, err
	}
	v, err := resolveChecks(repo, b, cp, spec, plan, report)
	if err != nil {
		return nil, err
	}
	if manualOnly && len(v.named) > 0 && cp.HasLabel(bd.DeferredSuite) {
		// A sibling's manual evidence cannot satisfy the deferred stack.
		v.combined = bd.CombinedOwner(b)
		manualOnly = false
	}
	noSuite := manualOnly || len(v.commands) == 0 && v.combined && !bd.CombinedOwner(b)
	if noSuite && len(v.named) == 0 {
		return nil, noLocalChecks(report)
	}
	enabled, receipt := localVerification(ctx)
	if !enabled {
		return nil, fmt.Errorf("reviewed local checks require the native queue")
	}
	err = v.request(report, receipt)
	if noSuite {
		// A manual receipt cannot create an automatic suite obligation.
		return nil, err
	}
	return &v, err
}

func resolveChecks(repo git.Repo, b, cp, spec bd.Bead, plan []bd.PlannedCheck, report buildResult) (verification, error) {
	var v verification
	base, err := repo.MergeBase(repo.Mainline(), report.Head)
	if err != nil {
		return v, err
	}
	if cp.Metadata[bd.Adoption] != nil && !bd.Adopted(cp, spec, base) {
		return v, invalidResult("verification base or source changed; review the current plan")
	}
	if err := bd.ValidatePlanMethods(bd.PlanRepo(spec), plan); err != nil {
		return v, err
	}
	planRepo := bd.PlanRepo(spec)
	if !bd.HasLocalMethod(plan) && !bd.NativeContext(spec) && planRepo != "" && planRepo != "caselaw-manage" {
		return v, nil
	}
	project, err := repo.ForgeProject()
	if err != nil || project.Host != "gitlab.com" || project.Path() != projectRepo && project.Path() != corpusRepo && project.Path() != infraRepo && project.Path() != manageRepo {
		return v, fmt.Errorf("unsupported verification repository")
	}
	if planRepo == "caselaw-manage" && project.Path() != manageRepo {
		return v, fmt.Errorf("Manage verification plan does not match checkout")
	}
	if current, err := repo.Head("HEAD"); err != nil || current != report.Head {
		return v, fmt.Errorf("verification requires committed HEAD")
	}
	explicit := bd.ExplicitMethods(cp, spec)
	if spec.Metadata[bd.ReviewedPlan] != nil && cp.Metadata[bd.Adoption] == nil && !bd.Reviewed(spec, base) {
		return v, invalidResult("verification base changed; review the current plan")
	}
	// A reviewed adoption replaces earlier per-Build Queue assignments.
	if !explicit {
		if cp.Metadata[bd.Adoption] != nil || bd.Reviewed(spec, base) {
			v.named, err = legacyChecks(repo, project.Path(), base, plan)
			if err != nil {
				return v, err
			}
			for _, c := range v.named {
				if testqueue.StackName(c.argv) == "browse-probe" {
					if err := pinBrowse(b, c.argv); err != nil {
						return v, err
					}
				}
			}
		}
		v.commands, err = v.assigned(b)
		if err != nil {
			return v, err
		}
	} else if project.Path() == projectRepo {
		v.named, err = assignedBrowse(repo, b, base, plan)
		if err != nil {
			return v, err
		}
		for _, c := range v.named {
			if !v.owns(c) {
				v.commands = append(v.commands, c.argv)
			}
		}
	}
	if !bd.HasLocalMethod(plan) && project.Path() != corpusRepo || report.Status == "queue-test" && strings.Contains(report.Check, ":") {
		if cp.Metadata[bd.Adoption] == nil && bd.Reviewed(spec, base) {
			v.review = bd.SuiteDigest(spec, base)
		}
		return v, nil
	}
	final := bd.CombinedOwner(b)
	if !final {
		cut, err := repo.Head(git.CutRef(b.ID))
		if err == nil && unchangedCritique(repo, b, cut, report.Head) {
			kids, err := bd.ListChildren(cp.ID)
			if err != nil {
				return v, err
			}
			tree, err := repo.Head(report.Head + "^{tree}")
			if err != nil {
				return v, err
			}
			if project.Path() == corpusRepo {
				all, err := repo.PathsBetween(base, report.Head)
				if err != nil {
					return v, err
				}
				v.database = corpusDatabaseRequired(cp, plan, all)
			}
			v.reused, v.pending = bd.UnchangedSuite(cp, spec, kids, base, tree, v.database)
			if v.reused || v.pending {
				return v, nil
			}
		}
		if report.Status == "" || report.NoChange != nil && (!explicit || len(v.named) == 0) {
			return v, nil
		}
		if err == nil && cut == base && (len(v.named) == 0 || explicit) {
			kids, err := bd.ListChildren(b.Parent)
			if err != nil {
				return v, err
			}
			final = !slices.ContainsFunc(kids, func(k bd.Bead) bool {
				return k.ID != b.ID && k.Open() && (k.Kind == contract.KindBuild || k.Kind == contract.KindCritique || k.Kind == contract.KindConflict)
			})
		}
	}
	auto, err := scopedCommands(repo, project.Path(), b, cp, base, report.Head, plan, final)
	if err != nil {
		return v, err
	}
	auto.named = v.named
	auto.commands = append(auto.commands, v.commands...)
	if !final && len(auto.named) > 0 {
		auto.combined = false
	}
	// The final suite owns each explicit operation once, even when several
	// criteria require it. Intermediate slices keep the obligation open.
	for _, method := range []string{"project-paired", "project-upgrade", "project-browse", "project-worker-integration", "corpus-check"} {
		if !slices.ContainsFunc(plan, func(c bd.PlannedCheck) bool { return c.Method == method }) {
			continue
		}
		if !final {
			auto.combined = false
			continue
		}
		cmd, err := operation(repo, method, base)
		if err != nil {
			return v, err
		}
		if method == "project-browse" {
			if err := pinBrowse(b, cmd); err != nil {
				return v, err
			}
		}
		if !slices.ContainsFunc(auto.commands, func(other []string) bool { return slices.Equal(other, cmd) }) {
			auto.commands = append(auto.commands, cmd)
		}
	}
	if cp.Metadata[bd.Adoption] == nil && bd.Reviewed(spec, base) {
		auto.review = bd.SuiteDigest(spec, base)
	}
	if auto.review != "" || cp.Metadata[bd.Adoption] != nil {
		if tip, err := repo.Head(git.BranchName("checkpoint", b.Parent)); err == nil {
			binding := []string{b.ID, b.Parent, report.Head, tip, base, auto.review, string(cp.Metadata[bd.Adoption]), string(spec.Metadata[bd.ReviewedPlan])}
			for _, argv := range auto.commands {
				binding = append(binding, contract.CommandKey(argv))
			}
			auto.continuation = contract.CommandKey(binding)
		}
	}
	return auto, nil
}

func unchangedCritique(repo git.Repo, b bd.Bead, cut, head string) bool {
	if b.Kind != contract.KindCritique || bd.CombinedOwner(b) || cut != head {
		return false
	}
	if _, ok := git.ParseBase(b.Description); ok {
		return false
	}
	if _, ok := git.ParseTip(b.Description); ok {
		return false
	}
	pin, err := repo.Head(git.BranchName("checkpoint", b.Parent))
	return err == nil && pin == head
}
