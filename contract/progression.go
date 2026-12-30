package contract

import (
	_ "embed"
	"slices"
	"strings"
	"text/template"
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
	//go:embed prompts/progression-grilling.md
	progressionGrilling string
	//go:embed prompts/progression-prototype.md
	progressionPrototype string
	signalPolicy         = template.Must(template.New("signal").Parse(progressionSignal))
	surveyPolicy         = template.Must(template.New("survey").Parse(progressionSurvey))
)

// ProgressionBrief is the brief a policy-launched session of kind carries after its
// stage prompt: the shared boundary, then kind's section. A kind with no section
// gets the shared boundary alone.
func ProgressionBrief(kind Kind, routine bool) string {
	parts := []string{strings.TrimSpace(progressionBrief)}
	switch kind {
	case KindSignal:
		parts = append(parts, strings.TrimSpace(Render(signalPolicy, routine)))
	case KindSurvey:
		parts = append(parts, strings.TrimSpace(Render(surveyPolicy, routine)))
	case KindGrilling:
		parts = append(parts, strings.TrimSpace(progressionGrilling))
	case KindPrototype:
		parts = append(parts, strings.TrimSpace(progressionPrototype))
	case KindErrand:
		parts = append(parts, strings.TrimSpace(progressionErrand))
	}
	return strings.Join(parts, "\n\n")
}

// WithProgressionBrief wraps ctx so its harness appends ProgressionBrief(kind) to
// the HITL agent prompt. Wrap it around WithClosingLine's ctx so the closing line
// stays last. Like WithClosingLine it hides any extra interface ctx implements, so
// wrap launch ctxs only.
func WithProgressionBrief(ctx Ctx, kind Kind, routine bool) Ctx { return briefCtx{ctx, kind, routine} }

type briefCtx struct {
	Ctx
	kind    Kind
	routine bool
}

func (c briefCtx) Harness() Harness { return briefHarness{c.Ctx.Harness(), c.kind, c.routine} }

type briefHarness struct {
	Harness
	kind    Kind
	routine bool
}

func (h briefHarness) LaunchCommand(inv Invocation) (LaunchCommand, error) {
	inv.Prompt += "\n\n" + ProgressionBrief(h.kind, h.routine)
	inv.Allow = append(slices.Clone(inv.Allow), ProgressionAllow(h.kind, inv.BeadID)...)
	if h.routine && inv.BeadID != "" && (h.kind == KindSignal || h.kind == KindGrilling || h.kind == KindPrototype) {
		inv.Allow = append(inv.Allow, "Bash(bd update "+inv.BeadID+" --add-label progression:decision --append-notes:*)")
	}
	if h.routine && inv.BeadID != "" {
		switch h.kind { // the outcomes only the routine brief lets a session take alone
		case KindSignal:
			inv.Allow = append(inv.Allow, "Bash(bd close "+inv.BeadID+" --reason:*)", "Bash(mugicrew initiative adopt "+inv.BeadID+":*)", "Bash(mugicrew triage locate:*)")
		case KindSurvey:
			inv.Allow = append(inv.Allow, "Bash(mugicrew signal offshoot:*)")
		}
	}
	return h.Harness.LaunchCommand(inv)
}

// ProgressionAllow is the permission rules a policy-launched session of kind on bead id
// gets on top of the human launch's: the commands its brief tells it to run, each bound
// to its own bead where the command names one. A human decision on record is then not
// refused by the auto-mode classifier for want of a person at the prompt (ADR 0473 §4).
// They are claude permissions.allow rules naming one command prefix, so they widen
// nothing the brief limits: `bd close <id>` closes only the session's bead, `bd comments add
// <id>` comments only on it, `mugicrew reconcile <id>` reconciles only that Signal, and an
// Errand's close is the exact command its brief gives (`--reason completed`). A prefix rule
// cannot see flags: the brief stays the guard for `--initiative` and `--checkpoint`. Only
// `mugicrew signal offshoot` is not bound to the bead, because the brief lets the
// session file an offshoot Signal whose cause is the bead and the verb carries its own
// refusals. A Survey runs none of these and gets none, and an empty id gets no rule.
// A routine launch adds its own few (briefHarness): there `bd close <id> --reason` is a
// prefix too, so the brief is what keeps other bead ids out of it, and a Survey may file
// an offshoot Signal.
func ProgressionAllow(kind Kind, id string) []string {
	if id == "" {
		return nil
	}
	switch kind {
	case KindSignal:
		return []string{"Bash(mugicrew reconcile " + id + ":*)", "Bash(mugicrew duplicate " + id + ":*)", "Bash(bd comments add " + id + ":*)", "Bash(mugicrew signal offshoot:*)"}
	case KindErrand:
		return []string{"Bash(bd close " + id + " --reason completed)", "Bash(bd comments add " + id + ":*)", "Bash(mugicrew signal offshoot:*)"}
	}
	return nil
}
