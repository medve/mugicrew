package franky

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

var buildID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,126}$`)
var pathPart = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]*$`)

type buildText struct {
	ID, Title, Description, Design, AcceptanceCriteria, Notes string
	Comments                                                  []string `json:",omitempty"`
}

func textOf(b bd.Bead) buildText {
	return buildText{ID: b.ID, Title: b.Title, Description: b.Description, Design: b.Design, AcceptanceCriteria: b.AcceptanceCriteria, Notes: b.Notes}
}

type buildPacket struct {
	Slice                             buildText
	Checkpoint, Context, Branch, Base string
	Spec                              *buildText `json:",omitempty"`
	Paths                             []string
}

func slicePaths(body string) ([]string, error) {
	var paths []string
	for line := range strings.SplitSeq(body, "\n") {
		value, ok := strings.CutPrefix(line, "Build path:")
		if !ok {
			continue
		}
		p := strings.TrimSpace(value)
		if len(p) > 240 || len(paths) >= 32 || slices.Contains(paths, p) {
			return nil, fmt.Errorf("invalid, repeated or excess Build path %q", p)
		}
		for component := range strings.SplitSeq(p, "/") {
			if !pathPart.MatchString(component) || strings.HasSuffix(component, ".") || protectedBuildName(component) {
				return nil, fmt.Errorf("Build path %q needs literal non-hidden repository components", p)
			}
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("add one literal 'Build path: relative/file' line per authorized file to the Build description")
	}
	return paths, nil
}

func packetFor(id, base string, b bd.Bead) (buildPacket, error) {
	var p buildPacket
	if b.ID != id || !buildID.MatchString(id) || !buildID.MatchString(b.Parent) || (b.Kind != contract.KindBuild && b.Kind != contract.KindCritique) || b.Status != "in_progress" || b.Assignee == "" || bd.ClaimedElsewhere(b.Assignee) {
		return p, fmt.Errorf("expected this controller's claimed Build and its Checkpoint parent")
	}
	cp, err := bd.Show(b.Parent)
	if err != nil {
		return p, err
	}
	if cp.ID != b.Parent || cp.Kind != contract.KindCheckpoint || !(cp.Status == "open" || cp.Status == "in_progress") {
		return p, fmt.Errorf("expected active Checkpoint %s", b.Parent)
	}
	if cause, err := bd.PausedAncestor(b, bd.Show); err != nil || cause != "" {
		return p, fmt.Errorf("resolve pause or unreadable ancestor %q (%v)", cause, err)
	}
	for _, bead := range []bd.Bead{b, cp} {
		if bd.Paused(bead) {
			return p, fmt.Errorf("resolve pause on %s", bead.ID)
		}
		blockers, err := bd.OpenBlockers(bead.ID)
		if err != nil {
			return p, err
		}
		if len(blockers) > 0 {
			return p, fmt.Errorf("resolve blocker %s on %s", blockers[0].ID, bead.ID)
		}
	}
	drafts, err := bd.Drafts(id)
	if err != nil {
		return p, err
	}
	pivots, err := bd.PivotsDiscoveredFrom(id)
	if err != nil {
		return p, err
	}
	if len(drafts) > 0 || len(pivots) > 0 {
		return p, fmt.Errorf("resolve existing Build drafts or pivots before dispatch")
	}
	if b.Kind == contract.KindCritique {
		if _, ok := git.ParseBase(b.Description); ok {
			return p, fmt.Errorf("pinned rebase critiques require the normal conflict route")
		}
	}
	p = buildPacket{Slice: textOf(b), Checkpoint: cp.ID, Base: base, Branch: "effort/" + id, Context: contexts.Focus("", cp)}
	hasSlice := strings.TrimSpace(b.AcceptanceCriteria) != ""
	for line := range strings.SplitSeq(b.Description, "\n") {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "Build path:") {
			hasSlice = true
			break
		}
	}
	if !hasSlice {
		return p, fmt.Errorf("describe the Build slice or its acceptance criteria")
	}
	p.Paths, err = slicePaths(b.Description)
	if err != nil {
		return p, err
	}
	if name := bd.ContextOf(cp); name != "" {
		dir := contexts.Contexts(".")[name]
		if dir == "" || (contexts.RepoOf(cp) == "" && len(contexts.OutOfScope(p.Paths, path.Clean(dir))) != 0) {
			return p, fmt.Errorf("resolve Build paths outside Checkpoint context %q", name)
		}
	}
	cs, err := bd.Comments(id)
	if err != nil {
		return p, err
	}
	for _, c := range cs {
		p.Slice.Comments = append(p.Slice.Comments, c.Text)
	}
	specID, surgeries, err := intentOf(cp.ID)
	if err != nil {
		return p, err
	}
	if len(surgeries) > 0 || (specID == "" && cp.CausedBy != "") {
		return p, fmt.Errorf("resolve Surgery or missing Spec intent before building")
	}
	if specID != "" {
		spec, err := bd.Show(specID)
		if err != nil {
			return p, err
		}
		if spec.ID != specID || spec.Kind != contract.KindSpec || spec.Status != "closed" || strings.TrimSpace(spec.Description) == "" {
			return p, fmt.Errorf("expected a completed, nonempty Spec %s", specID)
		}
		origin, ok := strings.CutPrefix(spec.CloseReason, bd.SlicedReason+" ")
		if !ok || !buildID.MatchString(origin) || (cp.CausedBy == specID && origin != cp.ID) {
			return p, fmt.Errorf("verify the Spec's sliced Checkpoint before building")
		}
		body := textOf(spec)
		cs, err := bd.Comments(specID)
		if err != nil {
			return p, err
		}
		seen := map[string]bool{}
		for _, c := range cs {
			if !strings.HasPrefix(c.Text, "AMENDMENT") {
				continue
			}
			rest, ok := strings.CutPrefix(c.Text, "AMENDMENT (")
			pivotID, decision, split := strings.Cut(rest, "): ")
			if !ok || !split || !buildID.MatchString(pivotID) || strings.TrimSpace(decision) == "" {
				return p, fmt.Errorf("resolve malformed amendment on %s", specID)
			}
			if seen[pivotID] || len(seen) >= 64 {
				return p, fmt.Errorf("resolve duplicated or excess Spec amendments")
			}
			seen[pivotID] = true
			pivot, err := bd.Show(pivotID)
			if err != nil {
				return p, err
			}
			related, found, err := bd.PivotSpec(pivotID)
			if err != nil {
				return p, err
			}
			if pivot.ID != pivotID || pivot.Kind != contract.KindPivot || pivot.Status != "closed" || !strings.HasPrefix(pivot.CloseReason, bd.AmendedReason) || !found || related != specID {
				return p, fmt.Errorf("verify completed amendment %s for Spec %s", pivotID, specID)
			}
			body.Comments = append(body.Comments, c.Text)
		}
		p.Spec = &body
	}
	return p, nil
}

