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
		if len(tok) < 17 || seen[tok] {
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

// A token bd stored as a JSON number still reads back, and a minted token is never all
// digits (so bd never stores it as one).
func TestClaimTokenNumberAndLetterPrefix(t *testing.T) {
	b := Bead{Metadata: Meta{ClaimKey: []byte(`1234567890123456`)}}
	if got := ClaimTokenOf(b); got != "1234567890123456" {
		t.Errorf("ClaimTokenOf(number) = %q, want its digits", got)
	}
	for i := 0; i < 200; i++ {
		if tok := newClaimToken(); tok[0] != 'c' {
			t.Fatalf("token %q lacks the letter prefix", tok)
		}
	}
}
