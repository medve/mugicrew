package bd

import (
	"encoding/json"
	"log/slog"
	"strings"

	"jayulabs.org/mugicrew/contract"
)

// Handoff is a navigation aid, never a grant, a verification verdict or a graph edge.
type Handoff struct {
	Head         string `json:"head,omitempty"`
	Verification string `json:"verification,omitempty"`
	Artifact     string `json:"artifact,omitempty"`
	Next         string `json:"next,omitempty"`
	Owner        string `json:"owner,omitempty"`
	Decisions    string `json:"decisions,omitempty"`
	Research     string `json:"research,omitempty"`
	Checkout     string `json:"checkout,omitempty"`
}

const HandoffPrefix = "MugiCrew handoff "

func HandoffLine(h Handoff) string {
	// Omit oversized identifiers rather than pointing to a different revision or owner.
	for _, p := range []*string{&h.Head, &h.Owner, &h.Checkout} {
		if len(*p) > 512 {
			*p = ""
		}
	}
	for _, p := range []*string{&h.Verification, &h.Artifact, &h.Next, &h.Decisions, &h.Research} {
		if len(*p) > 512 {
			*p = strings.ToValidUTF8((*p)[:508], "") + "..."
		}
	}
	b, _ := json.Marshal(h)
	return HandoffPrefix + string(b)
}

func RecordHandoff(id string, h Handoff) error {
	return AddComment(id, HandoffLine(h))
}

// PublishHandoff runs only after a successful close. Losing a convenience
// summary cannot reverse publication or trigger a second implementation.
func PublishHandoff(id string, h Handoff) {
	if err := RecordHandoff(id, h); err != nil {
		slog.Warn("handoff.write_failed", "bead", id)
	}
	if strings.TrimSpace(h.Next) != "" && strings.TrimSpace(h.Owner) == "" {
		slog.Warn("handoff.unowned", "bead", id)
	}
}

func CloseWithHandoffOnPublish(ctx contract.Ctx, id, reason string, h Handoff) error {
	if err := CloseOnPublish(ctx, id, reason, nil); err != nil {
		return err
	}
	if p, ok := ctx.(interface{ HandoffOnPublish(Handoff) }); ok {
		p.HandoffOnPublish(h)
	} else if _, deferred := ctx.(contract.Publisher); !deferred {
		PublishHandoff(id, h)
	}
	return nil
}
