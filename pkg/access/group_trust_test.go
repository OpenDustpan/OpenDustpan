package access_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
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
			name:  "a group that acts as a service principal through another one",
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p, _ := f.signInManager(t)
				f.installationService(t, "prn-svc-a", "svc-a")
				f.installationService(t, "prn-svc-b", "svc-b")
				f.grant(t, prn("svc-b"), access.RoleInstallationOperator, identity.ServerObject())
				f.grant(t, prn("svc-a"), access.RoleTokenManager, identity.PrincipalObject("prn-svc-b"))
				f.grant(t, g, access.RoleTokenManager, identity.PrincipalObject("prn-svc-a"))
				f.grant(t, prn("mia"), access.RoleTokenManager, identity.ServerObject())

				return p
			},
		},
		{
			allow: true,
			name:  "a site administrator and a group with the break-glass",
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p := f.person(t, "site")
				f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())
				f.grant(t, g, access.RoleGateBreaker, identity.NamespaceObject("acme"))

				return p
			},
		},
		{
			allow: false,
			name:  "a group that reaches the break-glass only as a service principal",
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p := f.person(t, "site")
				f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())
				f.installationService(t, "prn-svc", "svc")
				f.grant(t, prn("svc"), access.RoleGateBreaker, identity.NamespaceObject("acme"))
				f.grant(t, g, access.RoleTokenManager, identity.PrincipalObject("prn-svc"))

				return p
			},
		},
		{
			allow: false,
			name:  "a group with the break-glass that also reaches it as a service principal",
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p := f.person(t, "site")
				f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())
				f.installationService(t, "prn-svc", "svc")
				f.grant(t, prn("svc"), access.RoleGateBreaker, identity.NamespaceObject("acme"))
				f.grant(t, g, access.RoleGateBreaker, identity.NamespaceObject("acme"))
				f.grant(t, g, access.RoleTokenManager, identity.PrincipalObject("prn-svc"))

				return p
			},
		},
		{
			allow: false,
			name:  "a group with the break-glass and a caller who cannot give it",
			seed: func(t *testing.T, f *fixture, g access.Subject) identity.Principal {
				t.Helper()
				p, _ := f.signInManager(t)
				f.grant(t, g, access.RoleGateBreaker, identity.NamespaceObject("acme"))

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

// TestGroupTrustNamesADisabledPrincipal proves that the refusal of a trust
// change counts a disabled service principal that the group acts as, and names
// it only for a caller that can read principals.
func TestGroupTrustNamesADisabledPrincipal(t *testing.T) {
	t.Parallel()

	for name, reads := range map[string]bool{"a caller that reads principals": true, "another caller": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			group := f.group(t, "ops")
			caller, _ := f.signInManager(t)
			f.installationService(t, "prn-svc-ops", "svc-ops")
			f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
			f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))

			if reads {
				f.grant(t, prn("mia"), access.RoleAccountAdministrator, identity.ServerObject())
			}

			f.disableService(t, "prn-svc-ops")

			err := trustService(t, f, f.svc, nil).TrustGroup(t.Context(), testEntry(), caller, group.ID)
			if !errors.Is(err, access.ErrEscalation) {
				t.Fatalf("trust = %v, want ErrEscalation", err)
			}

			if got := strings.Contains(err.Error(), `disabled principals: "prn-svc-ops"`); got != reads {
				t.Fatalf("the refusal %q names the principal = %t, want %t", err, got, reads)
			}
		})
	}
}

// disableService disables the service principal with the ID id.
func (f *fixture) disableService(t *testing.T, id string) {
	t.Helper()

	change := storetest.ServerChange(
		time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC), principal.Ref(id),
	)
	if err := f.store.DisablePrincipal(t.Context(), id, change); err != nil {
		t.Fatalf("disable %s: %v", id, err)
	}
}

// TestGroupTrustEndsAfterADisable proves that a caller who trusted a group can
// end the trust after a service principal that the group acts as is disabled.
// A new trust is refused, because an enable makes the reach larger again.
func TestGroupTrustEndsAfterADisable(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	group := f.group(t, "ops")
	caller, _ := f.signInManager(t)
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))
	f.grant(t, prn("mia"), access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))

	svc := trustService(t, f, f.svc, nil)
	if err := svc.TrustGroup(t.Context(), testEntry(), caller, group.ID); err != nil {
		t.Fatalf("trust: %v", err)
	}

	f.disableService(t, "prn-svc-ops")

	if err := svc.TrustGroup(t.Context(), testEntry(), caller, group.ID); !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("trust after the disable = %v, want ErrEscalation", err)
	}

	if err := svc.ClearGroupTrust(t.Context(), testEntry(), caller, group.ID); err != nil {
		t.Fatalf("clear after the disable: %v", err)
	}

	if isTrusted(t, f, group.ID) {
		t.Fatal("the group is trusted after the clear")
	}
}

