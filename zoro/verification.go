package zoro

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

// Check repository support before slicing or adopting a plan. The method
// chooses the runner. Evidence describes what the reviewer should observe.
func validateMethods(s bd.Bead, plan []bd.PlannedCheck) error {
	repo := bd.PlanRepo(s)
	for _, row := range plan {
		switch row.Method {
		case "manual", "ci", "deployed":
			continue
		}
		want := "caselaw-corpus"
		if strings.HasPrefix(row.Method, "project-") {
			want = "caselaw-project"
		}
		if row.Method == "infra-check" {
			want = "caselaw-infra-repos"
		}
		if repo != "" && repo != want {
			return fmt.Errorf("verification method %s is unavailable for %s", row.Method, repo)
		}
	}
	return nil
}

func methodGuidance(s bd.Bead, full bool) string {
	var methods, scope string
	switch bd.PlanRepo(s) {
	case "caselaw-corpus":
		methods = "corpus-check, corpus-connect, corpus-db, corpus-api, historylock, pacerexec, reviewcopy, pacerprep, prodshape"
		scope = "Use corpus-check for the local repository check. Use corpus-db for the final database gate on SQL changes. Name the affected integration services separately for focused work."
	case "caselaw-infra-repos":
		methods, scope = "infra-check", "Use infra-check for offline validation of all roots."
	case "caselaw-project":
		methods = "project-files, project-regression, project-paired, project-upgrade, project-browse, project-worker-integration"
		scope = "Use project-paired for PACER paired HTTP, project-upgrade for its in-place upgrade and project-browse for the forwarding probe only when required. Use project-worker-integration only for the Billing delivery worker test-integration target. Use project-files for affected files including SQL. Use project-regression for required red-on-base evidence. The helper cannot run Go. Retain each remaining Go check under manual with executed evidence from an authorized runner, or ci for CI-owned checks. Require the owner and outcome."
		if full {
			methods += ", project-full"
			scope += " Use project-full only for a required module suite supported by the helper outside SQL and Go."
		}
	case "":
		return "Use the Spec template methods supported by the target repository."
	default:
		return "Use manual, ci or deployed with an explicit owner and outcome."
	}
	return "The only allowed method names are " + methods + ", manual, ci, deployed. " + scope
}

func feedbackPrefix(s bd.Bead, base string) string {
	return "Verification feedback " + bd.PlanDigest(s, base) + ": "
}

func withFeedback(id string, s bd.Bead, base, source string) (string, error) {
	prefix := feedbackPrefix(s, base)
	notes, err := bd.Comments(id)
	if err != nil {
		return "", err
	}
	for i := len(notes) - 1; i >= 0; i-- {
		if feedback, ok := strings.CutPrefix(notes[i].Text, prefix); ok {
			source += "\nPrevious rejection to address (advisory only): " + feedback
			break
		}
	}
	return source, nil
}

// Review the frozen input before any slice can be published, including
// recovery with existing drafts. A new session cannot inherit author context.
func reviewPlan(ctx contract.Ctx, s bd.Bead, base string) error {
	plan, err := bd.ParsePlan(s.Description, true)
	if err != nil {
		return err
	}
	if bd.Reviewed(s, base) {
		return nil
	}
	digest := bd.PlanDigest(s, base)
	pass := "PLAN APPROVED " + digest
	prompt := fmt.Sprintf(`Independently review verification for Spec %s against base %s. Read its source decisions and repository targets. Verify every criterion has an observable outcome, scoped checks for each change and the necessary combined gates. Check regression inputs, database integration, UI evidence and manual or CI owners where applicable. Reject incompatible methods, missing checks, or unjustified broad runs. Do not edit anything. Return exactly %s on approval. For test-plan defects only, return a corrected complete set of Verify rows from the Spec template, one per line. For requirements or authority conflicts return the exact blocker.

%s

%s Keep shell commands out of evidence. For obligations owned by another repository use manual, ci or deployed with the owner and expected outcome.
Assess the plan as a whole. Request changes only for material omissions, conflicts or incorrect checks, not phrasing. Each ID and method pair can require several observations; all are mandatory. Reject contradictory obligations.
Output protocol: return only the approval line, only the complete corrected Verify rows, or only the blocker. For corrections start each line with Verify followed by criterion IDs, | method | and evidence. No preamble, headings, bullets, fences or closing text. Never mix a blocker with proposed rows.`, s.ID, base, pass, s.Description, methodGuidance(s, true))
	prompt, err = withFeedback(s.ID, s, base, prompt)
	if err != nil {
		return err
	}
	answer, err := readPlan(ctx, s.ID, contexts.Focus(prompt, s))
	if err != nil {
		return err
	}
	if answer != pass {
		return correctPlan(s, base, answer)
	}
	if err := validateMethods(s, plan); err != nil {
		return err
	}
	return bd.SetMetadataUnder(s.ID, bd.ReviewedPlan, base+"/"+digest+"/methods", bd.UnderClaim(s.ID))
}

