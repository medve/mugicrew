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
	inv, err := contract.NewInvocation(s.ID, contexts.Focus(prompt, s))
	if err != nil {
		return err
	}
	inv.ReadOnly = true
	result, err := ctx.Harness().Run(ctx, inv)
	if err != nil {
		return err
	}
	if result.Exit != 0 || result.Signal != "" || result.Summary.IsError {
		return fmt.Errorf("verification reviewer did not complete for %s", s.ID)
	}
	if strings.TrimSpace(result.Output) != pass {
		return correctPlan(s, strings.TrimSpace(result.Output))
	}
	return bd.SetMetadataUnder(s.ID, bd.ReviewedPlan, base+"/"+digest, bd.UnderClaim(s.ID))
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
