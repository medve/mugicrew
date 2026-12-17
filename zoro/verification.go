package zoro

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
)

func methodGuidance(s bd.Bead) string {
	const modes = "For new checks use local (runnable here), manual (inspection), ci (pipeline) or deployed (environment). Name the actual project target or evidence source, scope and expected result. Keep separate observations in separate rows, even for the same ID and mode. Check the target exists in the owning repository."
	switch bd.PlanRepo(s) {
	case "caselaw-corpus":
		return modes + " Name the affected services. Separate focused pgTAP from the final make test-db for SQL changes."
	case "caselaw-infra-repos":
		return modes + " Keep the required offline validation of all roots."
	case "caselaw-manage":
		return modes + " Check affected web specs, final scripts/validate.sh and applicable disposable database checks (pgTAP, migrate-check and API type comparison). Keep test-pg, review-app Hurl, type drift and upgrade, node-validate, flux-bundle-validate and browser-e2e in CI."
	case "caselaw-project":
		return modes + " Use test-run.sh for affected files and regression evidence. Name required integration services separately. Use the authorized Go runner where the helper cannot run Go."
	}
	return modes
}

func feedbackPrefix(s bd.Bead, base string) string {
	return "Verification feedback " + bd.PlanDigest(s, base) + ": "
}

// Count only replies tied to this exact source and review base.
func feedbackFor(id string, s bd.Bead, base string) (string, int, error) {
	history, _, err := feedbackHistory(id, s, base)
	if len(history) == 0 {
		return "", 0, err
	}
	return history[len(history)-1], len(history), nil
}