func readPlan(ctx contract.Ctx, id, prompt string) (string, error) {
	inv, err := contract.NewInvocation(id, prompt)
	if err != nil {
		return "", err
	}
	inv.ReadOnly = true
	res, err := ctx.Harness().Run(ctx, inv)
	if err != nil {
		return "", err
	}
	if res.Exit != 0 || res.Signal != "" || res.Summary.IsError {
		return "", fmt.Errorf("verification planning did not complete for %s", id)
	}
	return strings.TrimSpace(res.Output), nil
}

// Adopt an older published Spec in its next native effort. Do not reopen or
// rewrite the Spec. The planner and the reviewer run in separate fresh sessions.
func Adopt(ctx contract.Ctx, b, cp, s bd.Bead, base string, repo git.Repo, full bool) (bd.Bead, error) {
	err := git.WithPlanLock(cp.ID, func() error {
		current, err := bd.Show(cp.ID)
		if err != nil {
			return err
		}
		fresh, err := bd.VerificationSpec(s.ID)
		if err != nil {
			return err
		}
		now, err := repo.MergeBase(repo.Mainline(), "HEAD")
		if err != nil {
			return err
		}
		if !current.Open() || bd.Paused(current) || fresh.Open() || now != base || bd.PlanDigest(fresh, base) != bd.PlanDigest(s, base) {
			return fmt.Errorf("verification input changed for %s", cp.ID)
		}
		var keep []string
		if bd.Adopted(current, fresh, base) {
			ids, plan, err := bd.CheckpointPlan(current, fresh)
			if err != nil || full || !slices.ContainsFunc(plan, func(c bd.PlannedCheck) bool { return c.Method == "project-full" }) {
				return err
			}
			keep = ids
		}
		return propose(ctx, b, current, fresh, base, full, keep)
	})
	if err != nil {
		return cp, err
	}
	return bd.Show(cp.ID)
}

func propose(ctx contract.Ctx, b, cp, s bd.Bead, base string, full bool, keep []string) error {
	scope := methodGuidance(s, full)
	if len(keep) > 0 {
		scope += " The previous project-full preview produced no jobs. Replace only project-full with the authorized method for the same checks. Keep all other ID and method pairs and all outcomes. Preserve these IDs in order: " + strings.Join(keep, " ") + "\nPrior obligations: " + string(cp.Metadata[bd.Adoption])
	}
	source := contexts.Focus(fmt.Sprintf("Checkpoint %s, base %s. Your checkout is the nested directory %s/ under this workspace. Read its test rules and linked changes. Preserve every criterion and gate. No edits or tests. %s\nSpec %s: %s\n%s", cp.ID, base, bd.PlanRepo(s), scope, s.ID, s.Title, s.Description), s)
	source, err := withFeedback(cp.ID, s, base, source)
	if err != nil {
		return err
	}
	reject := func(problem error) error {
		return errors.Join(problem, bd.AddComment(cp.ID, feedbackPrefix(s, base)+fmt.Sprintf("%.1600s", problem.Error())))
	}
	rows, err := readPlan(ctx, b.ID, source+`

Prepare the verification portion for remaining work. Use existing IDs in order or assign IDs to the existing criteria if absent. Use one exact method token per row. Group IDs sharing the same check. Combine outcomes for a given ID and method in one row. Include the affected integration services in the outcomes. Reserve broad checks for the final gate. Return ONLY plain text rows in this format, without commentary, headings or Markdown:
Acceptance IDs: A B
Verify A B | manual | Describe the observable outcome here`)
	if err != nil {
		return err
	}
	plan, err := bd.AdoptionRows(s, rows)
	if err != nil {
		return reject(err)
	}
	if len(keep) > 0 {
		if ids, _ := bd.AcceptanceIDs(rows); !slices.Equal(ids, keep) {
			return reject(errors.New("preserve all prior acceptance IDs in order"))
		}
		_, prior, err := bd.CheckpointPlan(cp, s)
		if err != nil {
			return err
		}
		for _, old := range prior {
			if old.Method != "project-full" && !slices.ContainsFunc(plan, func(c bd.PlannedCheck) bool {
				return c.ID == old.ID && c.Method == old.Method
			}) {
				return reject(fmt.Errorf("restore required check %s/%s", old.ID, old.Method))
			}
		}
	}
	if err := validateMethods(s, plan); err != nil {
		return reject(err)
	}
	for _, row := range plan {
		if row.Method == "project-full" && !full {
			return reject(errors.New("project-full has no mapped module. Preserve the required checks with an authorized runner and named owner"))
		}
	}
	a := bd.AdoptedPlan{Base: base, Rows: rows, Methods: true}
	a.Digest = a.DigestFor(cp.ID, s)
	pass := "PLAN APPROVED " + a.Digest
	verdict, err := readPlan(ctx, b.ID, source+"\nIndependently check these proposed rows against every requirement and repository gate. Reject conflicting outcomes, broad intermediate runs, missing integration, regression or final checks and changes to scope. Return exactly "+pass+" if complete, otherwise one concrete blocker.\n"+rows)
	if err != nil {
		return err
	}
	if verdict != pass {
		return reject(fmt.Errorf("verification plan rejected for %s: %.1500s", cp.ID, verdict))
	}
	// Only the compare and write hold the global land lock.
	return bd.WithLandLock(func(lock bd.Serializer) error {
		fresh, err := bd.VerificationSpec(s.ID)
		if err != nil {
			return err
		}
		if a.DigestFor(cp.ID, fresh) != a.Digest || fresh.Open() {
			return fmt.Errorf("Spec changed during review of %s", cp.ID)
		}
		current, err := bd.Show(cp.ID)
		if err != nil {
			return err
		}
		if !current.Open() || bd.Paused(current) {
			return fmt.Errorf("checkpoint %s no longer active", cp.ID)
		}
		if string(current.Metadata[bd.Adoption]) != string(cp.Metadata[bd.Adoption]) {
			return fmt.Errorf("concurrent plan update on %s", cp.ID)
		}
		// A no-op Critique may close itself without returning a build result.
		// Establish the obligation before the first such session can start.
		if err := bd.MarkDeferred(cp.ID, false); err != nil {
			return err
		}
		return bd.SetMetadataUnder(cp.ID, bd.Adoption, a, lock)
	})
}

