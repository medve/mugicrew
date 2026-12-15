package franky

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
)

// Use the cumulative effort diff, including earlier slices. Never infer coverage
// from the last commit or run scripts from a checkout inside the controller.
func verificationSelection(id string) string {
	repo, err := effortRepo(id)
	if err != nil {
		return ""
	}
	return selectionFor(repo, id)
}

func effortRepo(id string) (git.Repo, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	repo := git.Repo(dir)
	if kids := session.ProbeChildren(dir); len(kids) > 0 {
		if len(kids) != 1 || kids[0].Effort != id {
			return "", fmt.Errorf("expected one repository for effort %q", id)
		}
		repo = kids[0].Repo
	}
	if !git.IsRepoRoot(string(repo)) {
		return "", fmt.Errorf("effort %q requires a repository root", id)
	}
	if current, err := repo.CurrentEffort(); err != nil || current != id {
		return "", fmt.Errorf("repository is outside effort %q", id)
	}
	return repo, nil
}

const (
	projectRepo = "caselaw-group/caselaw-project"
	corpusRepo  = "caselaw-group/caselaw-corpus"
)

const mixedConnectAdvice = `The cumulative diff is mixed. Do not submit @affected or corpus-connect. For the connect module only, use queue-test with "command":["bash","scripts/test-corpus-go.sh","connect"]. Verify affected services, other changes and required final gates separately.`

func selectionFor(repo git.Repo, id string) string {
	project, err := repo.ForgeProject()
	if err != nil || project.Host != "gitlab.com" {
		return ""
	}
	name := project.Path()
	if name != corpusRepo && name != projectRepo {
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
	if name == corpusRepo {
		for _, p := range paths {
			if corpusDBPath(p) {
				hint = "For focused SQL feedback use python3 scripts/pgtap_scope/scope.py --base " + base + " --head HEAD. ALL requires full coverage. Never pass an empty filter. Keep mandatory final SQL integration."
			}
		}
		if onlyConnect(paths) {
			hint = "Only connect Go files changed. Use queue-test with @affected for bash scripts/test-corpus-go.sh connect and affected integration services. Skip make test-db unless the Spec or an explicit gate requires it."
		} else if slices.ContainsFunc(paths, corpusConnectPath) {
			hint = strings.TrimSpace(mixedConnectAdvice + " " + hint)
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

func connectCommand() []string { return []string{"bash", "scripts/test-corpus-go.sh", "connect"} }

func corpusConnectPath(p string) bool {
	return strings.HasPrefix(p, "apps/connect-corpus-image/connect/") && strings.HasSuffix(p, ".go")
}

func corpusDBPath(p string) bool {
	return strings.HasPrefix(p, "apps/caselaw-corpus-api-db/") || strings.HasPrefix(p, "apps/caselaw-corpus-api-db-e2e/")
}

// plannedCommand translates a reviewed method into argv for a pinned effort head.
func plannedCommand(repo git.Repo, method, head string) ([]string, error) {
	project, err := repo.ForgeProject()
	if err != nil || project.Host != "gitlab.com" {
		return nil, fmt.Errorf("unknown verification repository")
	}
	// Existing Specs need no migration. Never infer a full gate or a regression base.
	if method == "@affected" {
		switch project.Path() {
		case projectRepo:
			method = "project-files"
		case corpusRepo:
			method = "corpus-connect"
		}
	}
	var repository string
	switch method {
	case "project-files", "project-regression":
		repository = projectRepo
	case "corpus-connect", "corpus-db":
		repository = corpusRepo
	default:
		return nil, fmt.Errorf("unsupported verification method %q", method)
	}
	if project.Path() != repository {
		return nil, fmt.Errorf("verification method %q requires gitlab.com/%s", method, repository)
	}
	current, err := repo.Head("HEAD")
	if err != nil || current != head || head == "" {
		return nil, fmt.Errorf("verification requires the pinned commit at HEAD")
	}
	base, err := repo.MergeBase(repo.Mainline(), head)
	if err != nil || base == head {
		return nil, fmt.Errorf("verification requires changes relative to the mainline merge base")
	}

	paths, live, err := plannedPaths(repo, base, head)
	if err != nil {
		return nil, err
	}
	switch method {
	case "project-files", "project-regression":
		args := append([]string{"tools/dev-helpers/test-run.sh", ".", "--files"}, live...)
		if method == "project-regression" {
			args = append(args, "--base", base)
		}
		return args, nil
	case "corpus-connect":
		if !onlyConnect(paths) {
			if slices.ContainsFunc(paths, corpusConnectPath) {
				return nil, fmt.Errorf("%s", mixedConnectAdvice)
			}
			return nil, fmt.Errorf("corpus-connect requires connect Go changes")
		}
		return connectCommand(), nil
	case "corpus-db":
		for _, p := range live {
			if corpusDBPath(p) && strings.HasSuffix(p, ".sql") {
				makefile, err := selectionGit(repo, "show", head+":Makefile")
				if err != nil || !corpusDBTarget.MatchString(makefile) {
					return nil, fmt.Errorf("corpus-db requires a Makefile test-db target")
				}
				return []string{"make", "test-db"}, nil
			}
		}
	}
	return nil, fmt.Errorf("corpus-db requires changed Corpus database SQL")
}

var corpusDBTarget = regexp.MustCompile(`(?m)^test-db:[^\n]*\n\t\S`)

func plannedPaths(repo git.Repo, base, head string) (paths, live []string, err error) {
	// NUL delimiters preserve literal paths. Disabling rename detection retains
	// both sides of a move for coverage and lets us identify deletion-only diffs.
	out, err := selectionGit(repo, "diff", "--raw", "-z", "--no-renames", base, head, "--")
	if err != nil {
		return nil, nil, fmt.Errorf("read committed verification diff: %w", err)
	}
	records := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i+1 < len(records); i += 2 {
		meta, p := strings.Fields(records[i]), records[i+1]
		if len(meta) != 5 || p == "." || strings.HasPrefix(p, "../") ||
			path.Clean(p) != p || !previewPath.MatchString(p) {
			return nil, nil, fmt.Errorf("committed diff has an unsafe verification path")
		}
		switch meta[1] {
		case "100644", "100755":
			live = append(live, p)
		case "000000": // deleted
		default:
			return nil, nil, fmt.Errorf("committed diff has a non-regular verification path")
		}
		paths = append(paths, p)
	}
	if len(live) == 0 {
		return nil, nil, fmt.Errorf("committed diff has no existing verification files")
	}
	return paths, live, nil
}

func selectionGit(repo git.Repo, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = string(repo)
	out, err := cmd.Output()
	return string(out), err
}

// Keep file names in the suggested shell command literal and bounded.
var previewPath = regexp.MustCompile(`^[a-zA-Z0-9_.][a-zA-Z0-9_./-]*$`)
