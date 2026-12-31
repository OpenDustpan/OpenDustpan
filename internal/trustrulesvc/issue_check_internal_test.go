package trustrulesvc

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
)

// nilCheckReach is a reach port that answers no issue check.
type nilCheckReach struct{}

func (nilCheckReach) CheckReach(context.Context, identity.Principal, string) error { return nil }

func (nilCheckReach) RuleIssueCheck(context.Context, identity.Principal, string) accesstoken.IssueCheck {
	return nil
}

// TestIssueCheckFailsClosed sends each guard of issueCheck its hostile input
// alone, as if checkReach before the write had passed: a service with no
// reach port, and a port that answers no check. Each check refuses the
// write with ErrReachUnchecked and identity.ErrDenied.
func TestIssueCheckFailsClosed(t *testing.T) {
	t.Parallel()

	caller := identity.Principal{
		Subject: "ada", DisplayName: "ada", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialSession, JobID: "",
	}

	for name, reach := range map[string]Reach{"no reach port": nil, "no issue check": nilCheckReach{}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := &Service{
				store: nil, bundles: nil, sessions: nil, namespaces: nil, principals: nil, authz: nil, reach: reach,
				ownIssuer: nil, ownURLs: nil, checkURL: nil, now: nil, freshGuard: freshstep.Guard{},
				signInCheck: nil,
			}

			check := s.issueCheck(t.Context(), caller, "prn-worker")
			if check == nil {
				t.Fatal("issueCheck = nil, want a check that refuses")
			}

			err := check(t.Context(), nil)
			if !errors.Is(err, ErrReachUnchecked) || !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("check = %v, want ErrReachUnchecked and identity.ErrDenied", err)
			}
		})
	}
}
