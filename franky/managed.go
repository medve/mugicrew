package franky

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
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
	commands [][]string
	combined bool
	database bool
}

// One invocation of the owning Compose runner migrates once and shares
// the isolated stack with every selected service until its cleanup trap.
const schemaBatch = `set -eu
unset HOST_PROJECT_PATH PGTAP_FILES PGTAP_TEST_PATHS
if [ "$1" != - ]; then
 scope=$(python3 scripts/pgtap_scope/scope.py --base "$1" --head "$2")
 test -n "$scope"
 if [ "$scope" != ALL ]; then
   export PGTAP_FILES="$(printf '%s' "$scope" | tr '\n' ' ')"
 fi
fi
shift 2
for arg do if [ "$arg" = prodshape ]; then python3 scripts/prod_shape/extract.py; fi; done
cd apps/caselaw-corpus-api-db-e2e
exec bash ../../scripts/local/e2e-compose-test.sh --up api-db "$@"`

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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:], "--dry-run")...)
	cmd.Dir = string(repo)
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("preview project-full: %w", err)
	}
	return strings.Contains(string(out), "dry-run:   test "), nil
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

func commandsFor(repo git.Repo, b bd.Bead, head string, plan []bd.PlannedCheck, final bool) (verification, error) {
	var v verification
	project, err := repo.ForgeProject()
	const infraRepo = "caselaw-group/caselaw-infra-repos"
	if err != nil || project.Host != "gitlab.com" || (project.Path() != projectRepo && project.Path() != corpusRepo && project.Path() != infraRepo) {
		return v, fmt.Errorf("unsupported verification repository")
	}
	if current, err := repo.Head("HEAD"); err != nil || current != head {
		return v, fmt.Errorf("verification requires committed HEAD")
	}
	base, err := repo.MergeBase(repo.Mainline(), head)
	if err != nil {
		return v, err
	}
	from := base
	if !final {
		from = effortBase(repo, b, base, head)
	}
	paths, live, err := plannedPaths(repo, from, head)
	if err != nil {
		return v, err
	}
	if project.Path() == infraRepo {
		// Only the reviewed offline Makefile gate. Never derive argv from plan prose.
		gate := false
		for _, row := range plan {
			switch row.Method {
			case "manual", "ci", "deployed", "project-files":
			case "project-regression":
				if !strings.Contains(row.Evidence, "`make all`") && !strings.HasPrefix(row.Evidence+" ", "make all ") {
					return v, fmt.Errorf("infra regression requires an explicit make all plan")
				}
				gate = true
			default:
				return v, fmt.Errorf("unsupported infra method %s", row.Method)
			}
		}
		if !gate {
			return v, fmt.Errorf("missing infra make all gate")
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
		if strings.HasPrefix(row.Method, "project-") != (project.Path() == projectRepo) {
			return v, fmt.Errorf("verification method %s does not match checkout", row.Method)
		}
		methods[row.Method] = true
	}
	v.combined = final || from == base
	if project.Path() == projectRepo {
		if len(methods) == 0 {
			return v, nil
		}
		v.commands, live = projectInputs(live)
		if needsPlatformNx(string(repo), live) {
			for _, tool := range []string{"pg_prove", "hurl", "kyverno"} {
				if _, err := exec.LookPath(tool); err != nil {
					return v, fmt.Errorf("Project pgTAP requires the devcontainer: %w", err)
				}
			}
			v.commands = append(v.commands, []string{"pnpm", "install", "--frozen-lockfile"})
		}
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
	sql := func(p string) bool { return corpusDBPath(p) && strings.HasSuffix(p, ".sql") }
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
	v.database = methods["corpus-db"] || slices.ContainsFunc(all, sql)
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
		if slices.ContainsFunc(paths, sql) {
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
			prev, ok := r.Results[contract.CommandKey(diag)]
			if r.Head != report.Head || !ok || !prev.Passed {
				if r.Head != report.Head || !ok || report.Status == "queue-test" && report.Attempt == prev.Attempt+1 {
					return &contract.LocalTestYield{LocalTest: contract.LocalTest{Head: report.Head, Argv: diag, Attempt: prev.Attempt + 1}}
				}
				return invalidResult("repair the failed service and request @plan for the remaining services")
			}
		}
		if len(r.Argv) > 6 && r.Argv[2] == schemaBatch && r.Exit != 0 && r.Argv[4] == "-" {
			diag := slices.Clone(r.Argv)
			diag[5] = report.Head
			attempt := 1
			if report.Head == r.Head {
				attempt = r.Attempt + 1
				if report.Status != "queue-test" || report.Attempt != attempt {
					return invalidResult("service diagnostic failed; repair first")
				}
			}
			return &contract.LocalTestYield{LocalTest: contract.LocalTest{Head: report.Head, Argv: diag, Attempt: attempt}}
		}
	}
	var unmatched *contract.CheckReceipt
	for _, argv := range v.commands {
		attempt := 1
		if r != nil && r.Head == report.Head {
			if result, ok := r.Results[contract.CommandKey(argv)]; ok {
				if result.Passed || result.Alternate {
					if result.Alternate && len(result.Unmapped) > 0 {
						unmatched = &result
					}
					if report.Status == "verified" {
						for _, file := range result.Unmapped {
							if !slices.ContainsFunc(report.Checks, func(c buildCheck) bool { return c.Name == file && c.Status == "passed" && shortEvidence(c.Evidence) }) {
								return invalidResult("missing separate verification for unmapped file " + file)
							}
						}
					}
					continue
				}
				if report.Status != "queue-test" || report.Attempt != result.Attempt+1 {
					return invalidResult(fmt.Sprintf("required check %s failed or lacked proof; repair first, then request @plan attempt %d for an environment retry", result.ID, result.Attempt+1))
				}
				attempt = report.Attempt
			}
		}
		return &contract.LocalTestYield{LocalTest: contract.LocalTest{Head: report.Head, Argv: argv, Attempt: attempt}}
	}
	if report.Status == "queue-test" {
		if unmatched != nil {
			return invalidResult(fmt.Sprintf("planned checks exhausted; do not request @plan again. Provide separate checks named by exact path for %d unmapped files in receipt %s. Cite executed checks for Go and Hurl. If blocked, return hold with detail naming the missing proof", len(unmatched.Unmapped), unmatched.ID))
		}
		return invalidResult("planned checks already covered or no local command applies; use the recorded results")
	}
	return nil
}

func needsPlatformNx(dir string, paths []string) bool {
	if !slices.ContainsFunc(paths, func(p string) bool {
		return strings.HasPrefix(p, "apps/caselaw-platform-api-db-e2e/src/") && strings.HasSuffix(p, ".sql")
	}) {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "node_modules", ".bin", "nx"))
	return os.IsNotExist(err)
}

