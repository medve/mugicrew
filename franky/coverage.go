package franky

import (
	"fmt"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/session"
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
