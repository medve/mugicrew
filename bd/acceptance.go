package bd

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"regexp"
	"slices"
	"strings"
)

const CorpusTree = "corpus-db-tree:"
const DeferredCorpus = "suite:corpus-db"

func CombinedOwner(b Bead) bool {
	return b.Kind == contract.KindCritique && len(b.Metadata["combined_verification"]) > 0
}

const DeferredSuite = "suite:deferred"
const ProofRequired = "acceptance:required"

func RecordSuite(id, tree string, dbPassed bool, additional ...string) error {
	var labels []string
	for _, key := range append([]string{tree}, additional...) {
		labels = append(labels, SuiteTree+key)
		if dbPassed {
			labels = append(labels, CorpusTree+key)
		}
	}
	return core.AddLabels(id, labels...)
}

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

type PlannedCheck struct {
	ID, Method, Evidence string
}

// New Specs and corrections use the same four modes in every repository.
// Read published plans with ParsePlan so their original names and digests survive.
func ValidateNewPlan(body string) error {
	plan, err := ParsePlan(body, true)
	if err != nil {
		return err
	}
	for _, c := range plan {
		if legacyRepo(c.Method) != "" {
			return fmt.Errorf("replace legacy method %q with local, manual, ci or deployed and name the check in the outcome", c.Method)
		}
	}
	return nil
}

// A shared row expands to one obligation per criterion. Multiple observations
// can use the same mode. Only exact duplicates are redundant.
func ParsePlan(body string, required bool) ([]PlannedCheck, error) {
	ids, err := AcceptanceIDs(body)
	if err != nil {
		return nil, err
	}
	if required && len(ids) == 0 {
		return nil, errors.New("missing Acceptance IDs")
	}
	var plan []PlannedCheck
	seen := map[PlannedCheck]bool{}
	for _, line := range strings.Split(body, "\n") {
		raw, ok := strings.CutPrefix(strings.TrimSpace(line), "Verify ")
		if !ok {
			continue
		}
		parts := strings.SplitN(raw, "|", 3)
		if !required && (len(parts) != 3 || strings.TrimSpace(parts[2]) == "") {
			continue
		}
		if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
			return nil, fmt.Errorf("expected Verify <IDs> | method | outcome, got %q", line)
		}
		method, proof := strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
		if method != "local" && method != "manual" && method != "ci" && method != "deployed" && legacyRepo(method) == "" {
			if !required {
				continue
			}
			return nil, fmt.Errorf("unknown verification method %q", method)
		}
		names := strings.Fields(strings.ReplaceAll(parts[0], ",", " "))
		if len(names) == 0 {
			if !required {
				continue
			}
			return nil, errors.New("empty Verify IDs")
		}
		for _, id := range names {
			if !slices.Contains(ids, id) {
				if !required {
					continue
				}
				return nil, fmt.Errorf("undeclared Verify ID %q", id)
			}
			check := PlannedCheck{id, method, proof}
			if !seen[check] {
				seen[check] = true
				plan = append(plan, check)
			}
		}
	}
	if required {
		for _, id := range ids {
			if !slices.ContainsFunc(plan, func(c PlannedCheck) bool { return c.ID == id }) {
				return nil, fmt.Errorf("missing Verify row for %s", id)
			}
		}
	}
	return plan, nil
}

const ReviewedPlan = "verification_review_v1"

func PlanDigest(b Bead, base string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{b.ID, ContextOf(b), RepoStampOf(b), base, b.Title, b.Description}, "\x00"))))
}

// Compatibility only. Published checkpoints may carry additional checks here.
const Adoption = "verification_adoption_v1"

type AdoptedPlan struct {
	Base, Rows, Digest string
	Methods            bool
}

// ExplicitMethods distinguishes reviewed operation IDs from old, published
// plans that encoded additional gates in prose.
func ExplicitMethods(cp, spec Bead) bool {
	if raw := cp.Metadata[Adoption]; raw != nil {
		var a AdoptedPlan
		return json.Unmarshal(raw, &a) == nil && a.Methods
	}
	return strings.HasSuffix(string(spec.Metadata[ReviewedPlan]), `/methods"`)
}

func (a AdoptedPlan) DigestFor(cp string, s Bead) string {
	if a.Methods {
		cp += "\x00methods"
	}
	return PlanDigest(s, cp+"\x00"+a.Base+"\x00"+a.Rows)
}

