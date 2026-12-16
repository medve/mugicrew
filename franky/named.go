package franky

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/testqueue"
)

// Plan prose never becomes shell input. A grouped row offers one operation,
// with the same command identity whichever covered criterion requested it.
type namedCheck struct {
	id, gate string
	argv     []string
}

func browseRow(row bd.PlannedCheck) bool {
	text := strings.ToLower(row.Evidence)
	return row.Method == "manual" && (strings.Contains(text, testqueue.BrowseProbe) ||
		strings.Contains(text, "probe") && strings.Contains(text, "migrated postgrest") && strings.Contains(text, "forwarded headers"))
}

func workerRow(row bd.PlannedCheck) bool {
	text := strings.ToLower(row.Evidence)
	return row.Method == "manual" && strings.Contains(text, "billing-delivery-worker, plus worker integration")
}

func deliveryWorker(scope string) []string {
	return []string{"bash", "-ec", testqueue.WorkerStack, "worker", testqueue.DeliveryWorker, scope}
}

// Legacy assignments are the only exception to final ownership. Resolve
// them once from the reviewed plan.
func (v verification) assigned(b bd.Bead) ([][]string, error) {
	var ids []string
	for line := range strings.SplitSeq(b.Description, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "Queue: @"); ok {
			ids = append(ids, "@"+id)
		}
	}
	// Older verification Critiques identify the missing gate in the title.
	if len(ids) == 0 && b.Kind == contract.KindCritique && !bd.CombinedOwner(b) {
		for _, c := range v.named {
			if c.gate != "" && strings.Contains(b.Title, c.gate) {
				ids = append(ids, c.id)
				break
			}
		}
	}
	if bd.CombinedOwner(b) {
		for _, c := range v.named {
			ids = append(ids, c.id)
		}
	}
	var commands [][]string
	for _, id := range ids {
		i := slices.IndexFunc(v.named, func(c namedCheck) bool { return c.id == id })
		if i < 0 {
			return nil, invalidResult("unavailable check in the reviewed plan: " + id)
		}
		cmd := v.named[i].argv
		if !slices.ContainsFunc(commands, func(p []string) bool { return slices.Equal(p, cmd) }) {
			commands = append(commands, cmd)
		}
	}
	return commands, nil
}

// Translate the old published format here only. New plans never select
// an operation from prose or a title.
func legacyChecks(repo git.Repo, project, base string, plan []bd.PlannedCheck) ([]namedCheck, error) {
	var checks []namedCheck
	for _, row := range plan {
		text := strings.ToLower(row.Evidence)
		var err error
		add := func(method, name, gate string) {
			if err != nil {
				return
			}
			var argv []string
			argv, err = operation(repo, method, base)
			checks = append(checks, namedCheck{"@" + name + ":" + row.ID, gate, argv})
		}
		switch {
		case project == corpusRepo && row.Method == "ci" && strings.Contains(row.Evidence, "`make -j check`"):
			add("corpus-check", "check", "make -j check")
		case project == projectRepo && row.Method == "project-regression":
			paired := strings.Contains(text, "paired baseline and candidate") && strings.Contains(text, "hurl")
			if paired || strings.Contains(text, testqueue.PacerPair) {
				add("project-paired", "paired", "")
			}
			if strings.Contains(text, testqueue.PacerUpgrade) || paired && strings.Contains(text, "upgraded in place") {
				add("project-upgrade", "upgrade", "")
			}
		case project == projectRepo && browseRow(row):
			add("project-browse", "browse", "")
		case project == projectRepo && workerRow(row):
			// The published PACER plan also requires sender byte evidence.
			checks = append(checks, namedCheck{id: "@worker:" + row.ID, argv: deliveryWorker("pacer")})
		}
		if err != nil {
			return nil, err
		}
	}
	return checks, nil
}

// A Build can opt into a fixed Browse variant for a reviewed project-browse
// row. An assignment selects the operation, never arguments from plan prose.
func assignedBrowse(repo git.Repo, b bd.Bead, base string, plan []bd.PlannedCheck) ([]namedCheck, error) {
	var checks []namedCheck
	var browse []string
	for line := range strings.SplitSeq(b.Description, "\n") {
		id, ok := strings.CutPrefix(strings.TrimSpace(line), "Queue: @")
		if !ok {
			continue
		}
		name, row, _ := strings.Cut(id, ":")
		switch name {
		case "browse-probe", "browse-missing-relation", "browse-controls":
		default:
			continue
		}
		if !slices.ContainsFunc(plan, func(check bd.PlannedCheck) bool {
			return check.ID == row && check.Method == "project-browse"
		}) {
			return nil, invalidResult("unavailable check in the reviewed plan: @" + id)
		}
		if slices.ContainsFunc(checks, func(check namedCheck) bool { return check.id == "@"+id }) {
			continue
		}
		var argv []string
		if name == "browse-controls" {
			argv = []string{"bash", "-ec", testqueue.BrowseControls, name, testqueue.BrowseSeed, "placement-and-redaction"}
		} else {
			if browse == nil {
				var err error
				browse, err = operation(repo, "project-browse", base)
				if err != nil {
					return nil, err
				}
				if err := pinBrowse(b, browse); err != nil {
					return nil, err
				}
			}
			argv = slices.Clone(browse)
			if name == "browse-missing-relation" {
				argv[3] = name
			}
		}
		checks = append(checks, namedCheck{id: "@" + id, argv: argv})
	}
	return checks, nil
}

func operation(repo git.Repo, method, base string) ([]string, error) {
	switch method {
	case "corpus-check":
		return []string{"make", "-j", "check"}, nil
	case "project-paired":
		return []string{"bash", "-ec", testqueue.PacerStack, "paired", testqueue.PacerPair, base}, nil
	case "project-upgrade":
		return []string{"bash", "-ec", testqueue.PacerStack, "upgrade", testqueue.PacerUpgrade, base}, nil
	case "project-worker-integration":
		return deliveryWorker("integration"), nil
	case "project-browse":
		common, err := git.CommonDirOf(string(repo))
		if err != nil {
			return nil, err
		}
		corpus := filepath.Join(filepath.Dir(filepath.Dir(common)), "caselaw-corpus")
		source := git.Repo(corpus)
		remote, err := source.ForgeProject()
		if err != nil || remote.Host != "gitlab.com" || remote.Path() != corpusRepo {
			return nil, fmt.Errorf("project-browse requires the Corpus checkout")
		}
		pin, err := source.Head(source.Mainline())
		if err != nil {
			return nil, err
		}
		return []string{"bash", "-ec", testqueue.BrowseStack, "browse", corpus, pin}, nil
	}
	return nil, fmt.Errorf("unsupported operation %s", method)
}

func (v verification) owns(c namedCheck) bool {
	return slices.ContainsFunc(v.commands, func(cmd []string) bool { return slices.Equal(cmd, c.argv) })
}
