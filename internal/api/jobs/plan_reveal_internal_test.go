package jobs

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestCheckRevealFreshNeedsTheSessionOfAPerson sends a fresh proof with a
// principal that may not hold one, straight to the check.
func TestCheckRevealFreshNeedsTheSessionOfAPerson(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000_000, 0)

	var (
		h      Handler
		person identity.Principal
	)

	h.freshGuard = newDestroyFreshGuard(nil)
	h.clock = func() time.Time { return now }
	person.Kind, person.Credential = identity.KindPerson, identity.CredentialSession

	proof := &verdictProof{owner: "", at: now, auth: job.ConfirmAuth(""), window: time.Hour}

	for name, tc := range map[string]struct {
		change  func(p *identity.Principal)
		proof   *verdictProof
		allowed bool
	}{
		"the session of a person": {func(*identity.Principal) {}, proof, true},
		"no proof":                {func(*identity.Principal) {}, nil, false},
		"another credential":      {func(p *identity.Principal) { p.Credential = "" }, proof, false},
		"no person":               {func(p *identity.Principal) { p.Kind = "" }, proof, false},
		"an access token":         {func(p *identity.Principal) { p.TokenID = "tok-1" }, proof, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var unit target

			p := person
			tc.change(&p)
			unit.proof = tc.proof

			if err := h.checkRevealFresh(t.Context(), p, &unit); (err == nil) != tc.allowed {
				t.Errorf("checkRevealFresh = %v, want allowed %v", err, tc.allowed)
			}
		})
	}
}
