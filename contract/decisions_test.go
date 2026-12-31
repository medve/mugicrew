package contract

import (
	"strings"
	"testing"
)

func TestWithDecisionSources(t *testing.T) {
	prompt := WithDecisionSources("Stage prompt", "ws-build", "", "ws-cp", "ws-build", "ws-spec")
	for _, id := range []string{"ws-build", "ws-cp", "ws-spec"} {
		if n := strings.Count(prompt, "`bd show "+id+"` and `bd comments "+id+" --json`"); n != 1 {
			t.Errorf("expected one read of %s, got %d", id, n)
		}
	}
	if strings.Contains(prompt, "`bd show `") {
		t.Error("an absent Spec must not generate an empty read")
	}
	flat := strings.Join(strings.Fields(prompt), " ")
	for _, requirement := range []string{
		"At the start of the stage or a fresh continuation",
		"the retained revision or artifact, its verified state, the next unfinished action, and who owns it",
		"prerequisite has actually reached the required state",
		"who decided it, when, what it covered",
		"this action, scope, actor, and environment",
		"Keep any conditions and prerequisites",
		"check for supersession or revocation",
		"Applying a decision still requires the original authority",
		"Carry each settled answer forward separately",
		"Resume from the last confirmed native stage result",
		"Reuse a check result from another revision only when every input of that check is unchanged",
		"Before repeating work, identify the changed input, failed check or missing evidence",
		"if the journal is enabled and permitted, record one short explanation per incident",
		"mugicrew stalls note <bead> --role agent --text",
		"Skip routine waits and polls",
		"generic note, agent recommendation, or silence grants nothing",
		"already authorized for this role and task without asking again",
		"explicit Approval or landing gates still apply",
		"Never self-approve an MR on the basis of a publication grant",
		"try the other already-authorized access paths",
		"specific permission that is genuinely missing",
	} {
		if !strings.Contains(flat, requirement) {
			t.Errorf("missing handoff constraint %q", requirement)
		}
	}
}