func (v verification) receiptGuidance(r *contract.LocalTestReceipt) string {
	for _, cmd := range v.commands {
		c, ok := r.Results[contract.CommandKey(cmd)]
		if !ok {
			return fmt.Sprintf("\nNext automatic check: %s. Submit @plan attempt 1 for this command.\n", cmd[0])
		}
		if !c.Passed && !c.Alternate {
			return fmt.Sprintf("\nCheck %s lacks proof. After repairing the environment request @plan attempt %d on this HEAD.\n", c.ID, c.Attempt+1)
		}
	}
	return "\nQUEUE COMPLETE for this HEAD. Do not submit queue-test again. No further command is available through @plan, including Go and promtool. Verify alternate evidence directly for skipped paths and finish with build_result verified or hold.\n"
}

func managedPrompt(plan []bd.PlannedCheck) string {
	var out strings.Builder
	out.WriteString(`
Reviewed verification plan. Submit {"build_result":"queue-test","head":"<commit>","check":"@plan","attempt":1} for remaining local work. The engine chooses the scoped commands. Use @failed only if a focused retry is explicitly offered in the current receipt. Otherwise after an environment repair on the same HEAD use @plan with the failed attempt plus one. For diagnostics use the focused retry when offered or submit a subset of files from a planned Project or Bats command for diagnostics. Other requests resolve to the next planned check. Do not launch a broad suite yourself. Read each result and address failures. After an observed service failure use @plan for the failed and remaining services. A diagnostic does not replace a mandatory final gate. Keep mandatory per-change tests, manual evidence, CI and deployed checks separate. For each unmapped source in a skip row provide a separate passed checks entry named by the exact file path with actual alternate test or inspection evidence. For Go code and test files cite an executed approved check covering each path. If none is available, report a verification gap. Skipped tests remain pending. Use full_suite.status deferred on intermediate work. Report passed when all cumulative checks have passed. The engine assigns outstanding combined checks once. If there are no local targets, report the applicable evidence directly.
`)
	for _, row := range plan {
		fmt.Fprintf(&out, "%s %s — %s\n", row.ID, row.Method, row.Evidence)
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
func (v verification) diagnostic(argv []string) bool {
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
			return true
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
	if cp.Metadata[bd.Adoption] != nil {
		repo, err := effortRepo(b.ID)
		if err != nil {
			return nil, err
		}
		base, err := repo.MergeBase(repo.Mainline(), report.Head)
		if err != nil {
			return nil, err
		}
		if !bd.Adopted(cp, spec, base) {
			return nil, invalidResult("verification base or source changed; review the current plan")
		}
	}
	_, plan, err := bd.CheckpointPlan(cp, spec)
	if err != nil {
		return nil, err
	}
	local := slices.ContainsFunc(plan, func(c bd.PlannedCheck) bool {
		return c.Method != "manual" && c.Method != "ci" && c.Method != "deployed"
	})
	if !local && bd.ContextOf(spec) != "caselaw-corpus" {
		return nil, noLocalChecks(report)
	}
	repo, err := effortRepo(b.ID)
	if err != nil {
		return nil, err
	}
	final := bd.CombinedOwner(b)
	if !final && report.NoChange != nil {
		// Integration verifies exact tree identity. Unchanged critiques cannot
		// trigger the cumulative suite or supply its proof.
		return &verification{}, nil
	}
	if !final {
		base, err := repo.MergeBase(repo.Mainline(), report.Head)
		if err != nil {
			return nil, err
		}
		if cut, err := repo.Head(git.CutRef(b.ID)); err == nil && cut == base {
			kids, err := bd.ListChildren(b.Parent)
			if err != nil {
				return nil, err
			}
			final = !slices.ContainsFunc(kids, func(k bd.Bead) bool {
				return k.ID != b.ID && k.Open() && (k.Kind == contract.KindBuild || k.Kind == contract.KindCritique || k.Kind == contract.KindConflict)
			})
		}
	}
	v, err := commandsFor(repo, b, report.Head, plan, final)
	if err != nil {
		return nil, err
	}
	if len(v.commands) == 0 && v.combined && !final {
		return nil, noLocalChecks(report)
	}
	enabled, receipt := localVerification(ctx)
	if !enabled {
		return nil, fmt.Errorf("reviewed local checks require the native queue")
	}
	if report.Status == "queue-test" && (report.Check == "@failed" || v.diagnostic(report.Command)) {
		if receipt != nil && receipt.Head == report.Head && (receipt.Results[contract.CommandKey(report.Command)].Passed || receipt.Results[contract.CommandKey(report.Command)].Alternate) {
			return nil, invalidResult("reuse the completed check on this revision")
		}
		return &v, nil
	}
	return &v, v.next(report, receipt)
}
