package testqueue

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/git"
)

const classifierVersion = 9

// Scheduling is a cost estimate only. Never use it to authorize a command,
// prove coverage, or decide whether two runs own the same resources.
// Look through simple wrappers without evaluating or rewriting shell text.
var (
	browser  = regexp.MustCompile(`\b(playwright|cypress|selenium|webdriver|storybook-test|test-browser|e2e-bdd|web-app-e2e|search-completeness)\b`)
	database = regexp.MustCompile(`\b(test-db|test-api|migrate|migrations?|flyway|liquibase|e2e-compose-test\.sh|pg_restore)\b|/(V[0-9_.]+|R)__[^/ ]+\.sql\b`)
	build    = regexp.MustCompile(`\b(build(-go|-sql|-corpus|-all)?|bundle-all|buildx|docker-compose|compose (up|run))\b`)
	wide     = regexp.MustCompile(`(^| )(--all|--full|affected|test-all|test-corpus-go|check-repository|train-critical)( |$)|\bvalidate\.sh\b|\bmake [^;&|]*\b(check|test|all)( |$)`)
	allGo    = regexp.MustCompile(`\bgo test (.* )?\.\/\.\.\.( |$)`)
)

func words(text string) []string {
	return strings.FieldsFunc(text, func(c rune) bool { return strings.ContainsRune(" \t\n\r\"';&|():,=", c) })
}

func broadNx(args []string) bool {
	if slices.Contains(args, "affected") {
		return true
	}
	if !slices.Contains(args, "run-many") {
		return false
	}
	unscoped := !slices.Contains(args, "-p") && !slices.Contains(args, "--projects")
	return unscoped || slices.Contains(args, "--all") || slices.ContainsFunc(args, func(a string) bool { return strings.ContainsAny(a, "*?") })
}

func classify(r Request) (Class, string) {
	raw := strings.Join(r.Argv, " ")
	args := words(raw)
	text := strings.Join(args, " ")
	beforeGo, _, _ := strings.Cut(text, "go test ")
	switch {
	case browser.MatchString(text):
		return Heavy, "browser"
	case database.MatchString(text):
		return Heavy, "database"
	case build.MatchString(text):
		return Heavy, "build"
	// From a single app directory ./... selects just that module.
	case allGo.MatchString(text) && !strings.Contains(beforeGo, "cd apps/") && !strings.Contains(beforeGo, "-C apps/"):
		return Heavy, "broad_suite"
	case wide.MatchString(text) || broadNx(args) || (strings.Contains(text, "nx ") && slices.Contains(args, "clusters")):
		return Heavy, "broad_suite"
	case strings.Contains(text, "test-corpus-go.sh") && !strings.Contains(text, "test-corpus-go.sh "):
		return Heavy, "broad_suite"
	case strings.Contains(text, "test-current-schema") && !strings.Contains(raw, "PGTAP_TEST_PATHS=/tests/"):
		return Heavy, "database"
	case strings.Contains(text, "-e2e test") && !strings.Contains(text, "test-current-schema"):
		return Heavy, "integration"
	}
	return Light, "default"
}

func (e *Entry) classify() {
	e.Class, e.ClassificationReason = classify(e.Request)
	e.ClassifierVersion = classifierVersion
	e.CommandSignature = commandSignature(e.Argv)
}

// Keep diagnostic labels bounded. Never copy arbitrary arguments or shell text.
func commandSignature(argv []string) string {
	label := SuiteLabel(argv)
	if strings.HasPrefix(label, "nx ") {
		return "nx"
	}
	if label == "shell" || label == "other" {
		if class, why := classify(Request{Argv: argv}); class == Heavy {
			return label + " " + why
		}
		if slices.Contains(argv, "scripts/test-corpus-go.sh") {
			return "test-corpus-go.sh"
		}
	}
	return label
}

func caseLawRepo(dir, name string) bool {
	if !git.IsRepoRoot(dir) {
		return false
	}
	project, err := git.Repo(dir).ForgeProject()
	return err == nil && project.Host == "gitlab.com" && project.Path() == "caselaw-group/"+name
}

func pnpmNx(args []string) ([]string, bool) {
	if len(args) > 0 && args[0] == "exec" {
		args = args[1:]
	}
	if len(args) == 0 || filepath.Base(args[0]) != "nx" {
		return nil, false
	}
	return args[1:], true
}