// TestGroupTrustRefusalNamesABoundedList proves that the refusal names at most
// access.MaxReachReasonItems disabled principals and then counts the rest.
func TestGroupTrustRefusalNamesABoundedList(t *testing.T) {
	t.Parallel()

	const more = 3

	f := newFixture(t)
	group := f.group(t, "ops")
	caller := f.person(t, "mia")
	role := f.customRole(t, identity.ActionServerManageSignIn, identity.ActionServerReadPrincipals)
	f.grant(t, prn("mia"), role.ID, identity.ServerObject())

	for i := range access.MaxReachReasonItems + more {
		name := fmt.Sprintf("svc-%02d", i)
		f.installationService(t, "prn-"+name, name)
		f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-"+name))
		f.installationService(t, "prn-far-"+name, "far-"+name)
		f.grant(t, prn(name), access.RoleTokenManager, identity.PrincipalObject("prn-far-"+name))
		f.disableService(t, "prn-"+name)
	}

	err := trustService(t, f, f.svc, nil).TrustGroup(t.Context(), testEntry(), caller, group.ID)
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("trust = %v, want ErrEscalation", err)
	}

	_, list, found := strings.Cut(access.RefusalText(err), "disabled principals: ")
	if n := strings.Count(list, `"prn-svc-`); !found || n != access.MaxReachReasonItems ||
		!strings.HasSuffix(list, fmt.Sprintf(" and %d more", more)) {
		t.Fatalf(
			"the refusal %q names %d principals, want %d and the count of the rest",
			err,
			n,
			access.MaxReachReasonItems,
		)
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

// errSettingsInTx is the answer of beforeTxSettings after the transaction
// started.
var errSettingsInTx = errors.New("a setting was read in the write transaction")

// beforeTxSettings answers the settings until inTx is true.
type beforeTxSettings struct{ inTx *atomic.Bool }

func (s beforeTxSettings) Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error) {
	if s.inTx.Load() {
		return setting.Item{}, errSettingsInTx
	}

	return access.FixedSettings(true).Effective(ctx, scope, key)
}

// TestGroupTrustCheckReadsNoSettingInTheTransaction proves that the reach check
// uses the value of the installation setting from before the write. A read
// through the pool in the transaction can wait for a connection that the
// transaction itself holds.
func TestGroupTrustCheckReadsNoSettingInTheTransaction(t *testing.T) {
	t.Parallel()

	var inTx atomic.Bool

	f := newFixtureWithSettings(t, nil, beforeTxSettings{inTx: &inTx})
	group := f.group(t, "ops")
	caller, _ := f.signInManager(t)
	f.grant(t, prn("mia"), access.RoleViewer, identity.ServerObject())
	f.grant(t, group, access.RoleViewer, identity.NamespaceObject("acme"))

	trust, err := principal.NewGroupTrust("mia", time.Unix(1, 0))
	if err != nil {
		t.Fatalf("new trust: %v", err)
	}

	check := f.svc.GroupTrustCheck(t.Context(), caller, group.ID)

	inTx.Store(true)

	change := storetest.ServerChange(time.Unix(1, 0), "group:"+group.ID)
	if err := f.store.SetGroupTrust(t.Context(), group.ID, trust, change, check); err != nil {
		t.Fatalf("set the trust: %v", err)
	}
}

