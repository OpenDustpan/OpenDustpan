package access_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// coverFixture seeds an account administrator, a person bob, and two service
// principals: svc-ops holds an operator action and svc-plain holds only a
// viewer role, so only svc-plain is covered by the administrator.
func coverFixture(t *testing.T) (*fixture, identity.Principal) {
	t.Helper()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.installationService(t, "prn-svc-plain", "svc-plain")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	f.grant(t, prn("svc-plain"), access.RoleViewer, identity.ServerObject())

	return f, acct
}

// TestGrantCoverRefusesDirect tests the cover check of a direct grant with no
// change between the checks. Both the check of the service before the write
// and the check in the write transaction refuse the grant here: the test
// shows the result of the cover rule, not which layer stopped it.
func TestGrantCoverRefusesDirect(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)

	_, err := f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-plain"), Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if err != nil {
		t.Fatalf("covering direct grant: %v", err)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-ops"), Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering direct grant: err = %v, want ErrEscalation", err)
	}
}

// TestGrantCoverChangeBetweenChecksDirect tests the layer in the write
// transaction. The reach of the target grows after the check of the service
// passed and before the write took its locks: only the check in the write
// transaction can see it, and it must refuse the grant.
func TestGrantCoverChangeBetweenChecksDirect(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-race", "svc-race")
	f.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())
	svc, _ := racingService(t, f, once(func() {
		fence, e := storetest.GrantWrite(t, f.store, identity.ServerObject(), time.Unix(1, 0), "grant:raced")
		id := grantID(prn("svc-race"), access.RoleViewer, identity.ServerObject())
		if revokeErr := f.store.RevokeGrant(t.Context(), id, fence, e, nil); revokeErr != nil {
			t.Errorf("racing revoke: %v", revokeErr)
		}
		f.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	}))

	_, err := svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-race"), Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("direct grant after racing reach change: err = %v, want ErrEscalation", err)
	}

	assertNoGrants(t, f, prn("bob"), identity.PrincipalObject("prn-svc-race"))
}

// TestGrantCoverRefusesGroup tests the cover check of a grant to a group with
// no change between the checks. See TestGrantCoverRefusesDirect for the layer.
func TestGrantCoverRefusesGroup(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)
	group := f.group(t, "holders")

	_, err := f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-plain"), Role: access.RoleTokenManager, Subject: group,
	})
	if err != nil {
		t.Fatalf("covering group grant: %v", err)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-ops"), Role: access.RoleTokenManager, Subject: group,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering group grant: err = %v, want ErrEscalation", err)
	}
}

// TestGrantCoverChangeBetweenChecksGroup tests the layer in the write
// transaction for a grant to a group. See
// TestGrantCoverChangeBetweenChecksDirect.
func TestGrantCoverChangeBetweenChecksGroup(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	group := f.group(t, "holders")
	f.installationService(t, "prn-svc-race", "svc-race")
	f.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())
	svc, _ := racingService(t, f, once(func() {
		f.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	}))

	_, err := svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-race"), Role: access.RoleTokenManager, Subject: group,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("group grant after racing reach change: err = %v, want ErrEscalation", err)
	}

	assertNoGrants(t, f, group, identity.PrincipalObject("prn-svc-race"))
}

// txStore marks the span of each grant write: while CreateGrant runs, its
// check runs in the write transaction.
type txStore struct {
	*sqlite.Store

	inWrite *atomic.Bool
}

func (s txStore) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	s.inWrite.Store(true)
	defer s.inWrite.Store(false)

	return s.Store.CreateGrant(ctx, g, fence, e, check)
}

// poolReach is every pool port of the reach. It fails the test when a read
// comes while a grant write runs: the check in the write transaction must
// read through the reads of the transaction only.
type poolReach struct {
	*sqlite.Store

	t       *testing.T
	inWrite *atomic.Bool
}

