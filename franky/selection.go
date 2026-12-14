package franky

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
)

// Use the cumulative effort diff, including earlier slices. Never infer coverage
// from the last commit or run scripts from a checkout inside the controller.
func verificationSelection(id string) string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	repo := git.Repo(dir)
	if kids := session.ProbeChildren(dir); len(kids) > 0 {
		if len(kids) != 1 || kids[0].Effort != id {
			return ""
		}
		repo = kids[0].Repo
	}
	return selectionFor(repo, id)
}

func selectionFor(repo git.Repo, id string) string {
	project, err := repo.ForgeProject()
	if err != nil || project.Host != "gitlab.com" {
		return ""
	}
	name := project.Path()
	if name != "caselaw-group/caselaw-corpus" && name != "caselaw-group/caselaw-project" {
		return ""
	}
	if current, err := repo.CurrentEffort(); err != nil || current != id {
		return ""
	}
	head, err := repo.Head("HEAD")
	if err != nil {
		return ""
	}
	base, err := repo.MergeBase(repo.Mainline(), head)
	if err != nil || base == head {
		return ""
	}
	paths, err := repo.PathsBetween(base, head)
	if err != nil || len(paths) == 0 {
		return ""
	}
	hint := ""
	if name == "caselaw-group/caselaw-corpus" {
		onlyConnect := true
		for _, p := range paths {
			if !strings.HasPrefix(p, "apps/connect-corpus-image/connect/") || !strings.HasSuffix(p, ".go") {
				onlyConnect = false
			}
			if strings.HasPrefix(p, "apps/caselaw-corpus-api-db/") || strings.HasPrefix(p, "apps/caselaw-corpus-api-db-e2e/") {
				hint = "For focused SQL feedback use python3 scripts/pgtap_scope/scope.py --base " + base + " --head HEAD. ALL requires full coverage. Never pass an empty filter. Keep mandatory final SQL integration."
			}
		}
		if onlyConnect {
			hint = "Only connect Go files changed. Use bash scripts/test-corpus-go.sh connect and affected integration services. Skip make test-db unless the Spec or an explicit gate requires it."
		}
	} else if len(paths) <= 12 {
		for _, p := range paths {
			if !previewPath.MatchString(p) || len(p) > 180 {
				return ""
			}
		}
		hint = "Preview the repository mapping once if unclear. Include any new test files and check skips. tools/dev-helpers/test-run.sh . --dry-run --files " + strings.Join(paths, " ")
	}
	if hint == "" {
		return ""
	}
	return fmt.Sprintf("\nLocal mainline merge base %s to committed HEAD %s. Recheck scope after edits or rebase. %s\n", base, head, hint)
}

// Keep file names in the suggested shell command literal and bounded.
var previewPath = regexp.MustCompile(`^[a-zA-Z0-9_.][a-zA-Z0-9_./-]*$`)
