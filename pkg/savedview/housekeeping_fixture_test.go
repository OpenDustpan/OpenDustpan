package savedview_test

import (
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/savedview"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// storedFixture is a SQLite store with the real authorizer that decides from
// stored grants, and the access service that creates namespaces with their
// housekeeping grants.
type storedFixture struct {
	store *sqlite.Store
	authz *access.Authorizer
	svc   *access.Service
}

// newStoredFixture opens a store and builds the authorizer with the value
// reaches of the setting access.installationGrantsReachNamespaces.
func newStoredFixture(t *testing.T, reaches bool) *storedFixture {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	authz = authz.WithSettingsPort(access.FixedSettings(reaches))

	svc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st,
			Settings: access.FixedSettings(reaches),
			Now:      nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: []string{"admin"}, Settings: access.FixedSettings(reaches),
		LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new access service: %v", err)
	}

	return &storedFixture{store: st, authz: authz, svc: svc}
}

// siteAdmin is the bootstrap administrator: it has no stored principal.
func siteAdmin() identity.Principal {
	return identity.Principal{
		Subject: "admin", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

func accessEntry() audit.Entry {
	e := template()
	e.Subject = "tester"
	e.Action = "namespace:create"
	e.UserAgent = "test"

	return e
}

// namespace creates the namespace name, with its housekeeping grants, through
// the access service.
func (f *storedFixture) namespace(t *testing.T, name namespace.Name) {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: name,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}

	opts := access.CreateOptions{DefaultPlacement: false}

	if _, err := f.svc.CreateNamespace(t.Context(), accessEntry(), siteAdmin(), ns, opts); err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}
}

// owner stores the principal ownerAna, the owner of the views.
func (f *storedFixture) owner(t *testing.T) {
	t.Helper()

	err := f.store.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), ID: ownerAna, Subject: "ana", DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
		DisabledAt: time.Time{},
	}, storetest.ServerChange(time.Unix(0, 0), "principal:"+ownerAna))
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
}

// service returns the saved view service over the store, whose cleanup acts as
// the principal of its purpose and asks the real authorizer.
func (f *storedFixture) service(t *testing.T) *savedview.Service {
	t.Helper()

	svc, err := savedview.NewService(savedview.Config{
		Store: f.store.SavedViews(), Namespaces: f.store, Housekeeping: cleanupPrincipal(t), Authorizer: f.authz,
		Denials: f.store, Now: nil,
	})
	if err != nil {
		t.Fatalf("saved view service: %v", err)
	}

	return svc
}

// revokeNamespaceGrant revokes the grant of the role on the namespace ns.
func (f *storedFixture) revokeNamespaceGrant(t *testing.T, ns namespace.Name, role string) {
	t.Helper()

	obj := identity.NamespaceObject(ns)

	list, _, err := f.store.ListGrantsOn(t.Context(), obj, access.GrantQuery{
		AfterSubject: "", AfterRole: "", Subject: "", Role: role, Limit: access.MaxLimit,
	})
	if err != nil || len(list) != 1 {
		t.Fatalf("grants of role %s on %s = %d, %v; want 1", role, ns, len(list), err)
	}

	if _, err = f.svc.Revoke(t.Context(), accessEntry(), siteAdmin(), obj, list[0].Grant.ID); err != nil {
		t.Fatalf("revoke %s on %s: %v", role, ns, err)
	}
}

// entriesOf returns the entries of the audit scope ns, newest first.
func (f *storedFixture) entriesOf(t *testing.T, ns namespace.Name) []audit.Entry {
	t.Helper()

	l, err := f.store.List(t.Context(), ns, audit.Page{Size: 200, Before: 0})
	if err != nil {
		t.Fatalf("list audit %s: %v", ns, err)
	}

	return l.Entries
}

// viewsOf returns the number of views of ownerAna in ns.
func (f *storedFixture) viewsOf(t *testing.T, ns namespace.Name) int {
	t.Helper()

	views, err := f.store.SavedViews().List(t.Context(), ns, ownerAna)
	if err != nil {
		t.Fatalf("list views in %s: %v", ns, err)
	}

	return len(views)
}

// makeViews creates n views of ownerAna in ns.
func (f *storedFixture) makeViews(t *testing.T, svc *savedview.Service, ns namespace.Name, n int) {
	t.Helper()

	ana := callerOf(ownerAna, person("ana"))

	for i := range n {
		name := string(rune('a' + i))
		if _, err := svc.Create(t.Context(), ana, ns, name, noQuery()); err != nil {
			t.Fatalf("create view %s in %s: %v", name, ns, err)
		}
	}
}
