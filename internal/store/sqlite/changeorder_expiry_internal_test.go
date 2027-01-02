package sqlite

import (
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

type changeOrderExpiryFixture struct {
	store      *Store
	orders     *changeOrderFixture
	authz      *access.Authorizer
	access     *access.Service
	namespaces *namespace.Service
}

func newChangeOrderExpiryFixture(t *testing.T, reaches bool) *changeOrderExpiryFixture {
	t.Helper()

	st := openInternalTemplated(t)
	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now: nil, Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}
	authz = authz.WithSettingsPort(access.FixedSettings(reaches))

	accessSvc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st,
			Settings: access.FixedSettings(reaches), Now: nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: []string{"admin"},
		Settings: access.FixedSettings(reaches), LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	return &changeOrderExpiryFixture{
		store: st, orders: newChangeOrderFixture(st), authz: authz,
		access: accessSvc, namespaces: namespaces,
	}
}

func changeOrderExpirySiteAdmin() identity.Principal {
	return identity.Principal{
		Subject: "admin", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

func changeOrderExpiryAccessEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "namespace:create", Object: "", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: "",
		Outcome: "", RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

func (f *changeOrderExpiryFixture) createNamespace(t *testing.T, name namespace.Name) namespace.Namespace {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: name,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
	_, err := f.access.CreateNamespace(
		t.Context(), changeOrderExpiryAccessEntry(), changeOrderExpirySiteAdmin(), ns,
		access.CreateOptions{DefaultPlacement: false},
	)
	if err != nil {
		t.Fatalf("CreateNamespace(%s): %v", name, err)
	}

	stored, err := f.store.GetNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("GetNamespace(%s): %v", name, err)
	}

	return stored
}

func (f *changeOrderExpiryFixture) createOrder(
	t *testing.T, ns namespace.Namespace, at time.Time,
) changeorder.Order {
	t.Helper()

	unit := f.orders.AddUnit(t, ns.Name, "opentofu", "net-"+ns.Name.String())
	creator := changeorder.Actor{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Agent: ""}
	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: ns.Name, Title: "Rotate keys", Description: "", Creator: creator,
		Units: []identity.Object{unit},
	}, at)
	if err != nil {
		t.Fatalf("NewOrder: %v", err)
	}

	entry := audit.Entry{
		At: at, Namespace: ns.Name, Subject: "alice", IDPSubject: "", TokenID: "",
		Action: string(identity.ActionChangeOrderAuthor), Object: identity.NamespaceObject(ns.Name).String(),
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
		ObjectID: o.ID().String(), PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: audit.PrincipalKindPerson, JobID: "", Reason: "", Origin: nil,
	}
	stored, err := f.store.CreateChangeOrder(t.Context(), o, changeorder.Fenced{
		Fence: ns.Fence(), Entries: []audit.Entry{entry},
	})
	if err != nil {
		t.Fatalf("CreateChangeOrder: %v", err)
	}

	return stored
}

func (f *changeOrderExpiryFixture) revokeExpiryGrant(t *testing.T, ns namespace.Name, role string) {
	t.Helper()

	obj := identity.NamespaceObject(ns)
	grants, _, err := f.store.ListGrantsOn(t.Context(), obj, access.GrantQuery{
		AfterSubject: "", AfterRole: "", Subject: "", Role: role, Limit: access.MaxLimit,
	})
	if err != nil || len(grants) != 1 {
		t.Fatalf("ListGrantsOn(%s, %s) = %d, %v, want one", ns, role, len(grants), err)
	}
	_, err = f.access.Revoke(
		t.Context(), changeOrderExpiryAccessEntry(), changeOrderExpirySiteAdmin(), obj, grants[0].Grant.ID,
	)
	if err != nil {
		t.Fatalf("Revoke(%s): %v", role, err)
	}
}

func (f *changeOrderExpiryFixture) expirer(t *testing.T, now func() time.Time) *changeordersvc.Expirer {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("changeorder-expiry")
	if !ok {
		t.Fatal("no changeorder-expiry purpose")
	}
	s, err := changeordersvc.NewExpirer(changeordersvc.ExpirerConfig{
		Store: f.store, Namespaces: f.namespaces, Entries: f.store,
		Housekeeping: principal.Housekeeping(purpose), Authorizer: f.authz,
		Now: now, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewExpirer: %v", err)
	}

	return s
}

func (f *changeOrderExpiryFixture) expiryEntries(t *testing.T, ns namespace.Name) []audit.Entry {
	t.Helper()

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: 200, Before: 0})
	if err != nil {
		t.Fatalf("List audit %s: %v", ns, err)
	}
	out := make([]audit.Entry, 0, len(listing.Entries))
	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Action == string(identity.ActionChangeOrderExpire) {
			out = append(out, e)
		}
	}

	return out
}

