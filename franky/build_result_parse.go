package franky

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
)

// errNoBuildResult is the answer when the final message holds no Build result object.
var errNoBuildResult = errors.New(`no structured Build result: end your final message with one JSON object that has "build_result", plain or in a trailing code fence, and nothing after it`)

// resultTail bounds how much of the final message buildResultLine scans for the object.
const resultTail = 32 << 10

// resultCandidates bounds how many "{" positions buildResultLine tries, newest first.
const resultCandidates = 64

// buildResultLine is the Build result object ending the worker's final message: the
// last JSON object that carries "build_result" and is followed by nothing but an
// optional closing code fence, however many lines it spans and whether or not a code
// fence wraps it. A message with none keeps last, the final non-blank line, which
// parseBuildResult then rejects with its own message.
func buildResultLine(output, last string) string {
	if len(output) > resultTail {
		output = output[len(output)-resultTail:]
	}
	for end, tried := len(output), 0; ; tried++ {
		i := strings.LastIndex(output[:end], "{")
		if i < 0 || tried == resultCandidates {
			return last
		}
		end = i
		dec := json.NewDecoder(strings.NewReader(output[i:]))
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			continue
		}
		if rest := strings.TrimSpace(output[i:][dec.InputOffset():]); rest != "" && rest != "```" {
			continue
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields["build_result"] == nil {
			continue
		}
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil {
			return last
		}
		return compact.String()
	}
}

var (
	checkFields   = []string{"name", "status", "evidence"}
	verdictFields = []string{"status", "evidence"}
	topFields     = []string{"build_result", "head", "checks", "build_check", "full_suite", "self_review", "no_change", "cause", "detail", "handoff"}
)

// schemaError names the first unknown or malformed field of the result object, with
// the fields that are allowed there, so the worker's retry can fix exactly that.
func schemaError(raw map[string]json.RawMessage) error {
	fields := topFields
	if string(raw["build_result"]) == `"queue-test"` {
		fields = []string{"build_result", "head", "command", "check", "attempt", "detail", "handoff"}
	}
	if err := unknownField("the Build result", raw, fields); err != nil {
		return err
	}
	for _, key := range []string{"build_check", "full_suite", "self_review"} {
		if err := objectFields(key, raw[key], verdictFields); err != nil {
			return err
		}
	}
	if err := objectFields("no_change", raw["no_change"], []string{"evidence"}); err != nil {
		return err
	}
	if rm, ok := raw["checks"]; ok {
		var items []json.RawMessage
		if json.Unmarshal(rm, &items) != nil {
			return errors.New(`"checks" must be an array of {"name","status","evidence"} objects`)
		}
		for i, item := range items {
			if err := objectFields(fmt.Sprintf("checks[%d]", i), item, checkFields); err != nil {
				return err
			}
		}
	}
	return nil
}

