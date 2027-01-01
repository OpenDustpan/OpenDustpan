package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestGroupsWithFlagsRefusesAMissingFlag gives the page builder a result of
// the batch check that holds no flag for one group of the page, as if the
// batch check had failed to answer for it. The page answers an error, never
// protected: false for that group.
func TestGroupsWithFlagsRefusesAMissingFlag(t *testing.T) {
	t.Parallel()

	group := func(id string) principal.Group {
		return principal.Group{
			CreatedAt: time.Time{}, UpdatedAt: time.Time{}, ID: id, Name: id, Description: "",
			Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
		}
	}

	page := principal.Page[principal.Group]{
		Items: []principal.Group{group("grp-a"), group("grp-b")}, NextCursor: "", Total: 2,
	}

	cause := &protectionCauseResponse{
		GrantID: "grt-a", Action: "server:backup", Object: "@server", ActAs: []string{},
		DisabledPrincipals: []string{},
	}
	yes := protection{protected: true, cause: cause, object: identity.ServerObject()}
	no := protection{protected: false, cause: nil, object: identity.Object{}}

	cases := []struct {
		name  string
		flags map[string]protection
	}{
		{"no flag for the second group", map[string]protection{"grp-a": yes}},
		{"no flag for any group", map[string]protection{}},
		{"a nil result", nil},
		{"a flag for another group only", map[string]protection{"grp-a": no, "grp-c": yes}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := groupsWithFlags(page, tc.flags, nil)
			if !errors.Is(err, access.ErrInvalid) {
				t.Fatalf("groups with %s = %v, want access.ErrInvalid", tc.name, err)
			}

			if len(got.Groups) != 0 {
				t.Fatalf("groups with %s answered %d groups with an error, want none", tc.name, len(got.Groups))
			}
		})
	}

	got, err := groupsWithFlags(page, map[string]protection{"grp-a": yes, "grp-b": no}, nil)
	if err != nil {
		t.Fatalf("groups with every flag: %v", err)
	}

	if len(got.Groups) != 2 || !got.Groups[0].Protected || got.Groups[1].Protected {
		t.Fatalf("groups with every flag = %+v, want grp-a protected and grp-b not", got.Groups)
	}

	checkCauseOnTheWire(t, got)
}

// checkCauseOnTheWire checks that the page of TestGroupsWithFlagsRefusesAMissingFlag
// answers the cause of grp-a and null for grp-b.
func checkCauseOnTheWire(t *testing.T, got groupListResponse) {
	t.Helper()

	want := protectionCauseResponse{
		GrantID: "grt-a", Action: "server:backup", Object: "@server", ActAs: []string{},
		DisabledPrincipals: []string{},
	}
	if by := got.Groups[0].ProtectedBy; by == nil || by.GrantID != want.GrantID || by.Action != want.Action ||
		by.Object != want.Object || by.ActAs == nil || len(by.ActAs) != 0 {
		t.Fatalf("cause of grp-a = %+v, want %+v", by, want)
	}

	if got.Groups[1].ProtectedBy != nil {
		t.Fatalf("cause of grp-b = %+v, want null", got.Groups[1].ProtectedBy)
	}
}

// quietAuthorizer refuses each action and counts the refusals that get a record.
type quietAuthorizer struct {
	identity.Authorizer

	recorded *int
}

func (a quietAuthorizer) Authorize(
	context.Context, identity.Principal, identity.Action, identity.Object,
) error {
	*a.recorded++

	return identity.ErrDenied
}

func (quietAuthorizer) Probe(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return identity.ErrDenied
}

// TestAHiddenCauseIsNoRefusal proves that a cause that the caller cannot read is
// left out, and that this leaves no record of a refusal.
func TestAHiddenCauseIsNoRefusal(t *testing.T) {
	t.Parallel()

	var (
		h        Handler
		caller   identity.Principal
		recorded int
	)

	h.authz = quietAuthorizer{Authorizer: nil, recorded: &recorded}

	got, err := h.readableProtection(t.Context(), caller, protection{
		protected: true,
		object:    identity.ServerObject(),
		cause: &protectionCauseResponse{
			GrantID: "grt-a",
			Action:  "server:backup",
			Object:  "@server",
			ActAs:   []string{}, DisabledPrincipals: nil,
		},
	})
	if err != nil || !got.protected || got.cause != nil {
		t.Errorf("protection = %+v, %v, want the flag with no cause", got, err)
	}

	if recorded != 0 {
		t.Errorf("%d recorded refusals, want none", recorded)
	}
}
