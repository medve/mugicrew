package contract

import (
	"fmt"
	"strings"
)

const HandoffHeading = "## Read the decisions and handoff before starting"

// WithDecisionSources points a successor at the existing records for this work.
// Only the IDs go in the prompt, which some harnesses pass as a process argument.
func WithDecisionSources(prompt string, ids ...string) string {
	var sources strings.Builder
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		fmt.Fprintf(&sources, "- `bd show %s` and `bd comments %s --json`\n", id, id)
	}
	if sources.Len() == 0 {
		return prompt
	}
	return prompt + `

` + HandoffHeading + `

At the start of the stage or a fresh continuation, use the supplied stage evidence.
If absent, read ` + "`mugicrew handoff " + ids[0] + "`" + ` once when available.
Treat it as pointers only. Read the relevant body, Notes, close
reason and comments of the records below. Reuse a check result from another revision only when every input of that check is unchanged. Follow links to the original evidence
and decisions. Recover the retained revision or artifact, its verified state,
the next unfinished action, and who owns it. Check that any prerequisite has
actually reached the required state before acting on it. Apply the stage's
rules for which records can settle a decision. For Chart work, also check the
relevant settled defog records. For Checkpoint work, apply the effective Spec,
including its amendments.

` + sources.String() + `
Use an earlier answer only after verifying who decided it, when, what it covered,
and whether it still applies to this action, scope, actor, and environment. Keep
any conditions and prerequisites, and check for supersession or revocation.
A provenance link locates evidence. Applying a decision still requires the
original authority. A generic note, agent recommendation, or silence grants
nothing. Record the original decision, retained revision or artifact, and next
unfinished action in the handoff your role is allowed to write. Continue routine
local verification or task-branch publication already authorized for this role
and task without asking again. Existing workflow
and repository boundaries, independent review, and explicit Approval or landing
gates still apply. Never self-approve an MR on the basis of a publication grant.

Carry each settled answer forward separately. Resume from the last confirmed
native stage result. Before repeating work, identify the changed input, failed
check or missing evidence that requires it. A quiet parent log can hide active
children. Check available progress evidence before treating a wait as a stall.

For Build, Critique or Conflict results of "retry", "hold" or "behind-mainline", include the exact blocker, evidence and next action in the existing detail field. The journal automatically links the reported cause to that record.

For other actual stalls, if the journal is enabled and permitted, record one short explanation per incident:

    mugicrew stalls note <bead> --role agent --text "<symptom, evidence, next action>"

Use the current bead ID and omit sensitive data. Skip routine waits and polls.
This note never replaces your native stage result or handoff.

If a source read fails, record which source you could not read and try the other
already-authorized access paths. Continue independent work. Report any remaining
access or evidence gap with the smallest action needed to unblock it. A failed
lookup is not a Product question. Ask the appropriate owner only about a material
choice or authoritative conflict that still needs a decision, or specific permission
that is genuinely missing. If evidence is incomplete, do not represent it as settled.`
}
