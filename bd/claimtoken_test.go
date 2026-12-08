package bd

import (
	"strings"
	"testing"
)

// Each claim mints its own token, and ClaimTokenOf reads it back from a bead's
// metadata; a bead no claim stamped reads "" (ADR 0470).
func TestClaimTokenRoundTrip(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		tok := newClaimToken()
		if len(tok) < 16 || seen[tok] {
			t.Fatalf("token %q: want a fresh token of at least 16 hex digits", tok)
		}
		seen[tok] = true
		raw := `"` + tok + `"`
		b := Bead{Metadata: Meta{ClaimKey: []byte(raw)}}
		if got := ClaimTokenOf(b); got != tok {
			t.Fatalf("ClaimTokenOf = %q, want %q", got, tok)
		}
	}
	for name, b := range map[string]Bead{
		"no metadata":  {},
		"other key":    {Metadata: Meta{"raise_checkpoint": []byte(`"x"`)}},
		"not a string": {Metadata: Meta{ClaimKey: []byte(`{"a":1}`)}},
	} {
		if got := ClaimTokenOf(b); got != "" {
			t.Errorf("%s: ClaimTokenOf = %q, want none", name, got)
		}
	}
	if !strings.HasPrefix(ClaimKey, "mugicrew") {
		t.Errorf("ClaimKey %q is not namespaced", ClaimKey)
	}
}
