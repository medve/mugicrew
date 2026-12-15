package zoro

import (
	"fmt"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"strings"
)

// Review the frozen input before any slice can be published, including
// recovery with existing drafts. A new session cannot inherit author context.
func reviewPlan(ctx contract.Ctx, s bd.Bead, base string) error {
	if _, err := bd.ParsePlan(s.Description, true); err != nil {
		return err
	}
	if bd.Reviewed(s, base) {
		return nil
	}
	digest := bd.PlanDigest(s, base)
	pass := "PLAN APPROVED " + digest
	prompt := fmt.Sprintf(`Independently review verification for Spec %s against base %s. Read its source decisions and repository targets. Verify every criterion has an observable outcome, scoped checks for each change and the necessary combined gates. Check regression inputs, database integration, UI evidence and manual or CI owners where applicable. Reject incompatible methods, missing checks, or unjustified broad runs. Do not edit anything. Return exactly %s on approval. For test-plan defects only, return a corrected complete set of Verify rows from the Spec template, one per line. For requirements or authority conflicts return the exact blocker.

%s`, s.ID, base, pass, s.Description)
	answer, err := readPlan(ctx, s.ID, contexts.Focus(prompt, s))
	if err != nil {
		return err
	}
	if answer != pass {
		return correctPlan(s, answer)
	}
	return bd.SetMetadataUnder(s.ID, bd.ReviewedPlan, base+"/"+digest, bd.UnderClaim(s.ID))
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
func Adopt(ctx contract.Ctx, b, cp, s bd.Bead, base string) (bd.Bead, error) {
	source := fmt.Sprintf("Checkpoint %s, base %s, repository %s. Read the linked changes and the owning test rules. Preserve all acceptance criteria and required gates. No edits or test execution.\nSpec %s: %s\n%s", cp.ID, base, bd.ContextOf(s), s.ID, s.Title, s.Description)
	rows, err := readPlan(ctx, b.ID, source+`

Prepare the verification portion of the Spec template for remaining work. Return only one "Acceptance IDs: A B" line (preserve existing IDs and order, assigning IDs to existing criteria only if absent), then "Verify A | method | observable outcome" rows. Use project-files, project-regression or project-full for Project, corpus-connect, corpus-db (final SQL), corpus-api, historylock, pacerexec, reviewcopy, pacerprep or prodshape for Corpus. Include manual, ci and deployed obligations separately. Specify affected integration services. Do not expand the scope.`)
	if err != nil {
		return cp, err
	}
	plan, err := bd.AdoptionRows(s, rows)
	if err != nil {
		return cp, err
	}
	for _, row := range plan {
		switch row.Method {
		case "ci", "manual", "deployed":
			continue
		}
		if strings.HasPrefix(row.Method, "project-") != (bd.ContextOf(s) == "caselaw-project") {
			return cp, fmt.Errorf("wrong repository for %s", row.Method)
		}
	}
	a := bd.AdoptedPlan{Base: base, Rows: rows}
	a.Digest = a.DigestFor(cp.ID, s)
	pass := "PLAN APPROVED " + a.Digest
	verdict, err := readPlan(ctx, b.ID, source+"\nIndependently check these proposed rows against every requirement and repository gate. Reject broad intermediate runs, missing integration, regression or final checks and changes to scope. Return exactly "+pass+" if complete, otherwise one concrete blocker.\n"+rows)
	if err != nil {
		return cp, err
	}
	if verdict != pass {
		return cp, fmt.Errorf("verification plan rejected for %s: %.1000s", cp.ID, verdict)
	}
	// Only the compare and write hold the lock. Concurrent siblings reuse
	// the first accepted proposal, including its original evidence.
	err = bd.WithLandLock(func(lock bd.Serializer) error {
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
		if bd.Adopted(current, fresh, base) {
			return nil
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
	if err != nil {
		return cp, err
	}
	return bd.Show(cp.ID)
}

// A proposed correction is never its own approval. Preserve approved scope
// and human-authored fast lanes. One rewrite, then a fresh review on re-entry.
func correctPlan(s bd.Bead, proposal string) error {
	problem := fmt.Errorf("verification plan changes required for %s: %.1500s", s.ID, proposal)
	if err := bd.AddComment(s.ID, problem.Error()); err != nil {
		return err
	}
	if proposal == "" || s.Metadata["plan_correction"] != nil {
		return problem
	}
	for _, line := range strings.Split(proposal, "\n") {
		if !strings.HasPrefix(line, "Verify ") {
			return problem
		}
	}
	if _, chart, err := bd.CausedBy(s.ID, contract.KindChart); err != nil || !chart {
		return problem
	}
	var body []string
	inserted := false
	for _, line := range strings.Split(s.Description, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Verify ") {
			if !inserted {
				body = append(body, proposal)
				inserted = true
			}
		} else {
			body = append(body, line)
		}
	}
	updated := strings.Join(body, "\n")
	if !inserted {
		updated += "\n" + proposal
	}
	if _, err := bd.ParsePlan(updated, true); err != nil || updated == s.Description {
		return problem
	}
	current, err := bd.Show(s.ID)
	if err != nil {
		return err
	}
	if !current.Open() || current.Description != s.Description {
		return problem
	}
	if err := bd.SetMetadataUnder(s.ID, "plan_correction", true, bd.UnderClaim(s.ID)); err != nil {
		return err
	}
	if err := bd.SetDescription(s.ID, updated, bd.UnderClaim(s.ID)); err != nil {
		return err
	}
	return fmt.Errorf("corrected plan for %s requires fresh review", s.ID)
}
