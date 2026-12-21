package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// trustService returns a principal service that changes the trust of a group
// with the checks of svc and asks for no fresh step.
func trustService(t *testing.T, f *fixture, svc *access.Service, st principal.Store) *principal.Service {
	t.Helper()

	guard, err := freshstep.NewGuard(freshstep.PolicyFunc(func(context.Context) bool { return false }),
		func(context.Context, string) error { return identity.ErrDenied })
	if err != nil {
		t.Fatalf("fresh step guard: %v", err)
	}

	return f.principalsWith(t, svc, st).WithGroupTrust(svc, guard)
}

// signInManager stores the person mia with a custom role that holds only
// server:manage-sign-in on the installation.
func (f *fixture) signInManager(t *testing.T) (identity.Principal, access.Role) {
	t.Helper()

	p := f.person(t, "mia")
	r := f.customRole(t, identity.ActionServerManageSignIn)
	f.grant(t, prn("mia"), r.ID, identity.ServerObject())

	return p, r
}

func isTrusted(t *testing.T, f *fixture, groupID string) bool {
	t.Helper()

	got, err := f.store.GroupTrusts(t.Context(), []string{groupID})
	if err != nil {
		t.Fatalf("read the trust: %v", err)
	}

	return got[groupID].Trusted()
}

// TestGroupTrustNeedsTheReachOfTheCaller proves that a caller changes the trust
// of a group only when the caller holds server:manage-sign-in and the whole
// reach of the group, in the set and in the clear.
func TestGroupTrustNeedsTheReachOfTheCaller(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		seed  func(t *testing.T, f *fixture, group access.Subject) identity.Principal
		allow bool
	}{
		{
			name:  "the static administrator",
			allow: true,
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				f.grant(t, g, access.RoleInstallationOperator, identity.ServerObject())

				return admin()
			},
		},
		{
			name:  "a group with no grant",
			allow: true,
			seed: func(t *testing.T, f *fixture, _ access.Subject) identity.Principal {
				t.Helper()
				p, _ := f.signInManager(t)

				return p
			},
		},
		{
			name:  "a group inside the reach",
			allow: true,
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p, _ := f.signInManager(t)
				f.grant(t, prn("mia"), access.RoleInstallationOperator, identity.ServerObject())
				f.grant(t, g, access.RoleInstallationOperator, identity.ServerObject())

				return p
			},
		},
		{
			allow: false,
			name:  "a group with an operator role outside the reach",
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p, _ := f.signInManager(t)
				f.grant(t, g, access.RoleInstallationOperator, identity.ServerObject())

				return p
			},
		},
		{
			allow: false,
			name:  "a group that acts as a service principal outside the reach",
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p, _ := f.signInManager(t)
				f.grant(t, prn("mia"), access.RoleTokenManager, identity.ServerObject())
				f.installationService(t, "prn-svc-ops", "svc-ops")
				f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
				f.grant(t, g, access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))

				return p
			},
		},
		{
			allow: false,
			name:  "a caller that covers the group and lacks the action",
			seed: func(t *testing.T, f *fixture, _ access.Subject) identity.Principal {
				t.Helper()

				return f.accountAdministrator(t, "acct")
			},
		},
		{
			allow: false,
			name:  "a caller with no grant",
			seed: func(t *testing.T, f *fixture, _ access.Subject) identity.Principal {
				t.Helper()

				return f.person(t, "bob")
			},
		},
		{
			allow: false,
			name:  "a caller with no principal record",
			seed: func(t *testing.T, f *fixture, _ access.Subject) identity.Principal {
				t.Helper()
				p := f.person(t, "bob")
				p.Subject = "ghost"

				return p
			},
		},
	}

	for i := range tests {
		tc := &tests[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			group := f.group(t, "ops")
			checkTrustChanges(t, f, trustChange{caller: tc.seed(t, f, group), groupID: group.ID, allow: tc.allow})
		})
	}
}

// trustChange is a caller and whether it may change the trust of the group.
type trustChange struct {
	groupID string
	caller  identity.Principal
	allow   bool
}

