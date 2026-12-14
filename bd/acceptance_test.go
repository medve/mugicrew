package bd

import "testing"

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
