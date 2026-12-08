package bd

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
)

// ClaimKey is the bead metadata key a claim stamps its execution token under. The
// token is minted by Claim and written in the same atomic bd update as the status
// compare-and-swap, so a claimed bead always names the claim that took it. A later
// claim (after a release, a recover or an abort) overwrites it. An execution reads
// its own token once, right after it claims (ClaimTokenOf), and compares it again
// before it applies a result: a different token means a newer execution owns the
// bead and the result is stale (ADR 0470).
const ClaimKey = "mugicrew_claim"

// newClaimToken mints a claim's execution token.
func newClaimToken() string {
	var r [8]byte
	rand.Read(r[:]) // never fails (crypto/rand, go1.24+)
	return hex.EncodeToString(r[:])
}

// ClaimTokenOf is the execution token b's last claim stamped, "" for a bead no
// claim here has stamped (born before ADR 0470, or never claimed).
func ClaimTokenOf(b Bead) string {
	raw, ok := b.Metadata[ClaimKey]
	if !ok {
		return ""
	}
	var tok string
	if json.Unmarshal(raw, &tok) != nil {
		return ""
	}
	return tok
}

// ClaimTokenEnv carries an execution's claim token into the processes it launches (the
// reconcile child, a hand-run's session), so the session wrapper can fence the session's
// result against the bead's current claim (ADR 0470).
const ClaimTokenEnv = "MUGICREW_CLAIM"
