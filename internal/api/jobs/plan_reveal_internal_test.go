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

	var (
		h      Handler
		person identity.Principal
	)

	h.freshGuard = newDestroyFreshGuard(nil)
	h.clock = time.Now
	person.Kind, person.Credential = identity.KindPerson, identity.CredentialSession

	proof := &verdictProof{owner: "", at: time.Now(), auth: job.ConfirmAuth(""), window: time.Hour}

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

			var target target

			p := person
			tc.change(&p)
			target.proof = tc.proof

			if err := h.checkRevealFresh(t.Context(), p, &target); (err == nil) != tc.allowed {
				t.Errorf("checkRevealFresh = %v, want allowed %v", err, tc.allowed)
			}
		})
	}
}
