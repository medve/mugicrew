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
	manual       bool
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
		if report.Status != "ready" && (report.Status != "queue-test" || report.Attempt != prev.Attempt+1) || !contract.RetryExplained(prev.ID, report.Detail) {
			return invalidResult(fmt.Sprintf("check %s requires repair before attempt %d. Include detail with the receipt ID and concrete repair", prev.ID, prev.Attempt+1))
		}
		test.Attempt, test.RetryReason = prev.Attempt+1, report.Detail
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
	for _, c := range v.named {
		if prev := resultFor(r, report.Head, c.argv); !v.owns(c) && prev.Attempt > 0 && !prev.Passed {
			return invalidResult(fmt.Sprintf("check %s lacks passing evidence for %s", c.id, prev.ID))
		}
	}
	if r == nil || r.Head != report.Head {
		r = &contract.LocalTestReceipt{}
	}
	for _, cmd := range v.commands {
		argv, result := v.outstanding(r, cmd)
		if !result.Passed && !result.Alternate {
			return requestCheck(report, argv, result)
		}
		for _, file := range result.Unmapped {
			if !slices.ContainsFunc(report.Checks, func(c buildCheck) bool { return c.Name == file && c.Status == "passed" && shortEvidence(c.Evidence) }) {
				return invalidResult("missing separate verification for unmapped file " + file)
			}
		}
	}
	return nil
}

func (v verification) binding(line string) string {
	return contract.CommandKey([]string{v.continuation, line})
}

func managedPrompt(plan []bd.PlannedCheck) string {
	var out strings.Builder
	out.WriteString(`
Reviewed verification plan. The controller runs the selected checks on your submitted revision. Include separate evidence for each unmapped file under its exact path. Cite executed checks for Go and Hurl. Never count skipped work as passed.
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

func (a buildAttempt) enforcePlan(ctx contract.Ctx, b bd.Bead, report buildResult) (*verification, error) {
	specID := a.specID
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
	if a.scope != "" && a.scope != verificationScope(b, cp, spec) {
		return nil, invalidResult("task or reviewed plan changed during implementation; review the new scope")
	}
	if spec.Metadata[bd.ReviewedPlan] == nil && cp.Metadata[bd.Adoption] == nil {
		if bd.NativeContext(spec) {
			return nil, fmt.Errorf("missing reviewed plan for %s", cp.ID)
		}
		return nil, nil
	}
	if report.Status == "queue-test" {
		return nil, invalidResult("submit ready with focused evidence; the reviewed plan owns test selection")
	}
	_, plan, err := bd.CheckpointPlan(cp, spec)
	if err != nil {
		return nil, err
	}
	manualOnly := !bd.HasLocalMethod(plan) && bd.ContextOf(spec) != "caselaw-corpus"
	if manualOnly && cp.Metadata[bd.Adoption] == nil && !strings.Contains(b.Description, "Queue: @") {
		legacy := !bd.ExplicitMethods(cp, spec) && bd.ContextOf(spec) == "caselaw-project"
		if !legacy || !slices.ContainsFunc(plan, browseRow) && !slices.ContainsFunc(plan, workerRow) {
			return &verification{manual: true}, nil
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
		return &verification{manual: true}, nil
	}
	enabled, receipt := localVerification(ctx)
	if !enabled {
		return nil, fmt.Errorf("reviewed local checks require the native queue")
	}
	// The repository's failed-file mapping is diagnostic only. Restrict it
	// to the same reviewed command after a code repair.
	if receipt != nil && receipt.Head != report.Head && len(receipt.FailedCommand) > 0 &&
		slices.ContainsFunc(v.commands, func(cmd []string) bool { return slices.Equal(cmd, receipt.Argv) }) {
		if focused, err := focusedRetry(b.ID, report.Head, receipt); err == nil {
			return &v, requestCheck(report, focused, contract.CheckReceipt{})
		}
	}
	v.manual = noSuite
	return &v, v.next(report, receipt)
}

func resolveChecks(repo git.Repo, b, cp, spec bd.Bead, plan []bd.PlannedCheck, report buildResult) (verification, error) {
	v, err := selectChecks(repo, b, cp, spec, plan, report)
	if err != nil || len(v.commands) == 0 {
		return v, err
	}
	// Include named-only assignments and unchanged Critiques. Never carry
	// worker evidence across a different target, plan or command sequence.
	if tip, err := repo.Head(git.BranchName("checkpoint", b.Parent)); err == nil {
		// Deferrals are controller state. MarkDeferred can set them before a
		// contended integration returns to the worker in the same dispatch.
		binding := []string{verificationScope(b, cp, spec), report.Head, tip, v.review,
			fmt.Sprint(v.combined, v.database, v.reused, v.pending, cp.HasLabel(bd.DeferredSuite), cp.HasLabel(bd.DeferredCorpus))}
		for _, argv := range v.commands {
			binding = append(binding, contract.CommandKey(argv))
		}
		v.continuation = contract.CommandKey(binding)
	}
	return v, nil
}

func selectChecks(repo git.Repo, b, cp, spec bd.Bead, plan []bd.PlannedCheck, report buildResult) (verification, error) {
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
	if !bd.HasLocalMethod(plan) && project.Path() != corpusRepo {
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
