package testqueue

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/contract"
)

// SubmitLocal previews outside the queue lock, after dispatch has verified
// the owner and clean revision. A no-work receipt never occupies a slot.
func (q Queue) SubmitLocal(r Request, verify func(string) error) (string, error) {
	if err := r.validate(); err != nil {
		return "", err
	}
	i, err := testHelperIndex(r.Argv)
	if err != nil || i < 0 || !caseLawRepo(r.Dir, "caselaw-project") {
		return q.Submit(r)
	}
	reject := func(err error) (string, error) { return q.SubmitRejected(r, Rejection{"project_preview", err.Error()}) }
	if verify == nil {
		return reject(fmt.Errorf("missing Project verification runtime"))
	}
	if err := verify(r.Runtime); err != nil {
		return reject(err)
	}
	if _, err := foreground(r.Argv, r.Dir); err != nil {
		return reject(err)
	}
	if file := r.Argv[i]; filepath.Clean(file) != projectHelper && file != filepath.Join(r.Dir, projectHelper) {
		return reject(fmt.Errorf("use the native Project helper"))
	}
	args := append([]string{"."}, r.Argv[i+2:]...)
	if slices.Contains(args, "--worker") || slices.Contains(args, "--dry-run") {
		return reject(fmt.Errorf("submit the actual check without --worker or --dry-run"))
	}
	p, err := PreviewProject(r.Dir, args)
	if err != nil {
		return reject(err)
	}
	if len(p.Tests) == 0 {
		return q.submit(r, Rejection{"empty_selection", "Project selected no tests. Supply separate evidence for unmapped paths. Baseline and full gates still require runnable tests."}, p)
	}
	return q.submit(r, Rejection{}, p)
}

// ProjectPlan is the native mapper's selection. Printed commands are never
// executed or persisted. Only runner results can supply proof.
type ProjectPlan struct {
	Nx       bool     `json:"nx,omitempty"`
	Tests    []string `json:"tests"`
	Unmapped []string `json:"unmapped,omitempty"`
	Heavy    string   `json:"heavy,omitempty"`
	Shared   bool     `json:"shared,omitempty"`
	Platform bool     `json:"platform_pgtap,omitempty"`
}

const projectHelper = "tools/dev-helpers/test-run.sh"

// PreviewProject runs only the repository helper in the retained checkout.
// Input paths and test IDs are opaque to the scheduler.
func PreviewProject(dir string, args []string) (*ProjectPlan, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, projectHelper, append(slices.Clone(args), "--dry-run")...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("test-run.sh --dry-run: %w", err)
	}
	return parseProjectPlan(args, string(out))
}

func parseProjectPlan(args []string, output string) (*ProjectPlan, error) {
	p := &ProjectPlan{}
	// A zero-test command can mean an *unfiltered* database run. Check
	// every command, including in mixed selections.
	jobStart := -1
	pgtap := false
	for line := range strings.Lines(strings.TrimSpace(output)) {
		row, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "dry-run: ")
		if !ok || row == "" {
			return nil, fmt.Errorf("unexpected Project preview output")
		}
		switch {
		case strings.HasPrefix(row, "  test "):
			id := strings.TrimPrefix(row, "  test ")
			if jobStart < 0 || id == "" || slices.Contains(p.Tests, id) {
				return nil, fmt.Errorf("invalid Project test ID")
			}
			p.Tests = append(p.Tests, id)
		case strings.HasPrefix(row, "skip "):
			file, reason, _ := strings.Cut(row[5:], "  # ")
			if !mappingMiss(args, file, reason) || slices.Contains(p.Unmapped, file) {
				return nil, fmt.Errorf("unresolved Project skip: %.240s", row)
			}
			p.Unmapped = append(p.Unmapped, file)
		case strings.HasPrefix(row, "  (the same command runs at a copy of "):
		case strings.HasPrefix(row, " "):
			return nil, fmt.Errorf("unexpected Project preview row")
		default:
			if jobStart == len(p.Tests) {
				return nil, fmt.Errorf("empty job in Project selection")
			}
			jobStart = len(p.Tests)
			p.Nx = p.Nx || strings.HasPrefix(row, "pnpm nx run ") ||
				strings.HasPrefix(row, "env ") && strings.Contains(row, " pnpm nx run ")
			// Only the single Platform job gets a private Compose namespace.
			// Mixed requests and older previews keep the shared reservation.
			p.Platform = jobStart == 0 && strings.HasPrefix(row, "env ") &&
				strings.HasSuffix(row, " pnpm nx run caselaw-platform-api-db-e2e:test-current-schema")
			switch {
			case strings.HasPrefix(row, "env ") && strings.HasSuffix(row, ":test-current-schema"):
				pgtap, p.Shared = true, true
			case strings.HasPrefix(row, "env "), strings.HasPrefix(row, "bash apps/caselaw-activity-api-db/scripts/smoke.sh"):
				p.Heavy, p.Shared = "database", true
			case strings.HasPrefix(row, "pnpm nx run "):
				target, _, _ := strings.Cut(row[len("pnpm nx run "):], " ")
				if browserTarget.MatchString(target) {
					p.Heavy, p.Shared = "browser", true
				}
			case strings.HasPrefix(row, "node "), strings.HasPrefix(row, "python3 "):
			default: // Docker and opaque scripts can own shared resources.
				p.Shared = true
			}
		}
	}
	if jobStart == len(p.Tests) {
		return nil, fmt.Errorf("empty job in Project selection")
	}
	// The documented focused budget is six tests plus the guard pair.
	if pgtap && len(p.Tests) > 8 {
		p.Heavy = "database"
	}
	if slices.Contains(args, "--full") {
		p.Heavy = "broad_suite"
	}
	return p, nil
}

