package contract

import (
	_ "embed"
	"slices"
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
	inv.Allow = append(slices.Clone(inv.Allow), ProgressionAllow(h.kind)...)
	return h.Harness.LaunchCommand(inv)
}

// ProgressionAllow is the permission rules a policy-launched session of kind gets on top
// of the human launch's: exactly the commands its brief tells it to run. A human decision
// on record is then not refused by the auto-mode classifier for want of a person at the
// prompt (ADR 0473 §4). They are claude permissions.allow rules, so each names one
// command prefix; no rule widens what the brief already limits (a Survey, which runs none
// of these, gets none, and no rule covers bd writes beyond a comment and an Errand's own close).
func ProgressionAllow(kind Kind) []string {
	switch kind {
	case KindSignal:
		return []string{"Bash(mugicrew reconcile:*)", "Bash(mugicrew signal offshoot:*)", "Bash(bd comments add:*)"}
	case KindErrand:
		return []string{"Bash(mugicrew signal offshoot:*)", "Bash(bd comments add:*)", "Bash(bd close:*)"}
	}
	return nil
}