// checkTrustChanges sets the trust as the caller, sets it as the administrator,
// and clears it as the caller.
func checkTrustChanges(t *testing.T, f *fixture, c trustChange) {
	t.Helper()

	svc := trustService(t, f, f.svc, nil)

	err := svc.TrustGroup(t.Context(), testEntry(), c.caller, c.groupID)
	if (err == nil) != c.allow || (err != nil && !isRefusal(err)) {
		t.Fatalf("set: err = %v, want allowed %t", err, c.allow)
	}

	if got := isTrusted(t, f, c.groupID); got != c.allow {
		t.Fatalf("trusted = %t, want %t", got, c.allow)
	}

	if adminErr := svc.TrustGroup(t.Context(), testEntry(), admin(), c.groupID); adminErr != nil {
		t.Fatalf("trust as the administrator: %v", adminErr)
	}

	err = svc.ClearGroupTrust(t.Context(), testEntry(), c.caller, c.groupID)
	if (err == nil) != c.allow || (err != nil && !isRefusal(err)) {
		t.Fatalf("clear: err = %v, want allowed %t", err, c.allow)
	}

	if got := isTrusted(t, f, c.groupID); got == c.allow {
		t.Fatalf("trusted after the clear = %t, want %t", got, !c.allow)
	}
}

// isRefusal reports whether err is the refusal of a caller.
func isRefusal(err error) bool {
	return errors.Is(err, identity.ErrDenied) || errors.Is(err, access.ErrEscalation)
}

// raceTrustStore runs race after every check before the write and before the
// write transaction of a trust change.
type raceTrustStore struct {
	principal.Store

	race func()
}

func (s raceTrustStore) SetGroupTrust(
	ctx context.Context, id string, tr principal.GroupTrust, e audit.Entry, check principal.MemberCheck,
) error {
	s.race()

	return s.Store.SetGroupTrust(ctx, id, tr, e, check)
}

// TestGroupTrustChecksInTheWriteTransaction proves that a grant change that
// commits before the write counts: a revoke of the action of the caller, and a
// new grant of the group outside the reach of the caller.
func TestGroupTrustChecksInTheWriteTransaction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		race func(t *testing.T, f *fixture, role string, group access.Subject)
	}{
		{name: "the action is revoked", race: func(t *testing.T, f *fixture, role string, _ access.Subject) {
			t.Helper()
			fence, e := storetest.GrantWrite(t, f.store, identity.ServerObject(), time.Unix(1, 0), "grant:raced")
			id := grantID(prn("mia"), role, identity.ServerObject())
			if err := f.store.RevokeGrant(t.Context(), id, fence, e, nil); err != nil {
				t.Errorf("racing revoke: %v", err)
			}
		}},
		{name: "the group gets an operator role", race: func(t *testing.T, f *fixture, _ string, g access.Subject) {
			t.Helper()
			f.grant(t, g, access.RoleInstallationOperator, identity.ServerObject())
		}},
	}

	for i := range tests {
		tc := &tests[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			group := f.group(t, "ops")
			caller, role := f.signInManager(t)
			st := raceTrustStore{Store: f.store, race: func() { tc.race(t, f, role.ID, group) }}

			err := trustService(t, f, f.svc, st).TrustGroup(t.Context(), testEntry(), caller, group.ID)
			if !isRefusal(err) {
				t.Fatalf("err = %v, want ErrDenied or ErrEscalation", err)
			}

			if isTrusted(t, f, group.ID) {
				t.Fatal("the group is trusted after a refused change")
			}
		})
	}
}

// TestGroupTrustCheckFailsClosed proves that the check refuses when the store
// gives reads that cannot answer the reach.
func TestGroupTrustCheckFailsClosed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	group := f.group(t, "ops")
	caller, _ := f.signInManager(t)
	check := f.svc.GroupTrustCheck(t.Context(), caller, group.ID)

	if err := check(t.Context(), nil); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", err)
	}
}