func TestRevokeOfTheStoredGrantStopsChangeOrderExpiry(t *testing.T) {
	t.Parallel()

	for _, reaches := range []bool{false, true} {
		t.Run(
			map[bool]string{false: "installation reach false", true: "installation reach true"}[reaches],
			func(t *testing.T) {
				t.Parallel()
				testRevokeOfStoredGrantStopsChangeOrderExpiry(t, reaches)
			},
		)
	}
}

func testRevokeOfStoredGrantStopsChangeOrderExpiry(t *testing.T, reaches bool) {
	t.Helper()

	f := newChangeOrderExpiryFixture(t, reaches)
	acme := f.createNamespace(t, "acme")
	beta := f.createNamespace(t, "beta")
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	acmeOrder := f.createOrder(t, acme, created)
	betaOrder := f.createOrder(t, beta, created)
	now := created.Add(31 * 24 * time.Hour)
	purpose := changeOrderExpiryPurpose(t)
	checkStoredChangeOrderExpiryPrincipal(t, f, purpose)

	f.revokeExpiryGrant(t, acme.Name, purpose.NamespaceRole())
	res, err := f.expirer(t, func() time.Time { return now }).ExpireIdle(t.Context(), now)
	checkRevokedChangeOrderExpiryResult(t, res, err)
	checkRevokedChangeOrderExpiryOrders(t, f, acmeOrder, betaOrder)

	acmeEntries := f.expiryEntries(t, acme.Name)
	betaEntries := f.expiryEntries(t, beta.Name)
	checkChangeOrderExpiryEntry(t, acmeEntries, audit.OutcomeDenied, purpose.Subject(), acmeOrder.ID().String())
	checkChangeOrderExpiryEntry(t, betaEntries, audit.OutcomeSuccess, purpose.Subject(), betaOrder.ID().String())
}

func changeOrderExpiryPurpose(t *testing.T) principal.HousekeepingPurpose {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("changeorder-expiry")
	if !ok {
		t.Fatal("no changeorder-expiry purpose")
	}

	return purpose
}

func checkStoredChangeOrderExpiryPrincipal(
	t *testing.T, f *changeOrderExpiryFixture, purpose principal.HousekeepingPurpose,
) {
	t.Helper()

	stored, err := f.store.GetPrincipalBySubject(t.Context(), purpose.Subject())
	if err != nil {
		t.Fatalf("GetPrincipalBySubject: %v", err)
	}
	if stored.ID != purpose.ID() {
		t.Errorf("stored principal ID = %s, want %s", stored.ID, purpose.ID())
	}
	if stored.Kind != principal.KindService {
		t.Errorf("stored principal kind = %s", stored.Kind)
	}
	if stored.Source != principal.SourceBuiltin {
		t.Errorf("stored principal source = %s", stored.Source)
	}
}

func checkRevokedChangeOrderExpiryResult(t *testing.T, res changeordersvc.ExpireResult, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("ExpireIdle: %v", err)
	}
	if res.Expired != 1 {
		t.Errorf("expired = %d, want 1", res.Expired)
	}
	if res.Denied != 1 {
		t.Errorf("denied = %d, want 1", res.Denied)
	}
	if res.Failed != 0 {
		t.Errorf("failed = %d, want 0", res.Failed)
	}
}

func checkRevokedChangeOrderExpiryOrders(
	t *testing.T, f *changeOrderExpiryFixture, acmeOrder, betaOrder changeorder.Order,
) {
	t.Helper()

	acmeStored, err := f.store.GetChangeOrder(t.Context(), acmeOrder.ID())
	if err != nil {
		t.Fatalf("GetChangeOrder(acme): %v", err)
	}
	if acmeStored.State() != changeorder.StatePlanning {
		t.Errorf("acme state = %s, want planning", acmeStored.State())
	}
	betaStored, err := f.store.GetChangeOrder(t.Context(), betaOrder.ID())
	if err != nil {
		t.Fatalf("GetChangeOrder(beta): %v", err)
	}
	if betaStored.State() != changeorder.StateExpired {
		t.Errorf("beta state = %s, want expired", betaStored.State())
	}
}

func checkChangeOrderExpiryEntry(
	t *testing.T, entries []audit.Entry, outcome audit.Outcome, subject, objectID string,
) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("expiry entries = %d, want 1: %+v", len(entries), entries)
	}
	if entries[0].Outcome != outcome {
		t.Errorf("expiry outcome = %s, want %s", entries[0].Outcome, outcome)
	}
	if entries[0].Subject != subject {
		t.Errorf("expiry subject = %s, want %s", entries[0].Subject, subject)
	}
	if entries[0].ObjectID != objectID {
		t.Errorf("expiry object ID = %s, want %s", entries[0].ObjectID, objectID)
	}
}