func (p poolReach) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p.trip("GetPrincipal")

	return p.Store.GetPrincipal(ctx, id)
}

func (p poolReach) GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) {
	p.trip("GetPrincipalBySubject")

	return p.Store.GetPrincipalBySubject(ctx, subject)
}

func (p poolReach) ListNamespacePrincipals(
	ctx context.Context, ns namespace.Name, q principal.Query,
) ([]principal.Principal, int64, error) {
	p.trip("ListNamespacePrincipals")

	return p.Store.ListNamespacePrincipals(ctx, ns, q)
}

func (p poolReach) UnitObjects(ctx context.Context, ids []string) (map[string]identity.Object, error) {
	p.trip("UnitObjects")

	return p.Store.UnitObjects(ctx, ids)
}

func (p poolReach) UnitID(ctx context.Context, obj identity.Object) (string, bool, error) {
	p.trip("UnitID")

	return p.Store.UnitID(ctx, obj)
}

// poolCollections is the collection port of the reach, with the same guard
// as poolReach.
type poolCollections struct {
	access.UnitCollections

	pool poolReach
}

func (p poolCollections) CollectionOf(ctx context.Context, unit identity.Object) (string, bool, error) {
	p.pool.trip("CollectionOf")

	return p.UnitCollections.CollectionOf(ctx, unit)
}

func (p poolCollections) CollectionID(ctx context.Context, col identity.Object) (string, bool, error) {
	p.pool.trip("CollectionID")

	return p.UnitCollections.CollectionID(ctx, col)
}

func (p poolReach) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	p.trip("GrantsOf")

	return p.Store.GrantsOf(ctx, subject)
}

func (p poolReach) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	p.trip("SubjectsOf")

	return p.Store.SubjectsOf(ctx, subject)
}

func (p poolReach) GetRoles(ctx context.Context, ids []string) ([]access.Role, error) {
	p.trip("GetRoles")

	return p.Store.GetRoles(ctx, ids)
}

func (p poolReach) trip(read string) {
	p.t.Helper()

	if p.inWrite.Load() {
		p.t.Errorf("pool port read %q inside the write transaction", read)
	}
}

// TestGrantCoverReadsNoPoolPortInWriteTransaction tests that the check in the
// write transaction reads no pool port. Each reach port fails the test when
// it is read while the write runs. A grant check that calls the service
// reach (the mistake of reading s. for w. in grantCheck) fails here, also
// when the pool ports give the same answer as the transaction.
func TestGrantCoverReadsNoPoolPortInWriteTransaction(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		group bool
	}{
		{name: "direct grant", group: false},
		{name: "grant to a group", group: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, acct := coverFixture(t)
			subject := prn("bob")

			if tc.group {
				subject = f.group(t, "holders")
			}

			var inWrite atomic.Bool

			pool := poolReach{Store: f.store, t: t, inWrite: &inWrite}
			st := txStore{Store: f.store, inWrite: &inWrite}
			units := poolCollections{UnitCollections: f.units, pool: pool}

			authz, err := access.NewAuthorizer(access.AuthorizerConfig{
				Store: st, Callers: pool, Collections: units, Units: pool, Principals: pool,
			})
			if err != nil {
				t.Fatalf("new authorizer: %v", err)
			}

			svc, err := access.NewService(access.ServiceConfig{
				Store: st, Directory: pool, Namespaces: f.store, Authorizer: authz,
				Reach: access.ReachConfig{
					Grants: pool, Roles: pool, Callers: pool, Principals: pool, Collections: units,
					Units: pool, Settings: access.FixedSettings(true),
				},
				Now: nil, NewID: nil,
				BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
			})
			if err != nil {
				t.Fatalf("new service: %v", err)
			}

			_, err = svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
				Object: identity.PrincipalObject("prn-svc-plain"), Role: access.RoleTokenManager, Subject: subject,
			})
			if err != nil {
				t.Fatalf("covering grant: %v", err)
			}
		})
	}
}
