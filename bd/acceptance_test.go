package bd

import (
	"reflect"
	"testing"
)

func TestVerificationPlan(t *testing.T) {
	body := `Acceptance IDs: AC1 AC2 AC3 AC4 AC5 AC6 AC7
Verify AC7 | deployed | the deployed revision returns ready
Verify AC3 | corpus-db | the matching row is retained
Verify AC1 | project-files | the changed files pass lint
Verify AC1 | project-files | the changed files pass lint
Verify AC2 | corpus-connect | the transformed event has both fields
Verify AC2 | project-regression | the expected event is returned
Verify AC2 | corpus-connect | the transformed event has both fields
Verify AC4 | go test ./... | run arbitrary command
Verify AC5 | ci |
Verify AC6 | manual | the dialog closes without saving
Verify AC99 | project-files | undeclared criterion`
	want := []PlannedCheck{
		{ID: "AC1", Method: "project-files", Evidence: "the changed files pass lint"},
		{ID: "AC3", Method: "corpus-db", Evidence: "the matching row is retained"},
		{ID: "AC6", Method: "manual", Evidence: "the dialog closes without saving"},
		{ID: "AC7", Method: "deployed", Evidence: "the deployed revision returns ready"},
	}
	if got := VerificationPlan(body); !reflect.DeepEqual(got, want) {
		t.Fatalf("plan = %#v, want %#v", got, want)
	}
	for _, legacy := range []string{"Acceptance IDs: AC1", "Verify AC1 | project-files | no acceptance manifest"} {
		if got := VerificationPlan(legacy); len(got) != 0 {
			t.Fatalf("legacy Spec produced checks: %#v", got)
		}
	}
}

func TestProofMatchesSpec(t *testing.T) {
	ids, err := AcceptanceIDs("Acceptance IDs: AC1, AC2\nAcceptance IDs: AC1")
	if err != nil || len(ids) != 2 {
		t.Fatal(ids, err)
	}
	line := `{"head":"abc","suite":"passed run-34","evidence":{"AC1":"proof-101","AC2":"proof-101"}}`
	if err := CheckProof(line, "abc", ids, true); err != nil {
		t.Fatal(err)
	}
	if CheckProof(line, "xyz", ids, true) == nil || CheckProof(line, "abc", []string{"AC1", "AC3"}, true) == nil || CheckProof(`{"head":"abc","suite":"not-applicable no runner"}`, "abc", nil, true) == nil {
		t.Fatal("accepted incomplete or stale evidence")
	}
}

func TestCombinedSuiteNeedsNativeTreeWhenCorpusDeferred(t *testing.T) {
	cp := Bead{ID: "cp", Labels: []string{DeferredCorpus, DeferredSuite}}
	k := Bead{Kind: "critique", Status: "closed", Labels: []string{SuiteTree + "new", CorpusTree + "old"}}
	check := func(want bool) {
		t.Helper()
		if err := combinedProof(cp, []Bead{k}, "new", "pin"); (err == nil) != want {
			t.Fatal(k, err)
		}
	}
	check(false)
	k.Labels = append(k.Labels, CorpusTree+"new")
	check(true)
	k.Status = "open"
	check(false)
}