// Distinguish missing source mappings from broken descriptors, absent files
// and runtime skips. Every mapping miss still needs its own evidence.
func mappingMiss(args []string, file, reason string) bool {
	if !filepath.IsLocal(file) || filepath.Clean(file) != file || !slices.Contains(args, file) {
		return false
	}
	switch reason {
	case "no runner for this file type", "no spec file found for this source file", "no test class found for this source file", "no unit test file found for this file", "no pgTAP file found for this file", "not a pgTAP test or a migration", "no smoke test maps to this file":
		return true
	}
	return false
}

// Parse native rows once, using the single numeric summary as a cross-check.
type projectReport struct {
	summary                                string
	pass, fail, errs, skip                 int
	selected, completed, missing, unmapped []string
}

func readProjectReport(argv []string, log string) (r projectReport, ok bool) {
	summaries := 0
	ok = scanSummary(log, func(line string) {
		if helperResult.MatchString(line) {
			summaries++
			r.summary = line
			return
		}
		row, reason, _ := strings.Cut(line, "  # ")
		fields := strings.Fields(row)
		if len(fields) < 4 {
			return
		}
		name := fields[1]
		switch fields[0] {
		case "pass", "fail", "error":
			r.selected = append(r.selected, name)
			if fields[0] == "pass" {
				r.completed = append(r.completed, name)
			} else {
				r.missing = append(r.missing, name)
			}
		case "skip":
			if len(fields) == 4 && mappingMiss(argv, name, reason) && !slices.Contains(r.unmapped, name) {
				r.unmapped = append(r.unmapped, name)
			}
		}
	})
	if !ok || summaries != 1 {
		return r, false
	}
	n, _ := fmt.Sscanf(r.summary, "test-run: pass=%d fail=%d error=%d skip=%d", &r.pass, &r.fail, &r.errs, &r.skip)
	return r, n == 4 && r.skip == len(r.unmapped) && r.fail+r.errs == len(r.missing)
}

// Only original inputs can become arguments, even when a log names a test.
func (r projectReport) narrower(argv []string, dir string) []string {
	i := helperPrefix(argv)
	start, end, _ := projectFiles(argv[i:], dir)
	files := argv[i+start : i+end]
	if len(r.missing) == 0 || len(r.missing) >= len(files) {
		return nil
	}
	next := slices.Clone(argv[:i+start])
	for _, file := range files {
		if slices.Contains(r.missing, file) {
			next = append(next, file)
		}
	}
	if len(next) != i+start+len(r.missing) {
		return nil
	}
	return append(next, argv[i+end:]...)
}

func FailedFiles(argv []string, dir, log string) []string {
	r, ok := readProjectReport(argv, log)
	if !ok || r.errs != 0 || r.fail == 0 {
		return nil
	}
	return r.narrower(argv, dir)
}

// Project keeps test IDs separate from unmapped source inputs. A verified
// test can be reused only within the same owner, repository, runtime and HEAD.
func projectReceipt(e Entry, previous contract.CheckReceipt, moved bool) contract.CheckReceipt {
	c := contract.CheckReceipt{ID: e.ID, Attempt: e.Attempt}
	full, base := slices.Contains(e.Argv, "--full"), slices.Contains(e.Argv, "--base")
	start, end, _ := projectFiles(e.Argv, e.Dir)
	if p := e.Plan; p != nil && len(p.Tests) == 0 {
		c.Unmapped = p.Unmapped
		c.Alternate = !full && !base && start > 0 && len(p.Unmapped) == end-start
		return c
	}
	if e.Result.Error != "" {
		return c
	}
	r, ok := readProjectReport(e.Argv, e.Result.Log)
	// Legacy receipts predate saved previews. A relocated result still
	// needs a complete set of named pass rows, even for those receipts.
	if !ok || full && r.skip > 0 || (moved || e.Plan != nil) && r.pass != len(r.completed) {
		return c
	}
	if p := e.Plan; p != nil {
		if !slices.Equal(r.unmapped, p.Unmapped) || !slices.Equal(r.selected, p.Tests) {
			return c
		}
		if e.Result.Exit == 1 && r.pass > 0 && !base && !full && start == 3 {
			c.Remaining = r.narrower(e.Argv, e.Dir)
		}
	}
	c.Completed, c.Unmapped = r.completed, r.unmapped
	// Project also reports runner startup errors as fail. Only a changed
	// test passing on the base conclusively rules out an environment retry.
	c.NeedsChange = base && e.Result.Exit > 0 && strings.Contains(r.summary, " base-green=") && !strings.Contains(r.summary, " base-green=0 ")
	if base && (!strings.Contains(r.summary, " base-green=0 base-unproven=0 ") || strings.Contains(r.summary, " base-red=0 ")) {
		// An unavailable baseline on a legacy duplicate does not undo a
		// recorded red comparison. A green comparison or head failure does.
		inconclusive := e.Result.Exit == 3 && r.fail+r.errs == 0 && strings.Contains(r.summary, " base-green=0 ") && r.pass > 0 && r.pass == len(c.Completed)
		if inconclusive && (previous.Passed || previous.Alternate) && slices.Equal(previous.Completed, c.Completed) && slices.Equal(previous.Unmapped, c.Unmapped) {
			return previous
		}
		return c
	}
	if e.Result.Exit == 0 && r.fail+r.errs == 0 {
		c.Passed = r.pass > 0 && r.skip == 0
		c.Alternate = r.skip > 0 && (r.pass > 0 || !base && start > 0 && r.skip == end-start)
	}
	return c
}

func sameTests(got, want []string) bool {
	return len(got) == len(want) && !slices.ContainsFunc(want, func(id string) bool { return !slices.Contains(got, id) })
}