func PlanRepo(b Bead) string {
	if repo := RepoStampOf(b); repo != "" {
		return repo
	}
	return ContextOf(b)
}

func NativeContext(b Bead) bool {
	name := ContextOf(b)
	return name == "caselaw-project" || name == "caselaw-corpus"
}

// AMENDMENT comments are part of the effective source, in creation order.
func VerificationSpec(id string) (Bead, error) {
	s, err := Show(id)
	if err != nil || !NativeContext(s) {
		return s, err
	}
	comments, err := Comments(id)
	if err != nil {
		return s, err
	}
	for _, c := range comments {
		if strings.HasPrefix(c.Text, "AMENDMENT (") {
			s.Description += "\n" + c.Text
		}
	}
	return s, nil
}

// Bind completed combined evidence to both the Git tree and the adopted plan.
func SuiteKey(cp Bead, tree string) string {
	var a AdoptedPlan
	if json.Unmarshal(cp.Metadata[Adoption], &a) != nil {
		return tree
	}
	// Pre-method adoptions once treated named gates as optional. Their old
	// aggregate label does not attest the required final operations.
	if !a.Methods {
		return ReviewedTree(tree, a.Digest+"/required-gates")
	}
	return ReviewedTree(tree, a.Digest)
}

// Include the verification policy when older proofs omitted required gates.
func SuiteDigest(spec Bead, base string) string {
	digest := PlanDigest(spec, base)
	if !ExplicitMethods(Bead{}, spec) {
		digest += "/required-gates"
	}
	return digest
}

// Keep the original tree label for Review. Only a plan-bound key can
// suppress work in a later effort, even when the old tree label exists.
func ReviewedTree(tree, digest string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(tree+"/"+digest)))
}

// A plan describes obligations. Only the evidence is bound to a revision.
// Keep reading old matching receipts. A changed scope can earn a fresh receipt
// without writing a replacement plan on the checkpoint.
func CombinedKey(cp, s Bead, base, tree string) string {
	if raw := cp.Metadata[Adoption]; raw != nil {
		var a AdoptedPlan
		if json.Unmarshal(raw, &a) == nil && a.Base == base && a.Digest == a.DigestFor(cp.ID, s) {
			return SuiteKey(cp, tree)
		}
		return ReviewedTree(tree, PlanDigest(s, base+"\x00"+string(raw)))
	}
	if s.Metadata[ReviewedPlan] == nil && !strings.Contains(s.Description, "Acceptance IDs:") {
		return tree
	}
	return ReviewedTree(tree, SuiteDigest(s, base))
}

func adoptionRows(rows string) ([]PlannedCheck, error) {
	for i, line := range strings.Split(rows, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "Verify ") && !strings.HasPrefix(line, "Acceptance IDs:") {
			return nil, fmt.Errorf("invalid adoption row %d: expected Acceptance IDs or Verify", i+1)
		}
	}
	return ParsePlan(rows, true)
}

func CheckpointPlan(cp, s Bead) ([]string, []PlannedCheck, error) {
	if raw := cp.Metadata[Adoption]; raw != nil {
		var a AdoptedPlan
		if json.Unmarshal(raw, &a) != nil || a.Base == "" || a.Digest == "" {
			return nil, nil, fmt.Errorf("unreadable legacy checks on %s", cp.ID)
		}
		plan, err := adoptionRows(a.Rows)
		if err != nil {
			return nil, nil, err
		}
		ids, _ := AcceptanceIDs(a.Rows)
		if a.Digest != a.DigestFor(cp.ID, s) {
			// An amendment can add criteria and checks. Read the union once,
			// retaining legacy-only obligations even for a Spec without IDs.
			body := a.Rows + "\n" + s.Description
			ids, err = AcceptanceIDs(body)
			if err != nil {
				return nil, nil, err
			}
			plan, err = ParsePlan(body, true)
		}
		return ids, plan, err
	}
	ids, err := AcceptanceIDs(s.Description)
	if err != nil {
		return nil, nil, err
	}
	plan, err := ParsePlan(s.Description, len(ids) > 0 || s.Metadata[ReviewedPlan] != nil || NativeContext(s))
	return ids, plan, err
}

