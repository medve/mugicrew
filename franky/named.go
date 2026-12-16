package franky

import (
	"encoding/json"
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
// them before generating guidance or accepting a named queue request.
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

func (v verification) request(report buildResult, r *contract.LocalTestReceipt) error {
	for _, c := range v.named {
		prev := resultFor(r, report.Head, c.argv)
		if report.Status == "queue-test" && report.Check == c.id {
			if !v.owns(c) && prev.Attempt == 0 {
				return invalidResult("shared check is deferred to the combined owner")
			}
			return requestCheck(report, c.argv, prev)
		}
		if report.Status == "verified" && prev.Attempt > 0 && !prev.Passed {
			return invalidResult(fmt.Sprintf("check %s lacks passing evidence for %s", c.id, prev.ID))
		}
	}
	if report.Status == "queue-test" {
		if strings.Contains(report.Check, ":") {
			return invalidResult("check is not offered by the reviewed plan")
		}
		if len(v.commands) > 0 && !v.reused && (report.Check == "@failed" || v.diagnostic(report.Command, r, report.Head)) {
			return nil
		}
	}
	return v.next(report, r)
}

func (v verification) guidance(r *contract.LocalTestReceipt) string {
	var out strings.Builder
	if v.pending {
		out.WriteString("\nThis Critique has no changes. The final suite is deferred to the combined owner. Run only assigned checks here. Cite delivery evidence for no_change.\n")
		if len(v.commands) == 0 {
			out.WriteString("Do not request @plan for this unchanged revision.\n")
		}
	} else if v.reused {
		out.WriteString("\nClosed sibling already verified this Checkpoint tree and reviewed plan. Retain that proof. For a verification gap, keep the Critique open, run the outstanding check and return verified with no_change citing a closed delivering sibling or integration commit. Hold if blocked.\n")
	}
	for i, c := range v.named {
		if !v.owns(c) && (r == nil || r.Results[contract.CommandKey(c.argv)].ID == "") {
			continue
		}
		if !slices.ContainsFunc(v.named[:i], func(other namedCheck) bool { return slices.Equal(c.argv, other.argv) }) {
			if r != nil {
				if proof := r.Results[contract.CommandKey(c.argv)]; proof.Passed {
					fmt.Fprintf(&out, "\nReuse %s from receipt %s. Do not request it again.", c.id, proof.ID)
					continue
				}
			}
			fmt.Fprintf(&out, "\nFor this evidence only, use queue-test check %s once for the whole row.", c.id)
		}
	}
	if len(v.commands) > 0 && (r != nil || v.reused || v.pending) {
		if r == nil {
			r = &contract.LocalTestReceipt{}
		}
		for _, cmd := range v.commands {
			if proof := r.Results[contract.CommandKey(cmd)]; proof.Alternate {
				files, _ := json.Marshal(proof.Unmapped)
				fmt.Fprintf(&out, "\nSeparate proof required for skips in receipt %s. Provide one checks entry per exact name with actual evidence, or hold for missing proof. Names: %s\n", proof.ID, files)
			}
		}
		out.WriteString(v.receiptGuidance(r))
	}
	return out.String()
}
