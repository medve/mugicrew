package bd

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// ErrSuperseded is a session's result refused because a newer execution holds the bead
// (ADR 0470). RunSession returns it even when the newer execution closed the bead.
var ErrSuperseded = errors.New("superseded by a newer execution")

// ClaimKey is the bead metadata key a claim stamps its execution token under. The
// token is minted by Claim and written in the same atomic `bd update` as the status
// compare-and-swap, so a claimed bead always names the claim that took it. A later
// claim (after a release, a recover or an abort) overwrites it. An execution reads
// its own token once, right after it claims (ClaimTokenOf), and compares it again
// before it applies a result: a different token means a newer execution owns the
// bead and the result is stale (ADR 0470).
const ClaimKey = "mugicrew_claim"

// ClaimTokenEnv carries an execution's claim token into the processes it launches (the
// reconcile child, a hand-run's session, a HITL pane's agent), so a nested verb reads
// as inside the claim and the session wrapper can fence the session's result against
// the bead's current claim (ADR 0470).
const ClaimTokenEnv = "MUGICREW_CLAIM"

// newClaimToken mints a claim's execution token: a letter, then 16 hex digits. bd stores
// a --set-metadata value that reads as a number as a JSON number, so an all-digit token
// would come back as 1.2345e15; the letter keeps it a string.
func newClaimToken() string {
	var r [8]byte
	rand.Read(r[:]) // never fails (crypto/rand, go1.24+)
	return "c" + hex.EncodeToString(r[:])
}

// ClaimTokenOf is the execution token b's last claim stamped, "" for a bead no claim
// here has stamped (born before ADR 0470, or never claimed). A token bd stored as a
// JSON number (a value that read as one) is read back as its digits.
func ClaimTokenOf(b Bead) string {
	raw, ok := b.Metadata[ClaimKey]
	if !ok {
		return ""
	}
	var tok string
	if json.Unmarshal(raw, &tok) == nil {
		return tok
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&n) == nil {
		return n.String()
	}
	return ""
}

// ClaimSuperseded re-reads bead id and reports the token of a newer claim: owner is
// the bead's current token and stale is true when it is present and differs from
// token, the claim the caller ran under. An empty token, a bead with no token and a
// failed read are never stale: a missing proof of ownership is not a reason to drop a
// result. cur is the bead as read (zero when the read failed).
func ClaimSuperseded(id, token string) (cur Bead, owner string, stale bool) {
	if token == "" {
		return Bead{}, "", false
	}
	cur, err := Show(id)
	if err != nil {
		return Bead{}, "", false
	}
	owner = ClaimTokenOf(cur)
	return cur, owner, owner != "" && owner != token
}

// CurrentClaimToken is the token of id's claim as it stands: "" when the bead is not
// in_progress, carries no token or cannot be read. A launcher that holds a claim reads it
// right after claiming, to hand its agent (ClaimTokenEnv).
func CurrentClaimToken(id string) string {
	b, err := Show(id)
	if err != nil || b.Status != "in_progress" {
		return ""
	}
	return ClaimTokenOf(b)
}
