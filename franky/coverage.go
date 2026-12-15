package franky

import (
	"fmt"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/session"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A parallel sibling can finish first. Only a hard ordered successor can
// inherit local coverage. Review checks the combined tree even if it disappears.
func downstream(b bd.Bead, kids []bd.Bead) string {
	if b.Kind != contract.KindBuild {
		return ""
	}
	for _, k := range kids {
		if k.Parent == b.Parent && k.ID != b.ID && k.Kind == contract.KindBuild && k.Status == "open" && !bd.Paused(k) && slices.Contains(k.BlockedBy, b.ID) && !slices.Contains(k.CondBlockedBy, b.ID) {
			return k.ID
		}
	}
	return ""
}
func coverageOwner(b bd.Bead, spec string) string {
	if b.Kind != contract.KindBuild || spec == "" {
		return ""
	}
	ids, err := bd.SpecAcceptance(spec)
	if err != nil || len(ids) == 0 {
		return ""
	}
	return coverageSuccessor(b)
}

func coverageSuccessor(b bd.Bead) string {
	if b.Kind != contract.KindBuild {
		return ""
	}
	kids, err := bd.ListChildren(b.Parent)
	if err != nil {
		return ""
	}
	return downstream(b, kids)
}

// Only the named repository methods have executable implementations. Evidence
// text is for review and is never interpolated into an executable command.
func resolvePlannedCheck(b bd.Bead, report buildResult) ([]string, error) {
	if !session.BuildKind(b.Kind) {
		return nil, invalidResult("planned checks require a Build or Critique")
	}
	if report.Check == "@affected" {
		if corpusRepair(b, report.Head) != "" {
			return connectCommand(), nil
		}
		repo, err := effortRepo(b.ID)
		if err != nil {
			return nil, err
		}
		return plannedCommand(repo, report.Check, report.Head)
	}
	spec, _, err := bd.SpecOf(b.Parent)
	if err != nil {
		return nil, err
	}
	_, plan, err := bd.SpecAcceptancePlan(spec)
	if err != nil {
		return nil, err
	}
	for _, row := range plan {
		if row.ID != report.Check {
			continue
		}
		repo, err := effortRepo(b.ID)
		if err != nil {
			return nil, err
		}
		if row.Method == "corpus-connect" && corpusRepair(b, report.Head) != "" {
			return connectCommand(), nil
		}
		cmd, err := plannedCommand(repo, row.Method, report.Head)
		if err != nil {
			return nil, invalidResult("use the documented focused command for this scope: " + err.Error())
		}
		return cmd, nil
	}
	return nil, invalidResult("unknown planned check; read the effective Spec or submit the documented focused command")
}

func planPrompt(plan []bd.PlannedCheck) string {
	if len(plan) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString(`
Verification plan for this Spec. For a matching local check, submit its ID instead of reconstructing a command:
{"build_result":"queue-test","head":"<committed HEAD>","check":"<ID>","attempt":1}
Project checks use the repository file mapper on the cumulative diff (project-regression adds the merge base). corpus-connect runs the connect module. Reserve corpus-db for the required final SQL gate. Run each shared check once and cite the receipt for every criterion it actually proves. Keep manual, ci and deployed checks outside this queue. If a check needs different inputs or only one case failed, use the focused command form. Do not rerun a full suite to diagnose one failure.
`)
	for _, c := range plan {
		fmt.Fprintf(&out, "%s %s — %s\n", c.ID, c.Method, c.Evidence)
	}
	return out.String()
}

// A narrowed retry is diagnostic. Returning the old request for the original
// HEAD can otherwise cycle between a previous failure and a partial pass.
func focusedRetry(owner, head string, receipt *contract.LocalTestReceipt) ([]string, error) {
	if head == receipt.Head {
		return nil, invalidResult("use @failed after committing the repair; for an environment-only retry submit the explicit command and increment its attempt")
	}
	repo, err := effortRepo(owner)
	if err != nil {
		return nil, err
	}
	argv := receipt.FailedCommand
	start := slices.Index(argv, "--files")
	if start < 0 {
		return nil, invalidResult("missing focused files")
	}
	for _, file := range argv[start+1:] {
		if file == "--base" {
			break
		}
		if !filepath.IsLocal(file) {
			return nil, invalidResult("non-local retry path")
		}
		if info, err := os.Lstat(filepath.Join(string(repo), file)); err != nil || !info.Mode().IsRegular() {
			return nil, invalidResult("a failing file moved; use the current repository mapping")
		}
	}
	return argv, nil
}
