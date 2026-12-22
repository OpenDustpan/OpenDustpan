package limitgroups_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/limitgroups"
	"opendustpan.org/opendustpan/pkg/identity"
)

// reachAuthorizer answers err to each call of Authorize and counts the calls.
// Any other call panics.
type reachAuthorizer struct {
	identity.Authorizer

	err   error
	calls *int
}

func (a reachAuthorizer) Authorize(_ context.Context, _ identity.Principal, action identity.Action,
	obj identity.Object,
) error {
	*a.calls++

	if action != identity.ActionServerManageGroups || obj != identity.ServerObject() {
		return errUnexpected
	}

	return a.err
}

// reachCaller returns the author of an access limit.
func reachCaller(admin bool) identity.Principal {
	return identity.Principal{
		Subject: "bo", DisplayName: "", Admin: admin, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

// errDecision is the error of an access decision that fails.
var errDecision = errors.New("decision failed")

// errUnexpected is the answer to a call for another action or object.
var errUnexpected = errors.New("unexpected action or object")

// TestReachRefusesAnAuthorWhoMayNotManageGroups sends hostile authors and
// texts straight to the adapter, as if the service and the route skipped
// their own checks.
func TestReachRefusesAnAuthorWhoMayNotManageGroups(t *testing.T) {
	t.Parallel()

	named := `forbid (principal, action, resource) unless { principal in OpenDustpan::Group::"grp-1" };`
	scoped := `forbid (principal in OpenDustpan::Group::"grp-1", action, resource);`
	none := `forbid (principal, action, resource) when { context.refProtected };`
	hidden := `forbid (principal, action, resource) unless { principal in ` +
		`(if true then OpenDustpan::Group::"grp-1" else OpenDustpan::Group::"grp-1") };`

	cases := []struct {
		name      string
		text      string
		admin     bool
		nilAuthz  bool
		authzErr  error
		want      error
		notWant   error
		wantCalls int
	}{
		{"a text with no group needs no decision", none, false, false, identity.ErrDenied, nil, nil, 0},
		{"an author who may manage groups names a group", named, false, false, nil, nil, nil, 1},
		{"a site administrator names a group", named, true, false, identity.ErrDenied, nil, nil, 0},
		{
			"an author who may not manage groups names a group", named, false, false, identity.ErrDenied,
			gate.ErrLimitGroupReach, nil, 1,
		},
		{
			"an author who may not manage groups names a group in the principal scope", scoped, false, false,
			identity.ErrDenied, gate.ErrLimitGroupReach, nil, 1,
		},
		{
			"a decision that fails is unavailable, not a refusal of the author", named, false, false, errDecision,
			gate.ErrUnavailable, gate.ErrLimitGroupReach, 1,
		},
		{"no authorizer refuses", named, false, true, nil, gate.ErrUnavailable, nil, 0},
		{
			"a text whose groups cannot be read is refused", hidden, true, false, nil,
			gate.ErrLimitMembership, nil, 0,
		},
		{
			"a text that does not parse is refused",
			`forbid (principal`,
			true,
			false,
			nil,
			gate.ErrLimitMembership,
			nil,
			0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			calls := 0

			var authz identity.Authorizer = reachAuthorizer{Authorizer: nil, err: tc.authzErr, calls: &calls}
			if tc.nilAuthz {
				authz = nil
			}

			err := limitgroups.NewReach(authz).CheckLimitGroupReach(t.Context(), reachCaller(tc.admin), tc.text)
			checkReachErr(t, err, tc.want, tc.notWant)

			if calls != tc.wantCalls {
				t.Fatalf("Authorize calls = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

// checkReachErr fails unless err is nil for a nil want, wraps want
// otherwise, and does not wrap notWant.
func checkReachErr(t *testing.T, err, want, notWant error) {
	t.Helper()

	if want == nil && err != nil {
		t.Fatalf("CheckLimitGroupReach() = %v, want nil", err)
	}

	if want != nil && !errors.Is(err, want) {
		t.Fatalf("CheckLimitGroupReach() = %v, want %v", err, want)
	}

	if notWant != nil && errors.Is(err, notWant) {
		t.Fatalf("CheckLimitGroupReach() = %v, want no %v", err, notWant)
	}
}
