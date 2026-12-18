package signinsvc

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// recordingApplier counts the calls of ApplyGroupClaims.
type recordingApplier struct {
	calls int
}

func (r *recordingApplier) ApplyGroupClaims(
	context.Context, audit.Entry, principal.GroupClaims,
) (principal.GroupClaimResult, error) {
	r.calls++

	var none principal.GroupClaimResult

	return none, nil
}

// TestMembershipSourceOf proves the source of the memberships that the group
// values of each method kind change: ldap for an LDAP directory, claim for
// each other method that sends group values, and none for a local method, an
// empty kind and an unknown kind.
func TestMembershipSourceOf(t *testing.T) {
	t.Parallel()

	cases := []struct {
		kind session.MethodKind
		want principal.MembershipSource
		ok   bool
	}{
		{session.MethodLDAP, principal.MembershipSourceLDAP, true},
		{session.MethodOIDC, principal.MembershipSourceClaim, true},
		{session.MethodOAuth, principal.MembershipSourceClaim, true},
		{session.MethodSAML, principal.MembershipSourceClaim, true},
		{session.MethodCAS, principal.MembershipSourceClaim, true},
		{session.MethodHeader, principal.MembershipSourceClaim, true},
		{session.MethodLocalPassword, "", false},
		{session.MethodPasskey, "", false},
		{"", "", false},
		{"LDAP", "", false},
		{"ldap ", "", false},
		{"scim", "", false},
	}

	for _, tc := range cases {
		got, ok := membershipSourceOf(tc.kind)
		if got != tc.want || ok != tc.ok {
			t.Errorf("membershipSourceOf(%q) = %q, %t, want %q, %t", tc.kind, got, ok, tc.want, tc.ok)
		}
	}
}

// TestApplyGroupsRefusesAKindWithNoSource sends group values of a provider
// whose kind has no membership source straight to applyGroups, as if the
// check of the provider kind had failed. The call answers
// ErrNoMembershipSource and the applier is never called.
func TestApplyGroupsRefusesAKindWithNoSource(t *testing.T) {
	t.Parallel()

	for _, kind := range []session.MethodKind{session.MethodLocalPassword, session.MethodPasskey, "", "bogus"} {
		applier := &recordingApplier{calls: 0}

		var cfg Config
		cfg.Groups = applier

		s := &Service{cfg: cfg}

		var a session.Assertion
		a.GroupsPresent, a.Groups = true, []string{"admins"}

		var e audit.Entry

		_, err := s.applyGroups(t.Context(), e, &Provider{ID: "corp", Kind: kind, AutoCreate: false, Stored: false}, &a,
			"prn-1")
		if !errors.Is(err, ErrNoMembershipSource) || applier.calls != 0 {
			t.Errorf("applyGroups with kind %q = %v and %d calls, want ErrNoMembershipSource and no call",
				kind, err, applier.calls)
		}
	}
}
