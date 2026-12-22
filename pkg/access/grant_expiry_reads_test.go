package access_test

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// expiringGrant is a grant of the tests that ends at the minute 5.
type expiringGrant struct {
	obj     identity.Object
	role    string
	subject access.Subject
}

// storeExpiringGrant stores a grant of role on acme for subject that ends at
// the minute 5.
func storeExpiringGrant(t *testing.T, f *fixture, role string, subject access.Subject) {
	t.Helper()

	storeExpiringGrantOn(t, f, expiringGrant{obj: identity.NamespaceObject("acme"), role: role, subject: subject})
}

// storeExpiringGrantOn stores the grant g.
func storeExpiringGrantOn(t *testing.T, f *fixture, eg expiringGrant) {
	t.Helper()

	const id = "grt-expired"

	expiry := at(5)
	g := access.Grant{
		CreatedAt: at(1), Condition: nil, ExpiresAt: &expiry, Object: eg.obj,
		ID: id, Role: eg.role, CreatedBy: "admin", Subject: eg.subject,
	}

	fence, e := storetest.GrantWrite(t, f.store, eg.obj, at(1), "grant:"+id)
	if err := f.store.CreateGrant(t.Context(), g, fence, e, nil); err != nil {
		t.Fatalf("create grant %s: %v", id, err)
	}
}

// TestReachOfDropsExpiredGrant is the probe of the review: a viewer grant
// that has ended gives no reach. The grant stays live one minute before its
// end, so the test fails if the walk drops every grant.
func TestReachOfDropsExpiredGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before the end", now: at(4), want: true},
		{name: "at the end", now: at(5), want: false},
		{name: "after the end", now: at(10), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.person(t, "alice")
			storeExpiringGrant(t, f, access.RoleViewer, prn("alice"))

			cfg := f.reach()
			cfg.Now = func() time.Time { return tc.now }

			reach, err := access.ReachOf(t.Context(), cfg, "prn-alice")
			if err != nil {
				t.Fatalf("ReachOf: %v", err)
			}

			got, err := reach.Has(t.Context(), identity.ActionNamespaceRead, identity.NamespaceObject("acme"))
			if err != nil {
				t.Fatalf("Has: %v", err)
			}

			if got != tc.want {
				t.Fatalf("Has(namespace:read, acme) = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestGroupTargetReachOfDropsExpiredGrant is the same probe for the grants of a
// group.
func TestGroupTargetReachOfDropsExpiredGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before the end", now: at(4), want: true},
		{name: "after the end", now: at(10), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.person(t, "alice")
			grp := f.group(t, "ops", "alice")
			storeExpiringGrant(t, f, access.RoleViewer, grp)

			cfg := f.reach()
			cfg.Now = func() time.Time { return tc.now }

			reach, err := access.GroupTargetReachOf(t.Context(), cfg, grp.ID)
			if err != nil {
				t.Fatalf("GroupTargetReachOf: %v", err)
			}

			got, err := reach.Gives(t.Context(), identity.ActionNamespaceRead, identity.NamespaceObject("acme"))
			if err != nil {
				t.Fatalf("Has: %v", err)
			}

			if got != tc.want {
				t.Fatalf("Has(namespace:read, acme) = %v, want %v", got, tc.want)
			}
		})
	}
}

// actsReads gives the grant reads of the store to ActsAs. The unit collection
// read answers no collection: no grant of the test is on a unit.
type actsReads struct{ *sqlite.Store }

func (actsReads) UnitCollectionID(context.Context, string) (string, bool, error) {
	return "", false, nil
}

// TestActsAsDropsExpiredGrant: a grant that gives principal:manage-tokens
// and has ended makes no act-as line.
func TestActsAsDropsExpiredGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		now  time.Time
		want int
	}{
		{name: "before the end", now: at(4), want: 1},
		{name: "after the end", now: at(10), want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.person(t, "alice")
			grp := f.group(t, "ops", "alice")
			storeExpiringGrant(t, f, access.RoleNamespaceAdmin, grp)

			got, err := access.ActsAs(t.Context(), actsReads{f.store}, grp, tc.now)
			if err != nil {
				t.Fatalf("ActsAs: %v", err)
			}

			if len(got) != tc.want {
				t.Fatalf("ActsAs = %v, want %d lines", got, tc.want)
			}
		})
	}
}