func objectFields(path string, rm json.RawMessage, allowed []string) error {
	if rm == nil {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(rm, &fields) != nil {
		return fmt.Errorf("%q must be an object with the fields %s", path, strings.Join(allowed, ", "))
	}
	return unknownField(path, fields, allowed)
}

func unknownField(path string, fields map[string]json.RawMessage, allowed []string) error {
	var bad []string
	for k := range fields {
		if !slices.Contains(allowed, k) {
			bad = append(bad, fmt.Sprintf("%q", k))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	slices.Sort(bad)
	return fmt.Errorf("%s has unknown field %s; its fields are %s", path, strings.Join(bad, ", "), strings.Join(allowed, ", "))
}

// checkProblem is what is wrong with the named check, or "". A passed check names its
// command and what it observed; not-applicable names why.
func checkProblem(name string, c *buildCheck, passedOnly bool) string {
	switch {
	case c == nil:
		return fmt.Sprintf("%q is missing", name)
	case !(name == "full_suite" && c.Status == "deferred") && c.Status != "passed" && (passedOnly || c.Status != "not-applicable"):
		want := `"passed" or "not-applicable"`
		if passedOnly {
			want = `"passed"`
		}
		return fmt.Sprintf("%q status is %q; it must be %s", name, c.Status, want)
	case !shortEvidence(c.Evidence):
		return fmt.Sprintf(`%q needs "evidence": the command run and what it observed (1 to 1024 characters)`, name)
	}
	return ""
}

func invalidResult(problem string) error {
	return errors.New("invalid structured Build result: " + problem)
}

func parseBuildResult(line string) (buildResult, error) {
	var report buildResult
	if len(line) == 0 || len(line) > 16<<10 {
		return report, errNoBuildResult
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &raw) != nil {
		return report, errNoBuildResult
	}
	if err := schemaError(raw); err != nil {
		return report, invalidResult(err.Error())
	}
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	// Keep advisory handoff fields out of the verification schema. A malformed
	// handoff cannot send an otherwise valid Build through verification again.
	encoded := struct {
		*buildResult
		Handoff json.RawMessage `json:"handoff"`
	}{buildResult: &report}
	if err := dec.Decode(&encoded); err != nil {
		return report, invalidResult(err.Error())
	}
	switch report.Status {
	case "queue-test":
		if !verifiedCommit.MatchString(report.Head) || report.Attempt < 1 || (report.Check == "") == (len(report.Command) == 0) || (len(report.Command) > 0 && report.Command[0] == "") {
			return report, invalidResult(`a queue-test result needs the full "head", either a planned "check" ID or a nonempty "command" argv array, and a positive "attempt"`)
		}
	case "ready", "verified":
		if report.Status == "ready" {
			if report.FullSuite != nil {
				return report, invalidResult("the controller owns full_suite for ready work")
			}
			// A worker can attest its own work, never a pending queue result.
			report.FullSuite = &buildCheck{Status: "deferred", Evidence: "Pending reviewed checks"}
		}
		if !verifiedCommit.MatchString(report.Head) {
			return report, invalidResult(`"head" must be the full 40- or 64-character output of git rev-parse HEAD`)
		}
		if len(report.Checks) == 0 {
			return report, invalidResult(`"checks" must list at least one required check`)
		}
		for _, p := range []string{
			checkProblem("self_review", report.SelfReview, true),
			checkProblem("build_check", report.BuildCheck, false),
			checkProblem("full_suite", report.FullSuite, false),
		} {
			if p != "" {
				return report, invalidResult(p)
			}
		}
		if report.Cause != "" || (report.Status != "ready" && report.Detail != "") {
			return report, invalidResult(`"cause" and "detail" belong to retry and hold results, not a verified one`)
		}
		if report.NoChange != nil && !shortEvidence(report.NoChange.Evidence) {
			return report, errors.New("no_change needs evidence naming where the scope already lives")
		}
		seen := make(map[string]bool, len(report.Checks))
		for i, check := range report.Checks {
			path := fmt.Sprintf("checks[%d]", i)
			name := strings.TrimSpace(check.Name)
			switch {
			case !shortEvidence(name):
				return report, invalidResult(path + ` needs a "name"`)
			case seen[name]:
				return report, invalidResult(fmt.Sprintf("%s repeats the check name %q; names are unique", path, name))
			}
			if p := checkProblem(path, &check, false); p != "" {
				return report, invalidResult(p)
			}
			seen[name] = true
		}
		var handoff *bd.Handoff
		if json.Unmarshal(encoded.Handoff, &handoff) == nil {
			report.Handoff = handoff
		}
	case "retry", "hold", "behind-mainline":
		// A hold also carries the evidence for the repair. The result envelope
		// already bounds it. Rejecting that evidence would discard Signal Drafts.
		if strings.TrimSpace(report.Detail) == "" {
			return report, invalidResult(`a ` + report.Status + ` result needs "detail": the blocker and the action required`)
		}
		if report.Status != "hold" && !shortEvidence(report.Detail) {
			return report, invalidResult(report.Status + " detail exceeds 1024 bytes")
		}
		if report.Head != "" || len(report.Checks) != 0 || report.SelfReview != nil || report.BuildCheck != nil || report.FullSuite != nil || report.NoChange != nil {
			return report, invalidResult(`a ` + report.Status + ` result carries only "build_result", "detail" and, where allowed, "cause"`)
		}
		if report.Status == "retry" {
			switch report.Cause {
			case "test-environment", "migration-conflict", "local-check":
			default:
				return report, invalidResult(fmt.Sprintf(`a retry result's "cause" must be test-environment, migration-conflict or local-check (got %q)`, report.Cause))
			}
		} else if report.Status == "hold" && report.Cause != "" && report.Cause != "technical-repair" {
			return report, invalidResult(`a hold result's optional "cause" must be technical-repair`)
		} else if report.Status == "behind-mainline" && report.Cause != "" {
			return report, invalidResult(fmt.Sprintf(`a %s result has no "cause"`, report.Status))
		}
	default:
		return report, invalidResult(fmt.Sprintf(`"build_result" must be queue-test, ready, verified, retry, hold or behind-mainline (got %q)`, report.Status))
	}
	return report, nil
}
