package bd

import (
	"encoding/json"
	"fmt"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"regexp"
	"strings"
)

const DeferredSuite = "suite:deferred"
const ProofRequired = "acceptance:required"

func Protected(cp Bead) bool { return cp.HasLabel(DeferredSuite) || cp.HasLabel(ProofRequired) }

var criterionID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,39}$`)

// The Spec is the source of required IDs, not the agent's list of checks.
// Earlier Specs have no manifest and retain the original verification policy.
func AcceptanceIDs(body string) ([]string, error) {
	var ids []string
	seen := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		raw, ok := strings.CutPrefix(strings.TrimSpace(line), "Acceptance IDs:")
		if !ok {
			continue
		}
		names := strings.Fields(strings.ReplaceAll(raw, ",", " "))
		if len(names) == 0 {
			return nil, fmt.Errorf("empty Acceptance IDs")
		}
		for _, name := range names {
			if !criterionID.MatchString(name) {
				return nil, fmt.Errorf("invalid acceptance ID %q", name)
			}
			if !seen[name] {
				ids = append(ids, name)
				seen[name] = true
			}
		}
	}
	return ids, nil
}

func SpecAcceptance(id string) ([]string, error) {
	if id == "" {
		return nil, nil
	}
	b, err := Show(id)
	if err != nil {
		return nil, err
	}
	return AcceptanceIDs(b.Description)
}

const ReceiptPrefix = "Acceptance proof: "

type AcceptanceProof struct {
	Head     string            `json:"head"`
	Suite    string            `json:"suite"`
	Evidence map[string]string `json:"evidence"`
}

func CheckProof(line, pin string, ids []string, deferred bool) error {
	var p AcceptanceProof
	if len(line) > 16384 || json.Unmarshal([]byte(line), &p) != nil || p.Head != pin || pin == "" || len(strings.TrimSpace(p.Suite)) < 8 {
		return fmt.Errorf("missing pinned acceptance proof or suite reference")
	}
	if deferred && !strings.HasPrefix(p.Suite, "passed ") {
		return fmt.Errorf("deferred coverage requires a passing combined suite")
	}
	if !strings.HasPrefix(p.Suite, "passed ") && !strings.HasPrefix(p.Suite, "not-applicable ") {
		return fmt.Errorf("invalid suite evidence")
	}
	if len(p.Evidence) != len(ids) {
		return fmt.Errorf("acceptance coverage mismatch")
	}
	for _, id := range ids {
		if len(strings.TrimSpace(p.Evidence[id])) < 8 {
			return fmt.Errorf("missing evidence for %s", id)
		}
	}
	return nil
}

// A squash changes the commit ID. Use the exact tree for local suite coverage,
// then bind the independent review receipt to the resulting commit.
const SuiteTree = "suite-tree:"

func CheckCombinedTree(cp Bead, repo git.Repo, pin string) error {
	if !cp.HasLabel(DeferredSuite) {
		return nil
	}
	tree, err := repo.Head(pin + "^{tree}")
	if err != nil {
		return err
	}
	kids, err := ListChildren(cp.ID)
	if err != nil {
		return err
	}
	for _, k := range kids {
		if k.Status == "closed" && (k.Kind == contract.KindBuild || k.Kind == contract.KindCritique || k.Kind == contract.KindConflict) && k.HasLabel(SuiteTree+tree) {
			return nil
		}
	}
	return fmt.Errorf("combined local suite missing for %s at %s", cp.ID, pin)
}

func CheckPacketProof(body, pin string, ids []string, deferred bool) error {
	for _, l := range strings.Split(body, "\n") {
		if raw, ok := strings.CutPrefix(l, ReceiptPrefix); ok {
			return CheckProof(raw, pin, ids, deferred)
		}
	}
	return fmt.Errorf("missing acceptance proof at %s", pin)
}
