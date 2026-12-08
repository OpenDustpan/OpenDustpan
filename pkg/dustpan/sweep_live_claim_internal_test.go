package dustpan

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// TestCheckLiveClaimRefusesTokenZero sends a stored claim with token 0 and a
// request with token 0 straight to the live-claim check. Owner, operation and
// expiry all match, so only the token-zero clause refuses the claim: a stored
// claim that was never taken must not match a request that carries no token.
func TestCheckLiveClaimRefusesTokenZero(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	claim := durable.Claim{
		Operation: "op-1", Owner: "runner-1", Token: 0, ExpiresAt: now.Add(time.Minute),
	}
	var op durable.Operation
	op.Claim = claim

	err := checkLiveClaim(op, claim, now)
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("checkLiveClaim with stored token 0 and request token 0 = %v, want durable.ErrClaimLost", err)
	}
}
