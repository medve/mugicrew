package contract

import (
	_ "embed"
	"strings"
)

// The policy-launched session brief: what a session mugicrew started itself, with
// nobody attached, must be told. progressionBrief carries the autonomy boundary,
// the research-before-asking rule and the decision packet; the per-kind sections
// say which outcomes the session may take alone and which native record carries an
// open decision. Phrased once here, as ClosingLine and WithDecisionSources are, so
// a launch path cannot drift.
var (
	//go:embed prompts/progression.md
	progressionBrief string
	//go:embed prompts/progression-signal.md
	progressionSignal string
	//go:embed prompts/progression-survey.md
	progressionSurvey string
	//go:embed prompts/progression-errand.md
	progressionErrand string
)

// ProgressionBrief is the brief a policy-launched session of kind carries after its
// stage prompt: the shared boundary, then kind's section. A kind with no section
// gets the shared boundary alone.
func ProgressionBrief(kind Kind) string {
	parts := []string{strings.TrimSpace(progressionBrief)}
	switch kind {
	case KindSignal:
		parts = append(parts, strings.TrimSpace(progressionSignal))
	case KindSurvey:
		parts = append(parts, strings.TrimSpace(progressionSurvey))
	case KindErrand:
		parts = append(parts, strings.TrimSpace(progressionErrand))
	}
	return strings.Join(parts, "\n\n")
}

// WithProgressionBrief wraps ctx so its harness appends ProgressionBrief(kind) to
// the HITL agent prompt. Wrap it around WithClosingLine's ctx so the closing line
// stays last. Like WithClosingLine it hides any extra interface ctx implements, so
// wrap launch ctxs only.
func WithProgressionBrief(ctx Ctx, kind Kind) Ctx { return briefCtx{ctx, kind} }

type briefCtx struct {
	Ctx
	kind Kind
}

func (c briefCtx) Harness() Harness { return briefHarness{c.Ctx.Harness(), c.kind} }

type briefHarness struct {
	Harness
	kind Kind
}

func (h briefHarness) LaunchCommand(inv Invocation) (LaunchCommand, error) {
	inv.Prompt += "\n\n" + ProgressionBrief(h.kind)
	return h.Harness.LaunchCommand(inv)
}