func (p buildPacket) prompt() (string, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	if len(data) > 64<<10 {
		return "", fmt.Errorf("reduce the Build packet to 64 KiB; nothing was truncated")
	}
	return fmt.Sprintf(`Implement only the Build in this controller packet. The latest approved amendment for an FR wins. This private checkout starts at the packet's Base. Edit only Paths, as regular files. Read project instructions, follow project review and approval requirements, use crew doc tdd.md, run the affected tests and full suite, then self-review using code-review.md. Remove test artifacts. Leave the edits uncommitted. Do not use bd, Dolt, remotes, staging, commits or mugicrew commands. The controller owns all graph and Git publication. If there are no edits and work is blocked, finish with HOLD and the reason. If you have made valid scoped edits but verification or independent review is pending, preserve the draft by returning the same three lines below, replacing READY with CHECKPOINT and describing the missing checks. The dispatcher retains the effort commit and keeps the checkpoint unchanged. Only after completing the slice and checks, finish with these three lines. Replace the bracketed fields with concise evidence (up to 1024 bytes each).
Checks: <checks run and results>
Review: <self-review findings and required review outcome>
READY %s %s

Controller packet:
%s`, p.Slice.ID, p.Base, data), nil
}

func protectedBuildName(part string) bool {
	switch strings.ToLower(part) {
	case "node_modules", "agents.md", "agents.override.md", "claude.md", "codeowners", "hooks":
		return true
	}
	return false
}