// Only current feedback spends the retry budget. Keep older formats as advice.
func feedbackHistory(id string, s bd.Bead, input string, earlier ...string) (current, advice []string, err error) {
	prefix := feedbackPrefix(s, input)
	for i, key := range earlier {
		earlier[i] = feedbackPrefix(s, key)
	}
	notes, err := bd.Comments(id)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range notes {
		if note, ok := strings.CutPrefix(n.Text, prefix); ok {
			current = append(current, note)
			continue
		}
		for _, old := range earlier {
			if note, ok := strings.CutPrefix(n.Text, old); ok {
				advice = append(advice, note)
				break
			}
		}
	}
	return current, advice, nil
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
	if err := bd.ValidatePlanMethods(bd.PlanRepo(s), plan); err != nil {
		return err
	}
	digest := bd.PlanDigest(s, base)
	pass := "PLAN APPROVED " + digest
	prompt := fmt.Sprintf(`Independently review verification for Spec %s against base %s. Read its source decisions and repository targets. Verify every criterion has an observable outcome, scoped checks for each change and the necessary combined gates. Check regression inputs, database integration, UI evidence and manual or CI owners where applicable. Reject targets from the wrong repository, missing checks, or unjustified broad runs. Do not edit anything. Return exactly %s on approval. For test-plan defects only, return a corrected complete set of Verify rows from the Spec template, one per line. For requirements or authority conflicts return the exact blocker.

%s

%s Keep shell commands out of evidence. Name the owner of external checks. Preserve the scope of older named methods.
Assess the plan as a whole. Request changes only for material omissions, conflicts or incorrect checks, not phrasing. Each ID and method pair can require several observations; all are mandatory. Reject contradictory obligations.
Output protocol: return only the approval line, only the complete corrected Verify rows, or only the blocker. For corrections start each line with Verify followed by criterion IDs, | method | and evidence. No preamble, headings, bullets, fences or closing text. Never mix a blocker with proposed rows.`, s.ID, base, pass, s.Description, methodGuidance(s))
	feedback, attempts, err := feedbackFor(s.ID, s, base)
	if err != nil {
		return err
	}
	if feedback != "" {
		// A prior rejection is bound to the exact Spec and base. A marker by
		// itself cannot suppress the first independent review after a rewrite.
		rejection, rejected := strings.CutPrefix(feedback, "verification plan changes required for "+s.ID+": ")
		if rejected && s.Metadata["plan_correction"] != nil {
			if s.Metadata["plan_repair"] != nil || !strings.HasPrefix(rejection, "Verify ") {
				return errors.New(feedback)
			}
			// The author cannot approve. A changed body returns through reviewPlan.
			rows, err := readPlan(ctx, s.ID, contexts.Focus("Repair this rejected test plan as its author. Preserve every criterion, method obligation, and scope. Return only complete Verify rows, or the precise unresolved blocker. Do not approve. "+methodGuidance(s)+"\n"+s.Description+"\nReviewer feedback: "+feedback, s))
			if err != nil {
				return err
			}
			err = writeCorrection(s, base, rows)
			if errors.Is(err, errPlanCorrected) {
				if saveErr := bd.SetMetadataUnder(s.ID, "plan_repair", digest, bd.UnderClaim(s.ID)); saveErr != nil {
					return saveErr
				}
			}
			return err
		}
		if attempts >= 2 && rejected {
			return errors.New(feedback)
		}
		prompt += "\nPrevious rejection to address (advisory only): " + feedback
	}
	answer, err := readPlan(ctx, s.ID, contexts.Focus(prompt, s))
	if err != nil {
		return err
	}
	if answer != pass {
		return correctPlan(s, base, answer)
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

// An interrupted non-native plan repair may leave the old local marker.
// Only a reviewed replacement with acceptance proof can retire it.
func ObsoleteSuite(cp, s bd.Bead, plan []bd.PlannedCheck) bool {
	return cp.HasLabel(bd.DeferredSuite) && cp.HasLabel(bd.ProofRequired) &&
		!cp.HasLabel(bd.DeferredCorpus) && !bd.NativeContext(s) && !bd.NativeContext(cp) &&
		bd.ExplicitMethods(cp, s) && !bd.HasLocalMethod(plan)
}

// VerificationBase reviews the target of a prescribed rewrite before the
// worker rebases. A Tip alone does not authorize a replacement.
func VerificationBase(repo git.Repo, b bd.Bead, ref string) (string, error) {
	if b.Kind == contract.KindCritique {
		d, err := route.Route(b)
		if err != nil {
			return "", err
		}
		if d.Mode == route.Replace {
			owner, err := bd.Show(b.ID)
			if err != nil {
				return "", err
			}
			if !owner.Unclosed() || owner.Draft() || owner.Kind != b.Kind || owner.Parent != b.Parent || owner.Description != b.Description {
				return "", errors.New("rewrite owner changed")
			}
			tip, err := repo.Head("refs/heads/" + d.Container)
			if err != nil {
				return "", err
			}
			if tip != d.Tip {
				if !repo.PublishedRewrite(b.ID, tip) {
					return "", git.ErrOffPin
				}
				return repo.MergeBase(repo.Mainline(), tip)
			}
			base, _ := git.ParseBase(b.Description)
			target, err := repo.Head(base + "^{commit}")
			if err != nil || target != base {
				return "", fmt.Errorf("invalid rewrite Base %q", base)
			}
			return target, nil
		}
	}
	return repo.MergeBase(repo.Mainline(), ref)
}

// Adopt an older published Spec in its next native effort. Do not reopen or
// rewrite the Spec. The planner and the reviewer run in separate fresh sessions.
func Adopt(ctx contract.Ctx, b, cp, s bd.Bead, base string, repo git.Repo) (bd.Bead, error) {
	err := git.WithPlanLock(cp.ID, func() error {
		current, err := bd.Show(cp.ID)
		if err != nil {
			return err
		}
		fresh, err := bd.VerificationSpec(s.ID)
		if err != nil {
			return err
		}
		now, err := VerificationBase(repo, b, "HEAD")
		if err != nil {
			return err
		}
		if !current.Open() || bd.Paused(current) || fresh.Open() || now != base || bd.PlanDigest(fresh, base) != bd.PlanDigest(s, base) {
			return fmt.Errorf("verification input changed for %s", cp.ID)
		}
		ids, plan, err := bd.CheckpointPlan(current, fresh)
		incompatible := err == nil && bd.ValidatePlanMethods(bd.PlanRepo(fresh), plan) != nil
		if !incompatible && bd.Adopted(current, fresh, base) {
			if err == nil && ObsoleteSuite(current, fresh, plan) {
				return bd.RemoveLabel(cp.ID, bd.DeferredSuite)
			}
			return err
		}
		// A changed base invalidates the approval, not the reviewed obligations.
		// An unreviewed legacy Spec can have only a partial plan.
		if err != nil {
			ids, plan = nil, nil
		} else if current.Metadata[bd.Adoption] == nil && fresh.Metadata[bd.ReviewedPlan] == nil {
			if _, err := bd.ParsePlan(fresh.Description, true); err != nil {
				ids = nil // Keep known obligations while filling the missing rows.
			}
		}
		return propose(ctx, b, current, fresh, base, repo, ids, plan)
	})
	if err != nil {
		return cp, err
	}
	return bd.Show(cp.ID)
}

// ErrAdoptionExhausted stops each affected Build at its own verification hold.
var ErrAdoptionExhausted = errors.New("verification plan needs a changed input")

// Never ask a planner to reproduce the manifest or evidence. A slot is one
// unsupported obligation, even when several outcomes share an ID and method.
func replacementSlots(repo string, plan []bd.PlannedCheck) (map[string]int, string) {
	slots := map[string]int{}
	var request strings.Builder
	for i, c := range plan {
		if bd.ValidatePlanMethods(repo, []bd.PlannedCheck{c}) != nil {
			slot := fmt.Sprint(len(slots) + 1)
			slots[slot] = i
			fmt.Fprintf(&request, "\n%s %s | %s | %s", slot, c.ID, c.Method, c.Evidence)
		}
	}
	return slots, request.String()
}

func replaceMethods(plan []bd.PlannedCheck, slots map[string]int, answer string) (string, error) {
	var extra strings.Builder
	for _, line := range strings.Split(answer, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "Verify ") {
			extra.WriteString("\n" + line)
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.Contains(fields[1], "|") {
			return "", fmt.Errorf("expected slot and replacement method, got %q", line)
		}
		i, ok := slots[fields[0]]
		if !ok {
			return "", fmt.Errorf("unknown or repeated replacement slot %q", fields[0])
		}
		plan[i].Method = fields[1]
		delete(slots, fields[0])
	}
	if len(slots) > 0 {
		return "", errors.New("missing replacement methods")
	}
	// New rows must not hide a collision between two retained checks.
	seen := make(map[bd.PlannedCheck]bool)
	for _, c := range plan {
		if seen[c] {
			return "", errors.New("replacement would collapse distinct obligations")
		}
		seen[c] = true
	}
	return extra.String(), nil
}

func retainedRows(ids []string, plan []bd.PlannedCheck) string {
	var rows strings.Builder
	rows.WriteString("Acceptance IDs: " + strings.Join(ids, " "))
	for _, c := range plan {
		fmt.Fprintf(&rows, "\nVerify %s | %s | %s", c.ID, c.Method, c.Evidence)
	}
	return rows.String()
}

// An unreviewed Spec with these rows used to spend the partial-plan budget.
// A more permissive reader must not buy more attempts for the same input.
func usedPartialBudget(plan []bd.PlannedCheck) bool {
	seen := map[[2]string]bool{}
	for _, c := range plan {
		pair := [2]string{c.ID, c.Method}
		if c.Method == "local" || seen[pair] {
			return true
		}
		seen[pair] = true
	}
	return false
}

func proposalInput(cp, s bd.Bead, base string, ids []string, prior []bd.PlannedCheck) (string, []string, map[string]int, string, string, error) {
	old := base + string(cp.Metadata[bd.Adoption])
	input := old
	slots, request := replacementSlots(bd.PlanRepo(s), prior)
	var rows string
	manifest, _ := bd.AcceptanceIDs(s.Description)
	if len(ids) > 0 {
		// Bind rejections to the fixed candidate and the actual editable slots.
		// Legacy free-form proposals keep their original feedback and budget.
		if raw := cp.Metadata[bd.Adoption]; raw != nil && len(slots) == 0 {
			var a bd.AdoptedPlan
			if err := json.Unmarshal(raw, &a); err != nil {
				return "", nil, nil, "", "", err
			}
			rows = a.Rows // CheckpointPlan validated this exact mapping.
		} else {
			rows = retainedRows(ids, prior)
		}
		input += "\x00" + rows + "\x00" + request
		manifest = ids
	}
	earlier := []string{old, old + "\nAcceptance IDs: " + strings.Join(manifest, " ")}
	if len(ids) > 0 && len(slots) > 0 {
		earlier = append(earlier, input)
		input += "\x00supplemental-verify-rows"
	}
	if cp.Metadata[bd.Adoption] == nil && s.Metadata[bd.ReviewedPlan] == nil && usedPartialBudget(prior) {
		input = old
	}
	return input, earlier, slots, request, rows, nil
}

func propose(ctx contract.Ctx, b, cp, s bd.Bead, base string, repo git.Repo, ids []string, prior []bd.PlannedCheck) error {
	source := contexts.Focus(fmt.Sprintf("Checkpoint %s, base %s. Your checkout is the nested directory %s/ under this workspace. Read its test rules and linked changes. Preserve every criterion and gate. No edits or tests. %s\nSpec %s: %s\n%s", cp.ID, base, bd.PlanRepo(s), methodGuidance(s), s.ID, s.Title, s.Description), s)
	if d, err := route.Route(b); err == nil && b.Kind == contract.KindCritique && d.Mode == route.Replace {
		source += fmt.Sprintf("\nThis rewrite has not necessarily run yet. Inspect the target rules with git show %s:<path> and the pending changes with git diff %s...%s in the owning repository. Do not infer target rules from the current checkout.", base, base, d.Tip)
	}
	input, earlier, slots, request, rows, err := proposalInput(cp, s, base, ids, prior)
	if err != nil {
		return err
	}
	history, previous, err := feedbackHistory(cp.ID, s, input, earlier...)
	if err != nil {
		return err
	}
	// Older parsers charged blank separators against the replacement budget.
	// Keep every substantive rejection and the original retry limit.
	if len(ids) > 0 && len(slots) > 0 {
		history = slices.DeleteFunc(history, func(note string) bool {
			return note == `expected slot and replacement method, got ""`
		})
	}
	original := input
	key := bd.PlanDigest(s, original)
	var supplied proposal
	if raw := cp.Metadata[proposalKey]; raw != nil {
		var explicit proposal
		if err := json.Unmarshal(raw, &explicit); err != nil {
			return err
		}
		if explicit.Input == key {
			supplied = explicit
			valid, err := correction(s, base, original, supplied.Rows, ids, prior)
			valid.FreshBudget = supplied.FreshBudget
			if err != nil || valid != supplied || len(history) == 0 {
				return fmt.Errorf("%w: invalid correction", ErrCorrection)
			}

			if len(history) >= 2 && !supplied.FreshBudget {
				return fmt.Errorf("%w: input %s", ErrAdoptionExhausted, key)
			}
			if len(history) >= 2 {
				input = original + "\x00proposal:" + supplied.Digest
				previous = append(previous, history...)
				history, _, err = feedbackHistory(cp.ID, s, input)
				if err != nil {
					return err
				}
			} else if err = checkRejected(cp.ID, s, original, supplied); err != nil {
				return err
			}
			rows = supplied.Rows
			slots = nil
		}
	}
	// The first rejection and its validated candidate share one durable write.
	if len(history) == 1 {
		if _, saved, ok := strings.Cut(history[0], "\nValidated supplement: "); ok {
			var p proposal
			if json.Unmarshal([]byte(saved), &p) != nil {
				return ErrCorrection
			}
			valid, e := correction(s, base, original, p.Rows, ids, prior)
			if e != nil || p != valid {
				return ErrCorrection
			}
			supplied = p
			rows = p.Rows
			slots = nil
		}
	}
	exhausted := func(why string) error {
		return fmt.Errorf("%w on %s after two rejections. Correct input %s before resuming. %s", ErrAdoptionExhausted, cp.ID, key, why)
	}
	if len(history) >= 2 {
		return exhausted(history[len(history)-1])
	}
	for _, note := range slices.Compact(append(previous, history...)) {
		source += "\nPrevious rejection to address (advisory only): " + note
	}
	reject := func(problem error) error {
		if err := bd.AddComment(cp.ID, feedbackPrefix(s, input)+problem.Error()); err != nil {
			return errors.Join(problem, err)
		}
		if len(history) == 1 {
			return exhausted(problem.Error())
		}
		return problem
	}
	if len(history) == 1 && input != original && rows == supplied.Rows && !strings.Contains(history[0], "\nValidated supplement: ") {
		return fmt.Errorf("%w: input %s: %s", ErrCorrection, key, history[0])
	}
	if len(history) == 1 && len(ids) > 0 && (len(slots) == 0 || strings.Contains(history[0], "candidate=")) && history[0] != "review approved a different verification digest" && supplied.Input != key {
		return fmt.Errorf("%w: input %s: %s", ErrCorrection, key, history[0])
	}
	if len(ids) == 0 {
		if len(prior) > 0 {
			source += "\nComplete this partial plan. Copy each existing outcome exactly and change only unavailable methods."
		}
		rows, err = readPlan(ctx, b.ID, source+`

Prepare the verification portion for remaining work. Use existing IDs in order or assign IDs to the existing criteria if absent. Preserve existing supported methods. Group IDs only when they share the same check. Include the affected integration services in the outcomes. Reserve broad checks for the final gate. Return ONLY plain text rows in this format, without commentary, headings or Markdown:
Acceptance IDs: A B
Verify A B | local | Name the target and observable outcome here`)
		if err != nil {
			return err
		}
	} else if len(slots) > 0 {
		if cp.Metadata[bd.Adoption] != nil {
			source += "\nPrior obligations: " + string(cp.Metadata[bd.Adoption])
		}
		answer, err := readPlan(ctx, b.ID, source+"\nReplace only the unsupported methods below. Keep every observation including all named suites. Return one line per slot, its number and one mode (local, manual, ci or deployed) separated by a space. Then append any missing required checks as Verify <existing IDs> | <method> | <outcome>, one row per distinct gate including CI jobs. Use all applicable IDs. Do not repeat the header or rewrite existing rows. If a check cannot be preserved, give the blocker instead."+request)
		if err != nil {
			return err
		}
		extra, err := replaceMethods(prior, slots, answer)
		if err != nil {
			return reject(err)
		}
		rows = retainedRows(ids, prior) + extra
	}
	plan, err := bd.AdoptionRows(s, rows)
	if err != nil {
		return reject(err)
	}
	if len(plan) < len(prior) {
		return reject(errors.New("replacement would collapse distinct obligations"))
	}
	if len(ids) == 0 {
		for _, old := range prior {
			replace := bd.ValidatePlanMethods(bd.PlanRepo(s), []bd.PlannedCheck{old}) != nil
			if !slices.ContainsFunc(plan, func(c bd.PlannedCheck) bool {
				return c.ID == old.ID && c.Evidence == old.Evidence && (replace || c.Method == old.Method)
			}) {
				return reject(fmt.Errorf("restore required check %s/%s", old.ID, old.Method))
			}
		}
	}
	if err := bd.ValidatePlanMethods(bd.PlanRepo(s), plan); err != nil {
		return reject(err)
	}
	var a bd.AdoptedPlan
	for {
		a = bd.AdoptedPlan{Base: base, Rows: rows, Methods: true}
		a.Digest = a.DigestFor(cp.ID, s)
		pass := "PLAN APPROVED " + a.Digest
		verdict, err := readPlan(ctx, b.ID, source+"\nIndependently check these proposed rows against every requirement and repository gate on the current base. Every outcome including each named suite is mandatory. Reject unsupported substitutions, conflicting outcomes, broad intermediate runs, missing integration, regression or final checks and changes to scope. Return exactly "+pass+" if complete, otherwise one concrete blocker. For missing checks only, reject with SUPPLEMENT on its own line followed by only the missing Verify rows for existing IDs.\n"+rows)
		if err != nil {
			return err
		}
		if verdict == pass {
			break
		}
		// A stale approval has no verdict about this input. Never accept it.
		if strings.HasPrefix(verdict, "PLAN APPROVED ") {
			return reject(errors.New("review approved a different verification digest"))
		}
		if len(ids) == 0 {
			return reject(fmt.Errorf("verification plan rejected for %s: %.1500s", cp.ID, verdict))
		}
		stamp := bd.PlanDigest(s, key+"\x00"+canonical(plan))
		problem := fmt.Errorf("verification plan rejected for %s input %s: candidate=%s %.1400s", cp.ID, key, stamp, verdict)
		if len(history) > 0 {
			return reject(problem)
		}
		extra, ok := strings.CutPrefix(verdict, "SUPPLEMENT\n")
		if !ok || !strings.HasPrefix(extra, "Verify ") {
			return errors.Join(ErrCorrection, reject(problem))
		}
		amended, err := correction(s, base, original, rows+"\n"+extra, ids, plan)
		if err != nil {
			return errors.Join(ErrCorrection, reject(problem), err)
		}
		if err := checkRejected(cp.ID, s, original, amended); err != nil {
			return errors.Join(reject(problem), err)
		}
		saved, err := json.Marshal(amended)
		if err != nil || len(saved) > 65536 {
			return errors.Join(ErrCorrection, reject(problem))
		}
		if err := bd.AddComment(cp.ID, feedbackPrefix(s, input)+problem.Error()+"\nValidated supplement: "+string(saved)); err != nil {
			return err
		}
		history = append(history, problem.Error())
		rows = amended.Rows
		plan, err = bd.AdoptionRows(s, rows)
		if err != nil {
			return err
		}
	}
	// Only the compare and write hold the global land lock.
	return bd.WithLandLock(func(lock bd.Serializer) error {
		now, err := VerificationBase(repo, b, "HEAD")
		if err != nil {
			return err
		}
		if now != base {
			return fmt.Errorf("verification base changed during review of %s", cp.ID)
		}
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
		if string(current.Metadata[proposalKey]) != string(cp.Metadata[proposalKey]) || string(current.Metadata[bd.Adoption]) != string(cp.Metadata[bd.Adoption]) {
			return fmt.Errorf("concurrent plan update on %s", cp.ID)
		}
		// Review owns coverage of the adopted plan. Preserve existing combined obligations.
		if !current.HasLabel(bd.ProofRequired) {
			if err := bd.AddLabel(cp.ID, bd.ProofRequired); err != nil {
				return err
			}
		}
		if err := bd.SetMetadataUnder(cp.ID, bd.Adoption, a, lock); err != nil {
			return err
		}
		if current.HasLabel(bd.DeferredSuite) {
			saved, err := bd.Show(cp.ID)
			if err != nil {
				return err
			}
			if ObsoleteSuite(saved, s, plan) {
				return bd.RemoveLabel(cp.ID, bd.DeferredSuite)
			}
		}
		return nil
	})
}

var errPlanCorrected = errors.New("corrected plan requires fresh review")

// A proposed correction is never its own approval. Preserve approved scope
// and human-authored fast lanes. One rewrite, then a fresh review on re-entry.
func correctPlan(s bd.Bead, base, proposal string) error {
	if s.Metadata["plan_correction"] != nil {
		return rejectPlan(s, base, proposal)
	}
	return writeCorrection(s, base, proposal)
}

func rejectPlan(s bd.Bead, base, why string) error {
	problem := fmt.Errorf("verification plan changes required for %s: %.1500s", s.ID, why)
	return errors.Join(problem, bd.AddComment(s.ID, feedbackPrefix(s, base)+problem.Error()))
}

func writeCorrection(s bd.Bead, base, proposal string) error {
	reject := func(why string) error { return rejectPlan(s, base, why) }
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
	correction := strings.Join(rows, "\n")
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
	if err := bd.ValidateNewPlan(updated); err != nil {
		return reject(err.Error())
	}
	if updated == s.Description {
		return reject("The proposed correction is identical to the existing plan. Give the material blocker or approve if complete.")
	}
	current, err := bd.Show(s.ID)
	if err != nil {
		return err
	}
	if !current.Open() || bd.PausedBy(current, bd.PausedManual) || bd.PlanDigest(current, base) != bd.PlanDigest(s, base) {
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