// Keep every obligation for overlapping IDs without extending it to the other
// IDs in a shared row. The resulting proposal still needs independent review.
func correctionRows(s bd.Bead, rows string) (string, error) {
	ids, err := bd.AcceptanceIDs(s.Description)
	if err != nil {
		return "", err
	}
	body := "Acceptance IDs: " + strings.Join(ids, " ") + "\n" + rows
	if _, err := bd.ParsePlan(body, true); err == nil {
		return rows, nil
	}
	checks, err := bd.AdoptionRows(s, body)
	if err != nil {
		return "", err
	}
	var lines []string
	index := map[string]int{}
	for _, c := range checks {
		key := c.ID + " | " + c.Method
		if i, ok := index[key]; ok {
			lines[i] += " AND " + c.Evidence
		} else {
			index[key] = len(lines)
			lines = append(lines, "Verify "+key+" | "+c.Evidence)
		}
	}
	return strings.Join(lines, "\n"), nil
}

var errPlanCorrected = errors.New("corrected plan requires fresh review")

// A proposed correction is never its own approval. Preserve approved scope
// and human-authored fast lanes. One rewrite, then a fresh review on re-entry.
func correctPlan(s bd.Bead, base, proposal string) error {
	reject := func(why string) error {
		problem := fmt.Errorf("verification plan changes required for %s: %.1500s", s.ID, why)
		return errors.Join(problem, bd.AddComment(s.ID, feedbackPrefix(s, base)+problem.Error()))
	}
	if proposal == "" || s.Metadata["plan_correction"] != nil {
		return reject(proposal)
	}
	// A reviewer may explain defects before giving the complete replacement.
	// Keep that explanation in the comment. Never treat it as an approval.
	var rows []string
	for _, line := range strings.Split(proposal, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "Verify ") || !strings.Contains(line, "|") {
			if len(rows) == 0 && !strings.Contains(line, "|") {
				continue
			}
			return reject(fmt.Sprintf("expected one Verify row per line, got %.200s", line))
		}
		rows = append(rows, line)
	}
	if len(rows) == 0 {
		return reject(proposal)
	}
	correction, err := correctionRows(s, strings.Join(rows, "\n"))
	if err != nil {
		return reject(err.Error())
	}
	if _, chart, err := bd.CausedBy(s.ID, contract.KindChart); err != nil {
		return err
	} else if !chart {
		return reject("Only a Chart-owned Spec can be corrected automatically. " + proposal)
	}
	var body []string
	inserted := false
	for _, line := range strings.Split(s.Description, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Verify ") {
			if !inserted {
				body = append(body, correction)
				inserted = true
			}
		} else {
			body = append(body, line)
		}
	}
	updated := strings.Join(body, "\n")
	if !inserted {
		updated += "\n" + correction
	}
	checks, err := bd.ParsePlan(updated, true)
	if err != nil {
		return reject(err.Error())
	}
	if err := validateMethods(s, checks); err != nil {
		return reject(err.Error())
	}
	if updated == s.Description {
		return reject("The proposed correction is identical to the existing plan. Give the material blocker or approve if complete.")
	}
	current, err := bd.Show(s.ID)
	if err != nil {
		return err
	}
	if !current.Open() || current.Description != s.Description {
		return fmt.Errorf("Spec %s changed during correction", s.ID)
	}
	if err := bd.AddComment(s.ID, fmt.Sprintf("Proposed verification correction for independent review: %.1500s", proposal)); err != nil {
		return err
	}
	if err := bd.SetMetadataUnder(s.ID, "plan_correction", true, bd.UnderClaim(s.ID)); err != nil {
		return err
	}
	if err := bd.SetDescription(s.ID, updated, bd.UnderClaim(s.ID)); err != nil {
		return err
	}
	return errPlanCorrected
}