// TestOpenAClosedGroupNeedsTheReachOfTheCaller proves that the holder of
// server:manage-groups opens a closed group only inside its own reach, and a
// protected group only with server:manage-sign-in too.
func TestOpenAClosedGroupNeedsTheReachOfTheCaller(t *testing.T) {
	t.Parallel()

	operator := access.RoleInstallationOperator

	for _, tc := range []struct {
		name       string
		groupRole  string
		callerRole string
		actions    []identity.Action
		allow      bool
	}{
		{"a harmless group", "", "", []identity.Action{identity.ActionServerManageGroups}, true},
		{"a harmless group without the action", "", "", []identity.Action{identity.ActionServerManageSignIn}, false},
		{
			"a protected group outside the reach", operator, "",
			[]identity.Action{identity.ActionServerManageGroups, identity.ActionServerManageSignIn},
			false,
		},
		{
			"a protected group without server:manage-sign-in", operator, operator,
			[]identity.Action{identity.ActionServerManageGroups},
			false,
		},
		{
			"a protected group inside the reach", operator, operator,
			[]identity.Action{identity.ActionServerManageGroups, identity.ActionServerManageSignIn},
			true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			group := f.group(t, "ops")
			f.closeGroup(t, group.ID)
			caller := f.person(t, "mia")
			f.grant(t, prn("mia"), f.customRole(t, tc.actions...).ID, identity.ServerObject())

			f.grantRole(t, group, tc.groupRole)
			f.grantRole(t, prn("mia"), tc.callerRole)

			open := false
			_, err := trustService(t, f, f.svc, f.store).UpdateGroup(t.Context(), testEntry(), caller, group.ID,
				principal.GroupUpdate{Name: nil, Description: nil, ClosedToIdentityProvider: &open})

			if refused := isRefusal(err); refused == tc.allow || (err == nil) != tc.allow {
				t.Fatalf("open the group: err = %v, want allowed = %v", err, tc.allow)
			}

			got, err := f.store.GetGroup(t.Context(), group.ID)
			if err != nil || got.ClosedToIdentityProvider == tc.allow {
				t.Fatalf("group = %+v, %v; want closed = %v", got, err, !tc.allow)
			}
		})
	}
}

// TestOpenAClosedGroupCountsADisabledPrincipal proves that a caller who covers
// the group only through a service principal opens it while the principal is
// enabled, and not after a disable: an enable makes the reach of the group
// larger again.
func TestOpenAClosedGroupCountsADisabledPrincipal(t *testing.T) {
	t.Parallel()

	for name, disabled := range map[string]bool{"an enabled principal": false, "a disabled principal": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			group := f.group(t, "ops")
			f.closeGroup(t, group.ID)
			caller := f.person(t, "mia")
			role := f.customRole(t, identity.ActionServerManageGroups, identity.ActionServerManageSignIn)
			f.grant(t, prn("mia"), role.ID, identity.ServerObject())
			f.installationService(t, "prn-svc-ops", "svc-ops")
			f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
			f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))
			f.grant(t, prn("mia"), access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))

			if disabled {
				f.disableService(t, "prn-svc-ops")
			}

			open := false
			_, err := trustService(t, f, f.svc, f.store).UpdateGroup(t.Context(), testEntry(), caller, group.ID,
				principal.GroupUpdate{Name: nil, Description: nil, ClosedToIdentityProvider: &open})

			if errors.Is(err, access.ErrEscalation) != disabled || (err != nil) != disabled {
				t.Fatalf("open the group: err = %v, want refused = %v", err, disabled)
			}
		})
	}
}

// grantRole stores a grant of role on the installation, unless role is empty.
func (f *fixture) grantRole(t *testing.T, subject access.Subject, role string) {
	t.Helper()

	if role != "" {
		f.grant(t, subject, role, identity.ServerObject())
	}
}

// closeGroup closes the group with the ID id to the identity provider.
func (f *fixture) closeGroup(t *testing.T, id string) {
	t.Helper()

	g, err := f.store.GetGroup(t.Context(), id)
	if err != nil {
		t.Fatalf("read the group: %v", err)
	}

	g.ClosedToIdentityProvider = true

	err = f.store.UpdateGroup(t.Context(), g, storetest.ServerChange(time.Unix(1, 0), "group:"+id), nil)
	if err != nil {
		t.Fatalf("close the group: %v", err)
	}
}

// TestGroupTrustRefusalNamesTheBreakGlass proves that the refusal carries each
// action that the caller does not hold, also a break-glass action that the
// caller can give, so the audit entry names it.
func TestGroupTrustRefusalNamesTheBreakGlass(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	caller := f.person(t, "giver")
	role := f.customRole(t, identity.ActionServerManageSignIn, identity.ActionInstallationGrantGateBreaker)
	f.grant(t, prn("giver"), role.ID, identity.ServerObject())

	group := f.group(t, "ops")
	f.grant(t, group, access.RoleGateBreaker, identity.NamespaceObject("acme"))
	f.grant(t, group, access.RoleViewer, identity.NamespaceObject("acme"))

	err := trustService(t, f, f.svc, nil).TrustGroup(t.Context(), testEntry(), caller, group.ID)

	refusal, ok := errors.AsType[access.ReachRefusal](err)
	if !ok {
		t.Fatalf("trust = %v, want a reach refusal", err)
	}

	pass := access.HeldAction{
		Action: identity.ActionNamespaceBreakGateError, Object: identity.NamespaceObject("acme"),
	}
	if missing := refusal.MissingActions(); !slices.Contains(missing, pass) || len(missing) < 2 {
		t.Errorf("missing actions = %+v, want the break-glass and the actions of the viewer", missing)
	}
}