// Only an intact legacy manual-only adoption can retire a stray local deferral.
func ObsoleteSuite(cp, s Bead, base string) bool {
	if !cp.HasLabel(DeferredSuite) || !cp.HasLabel(ProofRequired) || cp.HasLabel(DeferredCorpus) || NativeContext(cp) || NativeContext(s) {
		return false
	}
	var a AdoptedPlan
	if json.Unmarshal(cp.Metadata[Adoption], &a) != nil || !a.Methods || a.Base != base || a.Digest != a.DigestFor(cp.ID, s) {
		return false
	}
	plan, err := adoptionRows(a.Rows)
	return err == nil && !HasLocalMethod(plan)
}

var ErrAcceptanceGap = errors.New("unmapped acceptance criteria")
var ErrStaleProof = errors.New("acceptance requirements changed")

type Acceptance struct {
	IDs     []string
	Checks  []PlannedCheck
	Scope   string
	amended bool
}

func AcceptanceFor(cp Bead, id string) (Acceptance, error) {
	var a Acceptance
	if id == "" {
		if cp.HasLabel(ProofRequired) || cp.Metadata[Adoption] != nil {
			return a, fmt.Errorf("%w: missing Spec on %s", ErrAcceptanceGap, cp.ID)
		}
		return a, nil
	}
	s, err := VerificationSpec(id)
	if err != nil {
		return a, err
	}
	a.IDs, a.Checks, err = CheckpointPlan(cp, s)
	if err != nil {
		return a, fmt.Errorf("%w: %v", ErrAcceptanceGap, err)
	}
	if len(a.IDs) == 0 && (cp.HasLabel(ProofRequired) || NativeContext(cp)) {
		return a, fmt.Errorf("%w: missing IDs for %s", ErrAcceptanceGap, id)
	}
	a.Scope = PlanDigest(s, string(cp.Metadata[Adoption]))
	a.amended = strings.Contains(s.Description, "\nAMENDMENT (")
	return a, nil
}

// Bind the receipt, never permission to start, to the effective Spec.
// Legacy proofs have no scope field and cannot cover amendments.
func (a Acceptance) Check(packet Bead, pin string, deferred bool) error {
	line, err := PacketProof(packet)
	if err != nil {
		return err
	}
	var p AcceptanceProof
	if json.Unmarshal([]byte(line), &p) == nil && (p.Scope != "" && p.Scope != a.Scope || p.Scope == "" && a.amended) {
		return ErrStaleProof
	}
	return CheckProof(line, pin, a.IDs, deferred)
}

const ReceiptPrefix = "Acceptance proof: "

// NewReviewNote says why a Checkpoint with required proof gets a Review instead of a
// carried Approval. It asks for a verdict on the new revision, not for new test runs.
const NewReviewNote = "Review this revision: no earlier Approval carries over. A check result carries over when its inputs are unchanged."

type AcceptanceProof struct {
	Scope    string            `json:"scope,omitempty"`
	Head     string            `json:"head"`
	Suite    string            `json:"suite"`
	Evidence map[string]string `json:"evidence"`
}

