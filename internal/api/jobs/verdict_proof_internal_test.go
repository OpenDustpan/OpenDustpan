package jobs

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestProofOfNeedsAGeneration sends each generation straight to proofOf, with a
// fresh fact that the binding of the cookie passed. The sealer and the binding
// also refuse a cookie with no generation, and this check does not rely on them.
func TestProofOfNeedsAGeneration(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		cookie, session, stored uint64
		want                    bool
	}{
		"the same generation":     {cookie: 2, session: 2, stored: 2, want: true},
		"no generation":           {cookie: 0, session: 2, stored: 2, want: false},
		"no generation anywhere":  {cookie: 0, session: 0, stored: 0, want: false},
		"an older cookie":         {cookie: 1, session: 2, stored: 2, want: false},
		"an older stored session": {cookie: 2, session: 1, stored: 2, want: false},
	} {
		at := time.Unix(100, 0)

		var (
			c      sessionauth.Caller
			access session.AccessClaims
		)

		access.Generation = tc.cookie
		c.Access = &access
		c.Fresh = sessionauth.FreshFact{MFAAt: time.Time{}, At: at, Kind: session.FreshSSO}
		c.Match.Owner.ID, c.Match.Owner.Kind, c.Match.Session.PrincipalID = "prn-1", principal.KindPerson, "prn-1"
		c.Match.Session.Generation, c.Match.Generation = tc.session, tc.stored
		c.Match.Policy = session.DefaultPolicy()

		got := proofOf(&c)
		if (got != nil) != tc.want || (got != nil && got.auth != job.ConfirmAuthSSO) {
			t.Errorf("%s: proof = %+v, want one: %t", name, got, tc.want)
		}
	}
}
