package franky

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"

	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
)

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

func connectCommand() []string { return []string{"bash", "scripts/test-corpus-go.sh", "connect"} }

func corpusConnectPath(p string) bool {
	return strings.HasPrefix(p, "apps/connect-corpus-image/connect/") && strings.HasSuffix(p, ".go")
}

func corpusDBPath(p string) bool {
	return strings.HasPrefix(p, "apps/caselaw-corpus-api-db/") || strings.HasPrefix(p, "apps/caselaw-corpus-api-db-e2e/")
}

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

// Keep mapper inputs literal.
var previewPath = regexp.MustCompile(`^[a-zA-Z0-9_.][a-zA-Z0-9_./-]*$`)
