package contract

import (
	"fmt"
	"strings"
)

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

## Carry forward decisions and permissions

Before proposing a new decision, ask, pivot, or permission request, read the
body and Notes and check the comments of each current task record below. Follow
links to the original decision, grant, or source. For Chart work, also check the
relevant settled defog records. For Checkpoint work, apply the effective Spec,
including its amendments.

` + sources.String() + `
Use an earlier answer only after verifying who decided it, when, what it covered,
and whether it still applies to this action, scope, actor, and environment. Keep
any conditions and prerequisites, and check for later changes or revocation. A
record can summarize or point to authority; a generic note, agent recommendation,
or silence grants nothing. Cite the original decision in the handoff your role
is allowed to write. Continue routine local verification or task-branch publication
already authorized for this role and task without asking again. Existing workflow
and repository boundaries, independent review, and explicit Approval or landing
gates still apply. Never self-approve an MR on the basis of a publication grant.

If a source read fails, record which source you could not read and try the other
already-authorized access paths. Continue independent work. Report any remaining
access or evidence gap with the smallest action needed to unblock it. A failed
lookup is not a Product question. Ask the appropriate owner only about a material
choice or authoritative conflict that still needs a decision, or specific permission
that is genuinely missing. If evidence is incomplete, do not represent it as settled.`
}