// TestCheckGroupGrantsIgnoresExpiredGrant: a caller who lacks a grant of a
// group is refused while the grant lives and is not refused after its end.
func TestCheckGroupGrantsIgnoresExpiredGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		now     time.Time
		wantErr bool
	}{
		{name: "before the end", now: at(4), wantErr: true},
		{name: "after the end", now: at(10), wantErr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			caller := f.person(t, "bob")
			f.person(t, "alice")
			grp := f.group(t, "ops", "alice")
			storeExpiringGrant(t, f, access.RoleViewer, grp)

			svc := expiryTestService(t, f, tc.now)

			err := svc.CheckGroupGrants(t.Context(), caller, grp.ID, "", principal.GroupChangeAddMember)
			if (err != nil) != tc.wantErr {
				t.Fatalf("CheckGroupGrants error = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

// TestCheckGroupReachIgnoresExpiredGrant is the same case for the check of
// what a group can reach.
func TestCheckGroupReachIgnoresExpiredGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		now     time.Time
		wantErr bool
	}{
		{name: "before the end", now: at(4), wantErr: true},
		{name: "after the end", now: at(10), wantErr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			caller := f.person(t, "bob")
			f.person(t, "alice")
			grp := f.group(t, "ops", "alice")
			f.installationService(t, "prn-svc-ops", "svc-ops")
			f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
			storeExpiringGrantOn(t, f, expiringGrant{
				obj: identity.PrincipalObject("prn-svc-ops"), role: access.RoleTokenManager, subject: grp,
			})

			svc := expiryTestService(t, f, tc.now)

			err := svc.CheckGroupReach(t.Context(), caller, grp.ID)
			if (err != nil) != tc.wantErr {
				t.Fatalf("CheckGroupReach error = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

// TestListScopeAndDiscoveryDropExpiredGrant proves that an expired grant gives
// no list scope and no discovery grant ID. The grant is live one minute
// before its end, so the test fails if the filter drops every grant.
func TestListScopeAndDiscoveryDropExpiredGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		now  time.Time
		want int // number of live collection grants
	}{
		{name: "before the end", now: at(4), want: 1},
		{name: "at the end", now: at(5), want: 0},
		{name: "after the end", now: at(10), want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkExpiredReads(t, tc.now, expiredReadsWant{collections: tc.want})
		})
	}
}

// withCollectionID returns the collection obj with the stable ID of the fixture.
func withCollectionID(t *testing.T, f *fixture, obj identity.Object) identity.Object {
	t.Helper()

	id, found, err := f.units.CollectionID(t.Context(), obj)
	if err != nil || !found {
		t.Fatalf("collection id: found %t, err %v", found, err)
	}

	return obj.WithCollectionID(id)
}

// expiredReadsWant is the result that checkExpiredReads expects.
type expiredReadsWant struct{ collections int }

// checkExpiredReads stores a collection grant that ends at the minute 5 and
// checks the list scope and the discovery grant ID at the time now.
func checkExpiredReads(t *testing.T, now time.Time, want expiredReadsWant) {
	t.Helper()

	f := newFixture(t)
	f.units[unitObject(t, "acme", "web/prod").String()] = "payments"
	alice := f.person(t, "alice")
	collection := identity.CollectionObject("acme", "payments")
	collection = withCollectionID(t, f, collection)
	storeExpiringGrantOn(t, f, expiringGrant{obj: collection, role: access.RoleWriter, subject: prn("alice")})

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   func() time.Time { return now },
		Store: f.store, Callers: f.store, Collections: f.units, Units: f.store, Principals: f.store,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	scope, err := authz.ListObjects(t.Context(), alice, identity.ActionUnitRead)
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}

	if got := min(len(scope.Collections), 1); got != want.collections {
		t.Fatalf("list scope collections (capped at 1) = %d, want %d (scope %+v)", got, want.collections, scope)
	}

	id, err := authz.DiscoveryGrantID(t.Context(), alice, parseNamespace(t, "acme"))
	if err != nil {
		t.Fatalf("DiscoveryGrantID: %v", err)
	}

	if got := min(len(id), 1); got != want.collections {
		t.Fatalf("DiscoveryGrantID = %q, want an ID: %d", id, want.collections)
	}
}
