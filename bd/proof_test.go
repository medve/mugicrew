package bd

import (
	"encoding/json"
	"testing"
)

func TestPacketProofIgnoresJSONEscaping(t *testing.T) {
	saved := `{"checks":[{"name":"a \u003c b","count":12345678901234567890}]}`
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, written string
		ok            bool
	}{
		{"unchanged", saved, true},
		{"escape rewritten", `{"checks":[{"name":"a < b","count":12345678901234567890}]}`, true},
		{"value changed", `{"checks":[{"name":"a > b","count":12345678901234567890}]}`, false},
		{"last digit changed", `{"checks":[{"name":"a < b","count":12345678901234567891}]}`, false},
		{"field dropped", `{"checks":[{"name":"a < b"}]}`, false},
		{"duplicate key", `{"checks":[{"name":"failed","name":"a < b","count":12345678901234567890}]}`, false},
		{"cut short", `{"checks":[{"name":"a < b","count":12345678901234567890}]`, false},
		{"text added", saved + ` {}`, false},
		{"not JSON", `a < b`, false},
	} {
		a := Bead{Description: ReceiptPrefix + tc.written, Metadata: map[string]json.RawMessage{ReviewProof: raw}}
		got, err := PacketProof(a)
		if (err == nil) != tc.ok || tc.ok && got != saved {
			t.Errorf("%s: got %q, %v", tc.name, got, err)
		}
	}
}
