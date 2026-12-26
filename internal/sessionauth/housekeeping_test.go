package sessionauth_test

import (
	"errors"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestRefusesHousekeepingSubjects proves the layer of the session check: a
// session whose owner has the subject of a housekeeping principal, or the
// reserved prefix in any case, authenticates nothing and returns no
// principal.
func TestRefusesHousekeepingSubjects(t *testing.T) {
	t.Parallel()

	secret := newSecret(t)

	for _, subject := range []string{
		"housekeeping:artifact-sweep",
		"Housekeeping:token-sweep",
		"HOUSEKEEPING:",
		"housekeeping:unknown",
	} {
		match := aliceMatch()
		match.Owner.Subject = subject

		c := newChecker(t, &fakeSessions{err: nil, match: match, entry: noEntry(), signOut: false, calls: 0})

		p, _, err := c.Authenticate(request(t, http.MethodGet, secret.Reveal(), nil))
		if !errors.Is(err, identity.ErrUnauthenticated) || !errors.Is(err, principal.ErrHousekeepingPrincipal) {
			t.Errorf("subject %q: err = %v, want ErrUnauthenticated and ErrHousekeepingPrincipal", subject, err)
		}

		if p.Subject != "" || p.Admin {
			t.Errorf("subject %q: a refused session returned the principal %+v", subject, p)
		}
	}
}
