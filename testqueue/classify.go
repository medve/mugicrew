package testqueue

import (
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/git"
)

const classifierVersion = 10

// Only unplanned commands need the fallback. Resource claims are separate.
var database = regexp.MustCompile(`\b(test-db|test-api|migrate|migrations?|flyway|liquibase|e2e-compose-test\.sh|pg_restore)\b`)
var browserTarget = regexp.MustCompile(`\b(playwright|cypress|selenium|webdriver|storybook-test|test-browser|e2e-bdd|web-app-e2e|search-completeness)\b`)
var expensive = regexp.MustCompile(`\b(build(-go|-sql|-corpus|-all)?|bundle-all|buildx|docker-compose|compose (up|run)|validate\.sh|check-repository|train-critical)\b|(^| )(--all|--full|test-all|test-corpus-go)( |$)|\bmake [^;&|]*\b(check|test|all)( |$)`)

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
	switch StackName(r.Argv) {
	case "browse-controls":
		return Light, "unit"
	case "":
	default:
		return Heavy, "database"
	}
	raw := strings.Join(r.Argv, " ")
	args := words(raw)
	text := strings.Join(args, " ")
	if database.MatchString(text) || strings.Contains(text, "test-current-schema") && !strings.Contains(raw, "PGTAP_TEST_PATHS=/tests/") {
		return Heavy, "database"
	}
	before, goTests, goRun := strings.Cut(text, "go test ")
	if browserTarget.MatchString(text) || expensive.MatchString(text) || broadNx(args) || strings.Contains(text, "nx ") && slices.Contains(args, "clusters") ||
		goRun && strings.Contains(" "+goTests+" ", " ./... ") && !strings.Contains(before, "apps/") {
		return Heavy, "broad_suite"
	}
	return Light, "default"
}

func (e *Entry) classify() {
	if e.Plan == nil {
		e.Class, e.ClassificationReason = classify(e.Request)
	} else if e.Plan.Heavy != "" {
		e.Class, e.ClassificationReason = Heavy, e.Plan.Heavy
	} else {
		e.Class, e.ClassificationReason = Light, "project"
	}
	e.ClassifierVersion = classifierVersion
	e.CommandSignature = commandSignature(e.Argv)
}

// Keep diagnostic labels bounded. Never copy arbitrary arguments or shell text.
func commandSignature(argv []string) string {
	label := SuiteLabel(argv)
	if strings.HasPrefix(label, "nx ") {
		return "nx"
	}
	if slices.Contains(argv, "scripts/test-corpus-go.sh") {
		return "test-corpus-go.sh"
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