func CheckProof(line, pin string, ids []string, deferred bool) error {
	var p AcceptanceProof
	if len(line) > 16384 || json.Unmarshal([]byte(line), &p) != nil || p.Head != pin || pin == "" || len(strings.TrimSpace(p.Suite)) < 8 {
		return fmt.Errorf("missing pinned acceptance proof or suite reference")
	}
	sep := strings.IndexAny(p.Suite, " \t")
	if sep < 0 {
		return fmt.Errorf("invalid suite evidence")
	}
	status := strings.TrimSuffix(p.Suite[:sep], ":")
	ref := strings.TrimSpace(p.Suite[sep+1:])
	if ref == "" || strings.HasPrefix(ref, ":") {
		return fmt.Errorf("invalid suite evidence")
	}
	first := strings.TrimSuffix(strings.Fields(ref)[0], ":")
	switch strings.ToLower(first) {
	case "failed", "not-applicable", "skipped":
		return fmt.Errorf("ambiguous suite evidence")
	}
	if deferred && status != "passed" {
		return fmt.Errorf("deferred coverage requires a passing combined suite")
	}
	if status != "passed" && status != "not-applicable" {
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
	return checkCombined(cp, repo, pin, nil)
}

// CombinedCarrier is a hint for Review. The approval gate checks the live tree again.
func CombinedCarrier(cp Bead, repo git.Repo, pin string) string {
	var id string
	if checkCombined(cp, repo, pin, &id) != nil {
		return ""
	}
	return id
}

func checkCombined(cp Bead, repo git.Repo, pin string, carrier *string) error {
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
	id, found, err := SpecOf(cp.ID)
	if err != nil {
		return err
	}
	var spec Bead
	if found {
		spec, err = VerificationSpec(id)
		if err != nil {
			return err
		}
	}
	if cp.Metadata[Adoption] == nil && spec.Metadata[ReviewedPlan] == nil && !strings.Contains(spec.Description, "Acceptance IDs:") {
		return findCombined(cp, kids, tree, pin, carrier)
	}
	base, err := repo.MergeBase(repo.Mainline(), pin)
	if err != nil {
		return err
	}
	return findCombined(cp, kids, CombinedKey(cp, spec, base, tree), pin, carrier)
}

var ErrMissingSuite = errors.New("combined local suite missing")

func combinedProof(cp Bead, kids []Bead, tree, pin string) error {
	return findCombined(cp, kids, tree, pin, nil)
}
func findCombined(cp Bead, kids []Bead, tree, pin string, carrier *string) error {
	for _, k := range kids {
		if cp.HasLabel(DeferredCorpus) && !k.HasLabel(CorpusTree+tree) {
			continue
		}
		if k.Status == "closed" && (k.Kind == contract.KindBuild || k.Kind == contract.KindCritique || k.Kind == contract.KindConflict) && k.HasLabel(SuiteTree+tree) {
			if carrier != nil {
				*carrier = k.ID
			}
			return nil
		}
	}
	return fmt.Errorf("%w for %s at %s", ErrMissingSuite, cp.ID, pin)
}

// Approval writes a packet around Review's immutable, revision-bound evidence.
// Preserve the original across edits, including an interrupted session.
const ReviewProof = "review_proof"

func PacketProof(a Bead) (string, error) {
	var written, saved string
	for l := range strings.SplitSeq(a.Description, "\n") {
		if raw, ok := strings.CutPrefix(l, ReceiptPrefix); ok {
			if written != "" || strings.TrimSpace(raw) == "" {
				return "", fmt.Errorf("invalid or duplicate acceptance proof")
			}
			written = raw
		}
	}
	if raw, ok := a.Metadata[ReviewProof]; ok {
		if json.Unmarshal(raw, &saved) != nil || saved == "" || written != "" && !sameJSON(written, saved) {
			return "", fmt.Errorf("approval changed the reviewed proof")
		}
		return saved, nil
	}
	return written, nil
}

// sameJSON ignores escaping and spacing: a rewritten packet can turn \u003c into <
// without changing the proof. It compares tokens, because a parsed map hides a
// duplicate key. Text that is not JSON must match exactly.
func sameJSON(a, b string) bool {
	if a == b {
		return true
	}
	x, y := json.NewDecoder(strings.NewReader(a)), json.NewDecoder(strings.NewReader(b))
	x.UseNumber()
	y.UseNumber()
	for {
		s, errX := x.Token()
		t, errY := y.Token()
		if errX != nil || errY != nil {
			return errX == io.EOF && errY == io.EOF
		}
		if s != t {
			return false
		}
	}
}

func HasLocalMethod(plan []PlannedCheck) bool {
	return slices.ContainsFunc(plan, func(c PlannedCheck) bool { return c.Method != "manual" && c.Method != "ci" && c.Method != "deployed" })
}

// Only old plans encoded a repository in the method name. Use this mapping
// to repair incompatible rows without rewriting a valid published plan.
func legacyRepo(method string) string {
	switch method {
	case "infra-check":
		return "caselaw-infra-repos"
	case "manage-web", "manage-validate":
		return "caselaw-manage"
	case "project-files", "project-full", "project-paired", "project-upgrade", "project-browse", "project-worker-integration", "project-regression":
		return "caselaw-project"
	case "corpus-check", "corpus-connect", "corpus-db", "corpus-api", "pacerprep", "pacerexec", "historylock", "reviewcopy", "prodshape":
		return "caselaw-corpus"
	}
	return ""
}
