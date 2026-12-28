package access

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// This file is in package access, not access_test, only because it builds a
// Service with no store: the check reads grants through the supplied reads.

// coverService returns a Service that has no store and no reach port. The
// check that it returns reads only through the reads that the test passes.
func coverService() *Service {
	return &Service{
		store:      nil,
		directory:  nil,
		namespaces: nil,
		now:        func() time.Time { return time.Unix(0, 0) },
		newID:      nil,
		bootstrap:  nil,
		settings:   nil,
		limits:     nil,
		holder:     nil, accessLimits: nil,
		trustFresh: freshstep.Guard{},
		authz: &Authorizer{
			store:       nil,
			callers:     nil,
			collections: nil,
			units:       nil,
			principals:  nil,
			profiles:    nil,
			settings:    nil,
			now:         nil,
			chains:      nil,
		},
		reach: ReachConfig{
			Grants: nil, Roles: nil, Callers: nil, Settings: nil, Principals: nil, Units: nil, Collections: nil,
			Now: nil, profiles: nil,
		},
	}
}

// coverCaller returns a caller that is not an administrator.
func coverCaller() identity.Principal {
	return identity.Principal{
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Subject:                "mallory", DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		Kind:       "",
		Credential: "",
		JobID:      "",
	}
}

// groupReads is a fake of the reads of a member add transaction. It implements
// principal.GroupReads only, so it does not implement ReachReads.
type groupReads struct{}

func (groupReads) ActsAs(context.Context, string) ([]string, error) { return nil, nil }

// failingReach implements ReachReads through a nil embedded value. It answers
// the grants of the group and the role read of the check, and fails the rest
// when the check reads it, so a read that the test does not expect panics.
type failingReach struct {
	ReachReads

	grants    []Grant
	grantsErr error
	rolesErr  error
}

func (f failingReach) ActsAs(context.Context, string) ([]string, error) { return nil, nil }

func (f failingReach) GrantsOf(context.Context, Subject) ([]Grant, error) {
	return f.grants, f.grantsErr
}

func (f failingReach) GetRoles(context.Context, []string) ([]Role, error) {
	if f.rolesErr != nil {
		return nil, f.rolesErr
	}

	return []Role{}, nil
}

// errReadFailed is the error of a read that the fake fails.
var errReadFailed = errors.New("read failed")

func coverGrant(object identity.Object, role string) Grant {
	return Grant{
		ExpiresAt: nil,
		CreatedAt: time.Time{}, Condition: nil, Object: object, ID: "grt-1", Role: role, CreatedBy: "",
		Subject: Subject{Kind: SubjectGroup, ID: "grp-1"},
	}
}

// TestGroupReachCheckNeverNil proves that GroupReachCheck returns a check on
// every path: a nil check would let the store skip the cover check.
func TestGroupReachCheckNeverNil(t *testing.T) {
	t.Parallel()

	admin := coverCaller()
	admin.Admin = true

	for name, grants := range map[string][]Grant{
		"no grant":                     nil,
		"grant on a namespace":         {coverGrant(identity.NamespaceObject("acme"), RoleSiteAdministrator)},
		"grant on a service principal": {coverGrant(identity.PrincipalObject("prn-svc"), RoleSiteAdministrator)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := coverService()
			for _, caller := range []identity.Principal{coverCaller(), admin} {
				if s.GroupReachCheck(t.Context(), caller, "grp-1") == nil {
					t.Fatalf("GroupReachCheck(admin %v) = nil, want a check", caller.Admin)
				}
			}

			// An administrator reads nothing, whatever the grants are.
			reads := failingReach{ReachReads: nil, grants: grants, grantsErr: nil, rolesErr: nil}
			if err := s.GroupReachCheck(t.Context(), admin, "grp-1")(t.Context(), reads); err != nil {
				t.Fatalf("check of an administrator = %v, want nil", err)
			}
		})
	}
}

// TestGroupReachCheckRefusesHostileReads proves that each read guard of the
// check fails closed with identity.ErrDenied. Each case fails when its guard
// is removed.
func TestGroupReachCheckRefusesHostileReads(t *testing.T) {
	t.Parallel()

	boom := errReadFailed

	cases := map[string]struct {
		reads   principal.GroupReads
		wantErr error
	}{
		"reads without ReachReads": {reads: groupReads{}, wantErr: nil},
		"grants read fails": {
			reads:   failingReach{ReachReads: nil, grants: nil, grantsErr: boom, rolesErr: nil},
			wantErr: boom,
		},
		"role read fails": {
			reads: failingReach{
				ReachReads: nil, grants: []Grant{coverGrant(identity.PrincipalObject("prn-svc"), "rol-custom")},
				grantsErr: nil, rolesErr: boom,
			},
			wantErr: boom,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			check := coverService().GroupReachCheck(t.Context(), coverCaller(), "grp-1")

			err := check(t.Context(), tc.reads)
			if !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("check error = %v, want identity.ErrDenied", err)
			}

			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("check error = %v, want it to wrap %v", err, tc.wantErr)
			}
		})
	}
}

// TestGroupReachCheckIgnoresExpiredGrant proves that the check of a member add
// drops a grant of the group that has ended before it reads the role: the role
// read of the grant fails, so the check passes only when the grant is dropped.
func TestGroupReachCheckIgnoresExpiredGrant(t *testing.T) {
	t.Parallel()

	ended := time.Unix(0, 0)
	grant := coverGrant(identity.PrincipalObject("prn-svc"), "rol-custom")
	grant.ExpiresAt = &ended

	reads := failingReach{
		ReachReads: nil, grants: []Grant{grant}, grantsErr: nil, rolesErr: errReadFailed,
	}

	if err := coverService().GroupReachCheck(t.Context(), coverCaller(), "grp-1")(t.Context(), reads); err != nil {
		t.Fatalf("check error = %v, want nil: a grant that has ended gives no reach to cover", err)
	}
}
