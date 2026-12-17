package bd

import (
	"encoding/json"
	"testing"
)

func TestVerificationPlan(t *testing.T) {
	body := "Acceptance IDs: AC1 AC2 AC3 AC4\nVerify AC1 AC2,AC3 AC4 | manual | visible\nVerify AC2 | ci | green"
	plan, err := ParsePlan(body, true)
	if err != nil || len(plan) != 5 || plan[3].ID != "AC4" || plan[4].Method != "ci" {
		t.Fatal(plan, err)
	}
	if legacy, err := ParsePlan(body+"\nVerify unknown | unsupported | ignore\nVerify bad", false); err != nil || len(legacy) != 5 {
		t.Fatal(legacy, err)
	}
	for _, bad := range []string{"", "Acceptance IDs: AC1", body + "\nVerify AC1 | run shell | unsafe", body + "\nVerify AC5 | manual | missing", body + "\nVerify AC1 | ci |"} {
		if _, err := ParsePlan(bad, true); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestPlanModesAndIndependentOutcomes(t *testing.T) {
	const body = "Acceptance IDs: A B\nVerify A B | local | first\nVerify B | local | second\nVerify B | local | first\nVerify B | ci | job A\nVerify B | ci | job B\nVerify A | manual | inspect\nVerify B | deployed | observe"
	if err := ValidateNewPlan(body); err != nil {
		t.Fatal(err)
	}
	for _, strict := range []bool{false, true} {
		got, err := ParsePlan(body, strict)
		if err != nil || len(got) != 7 || got[1].ID != "B" || got[2].Evidence != "second" || got[4].Evidence != "job B" || !HasLocalMethod(got) || HasLocalMethod(got[3:]) {
			t.Fatal(got, err)
		}
	}
	const old = "Acceptance IDs: A\nVerify A | corpus-db | pgTAP"
	if ValidateNewPlan(old) == nil {
		t.Fatal("new plans must use modes")
	}
	plan, err := ParsePlan(old, true)
	if err != nil || len(plan) != 1 || plan[0].Method != "corpus-db" {
		t.Fatal("lost legacy method or repository check", plan, err)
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

func TestSuiteDelimiterAndPacket(t *testing.T) {
	for _, tc := range []struct {
		status string
		ok     bool
	}{
		{"passed deferred combined suite run-34", true}, {`passed\trun`, true}, {"passed ref", true}, {"passed: ref", true}, {"passed:  ref", true}, {"passed:ref", false}, {"passed :", false}, {"passed: ", false}, {"passed:: ref", false}, {"passed: failed run", false}, {"failed ref", false}, {"not-applicable none", false},
	} {
		line := `{"head":"abc","suite":"` + tc.status + `","evidence":{"A":"proof-101"}}`
		a := Bead{Description: ReceiptPrefix + line}
		if err := (Acceptance{IDs: []string{"A"}}).Check(a, "abc", true); (err == nil) != tc.ok {
			t.Errorf("%q: %v", tc.status, err)
		}
		if (Acceptance{IDs: []string{"A"}}).Check(a, "xyz", true) == nil || (Acceptance{IDs: []string{"B"}}).Check(a, "abc", true) == nil {
			t.Fatal("stale or incomplete proof")
		}
	}
}

func TestLegacyScopeAndFreshCombinedReceipt(t *testing.T) {
	s := Bead{ID: "s", Description: "Acceptance IDs: A\nVerify A | manual | page"}
	cp := Bead{ID: "cp", Labels: []string{ProofRequired, DeferredSuite}}
	a := AdoptedPlan{Base: "old", Rows: s.Description + "\nVerify A | ci | job", Methods: true}
	a.Digest = a.DigestFor(cp.ID, s)
	raw, _ := json.Marshal(a)
	cp.Metadata = Meta{Adoption: raw}
	if !ObsoleteSuite(cp, s, "old") || ObsoleteSuite(cp, s, "new") {
		t.Fatal("wrong manual-only exemption")
	}
	cp.Labels = append(cp.Labels, DeferredCorpus)
	if ObsoleteSuite(cp, s, "old") {
		t.Fatal("waived Corpus")
	}
	old := CombinedKey(cp, s, "old", "tree")
	if old != SuiteKey(cp, "tree") {
		t.Fatal("lost existing receipt")
	}
	fresh := CombinedKey(cp, s, "new", "tree")
	if fresh == old || fresh == CombinedKey(cp, s, "new", "different") {
		t.Fatal("stale receipt")
	}
	s.Description += "\nAMENDMENT (decision)\nVerify A | local | test"
	ids, checks, err := CheckpointPlan(cp, s)
	if err != nil || len(ids) != 1 || len(checks) != 3 || CombinedKey(cp, s, "new", "tree") == fresh {
		t.Fatal("obligation lost", checks, err)
	}
	s.Description += "\nAcceptance IDs: B"
	if _, _, err := CheckpointPlan(cp, s); err == nil {
		t.Fatal("lost criterion")
	}
	s.Description += "\nVerify B | ci | smoke"
	if ids, checks, err := CheckpointPlan(cp, s); err != nil || len(ids) != 2 || len(checks) != 4 {
		t.Fatal(ids, checks, err)
	}
}
