package subscriptionsvc_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/subscriptionsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The IDs of the fake units and collections. The fake namespace acme holds
// acmeUnit and acmeCol. otherUnit is a unit of another namespace.
const (
	acmeUnit  = "ws-acmenet1"
	otherUnit = "ws-othernet1"
	acmeCol   = "col-acmecore1"
)

// fakeObjects is a notify.FilterObjects over fixed units and collections of
// two namespaces. A unit answers only in its own namespace ID.
type fakeObjects struct {
	// renamed shows a new reference for acmeUnit.
	renamed bool
	// gone answers acmeUnit and acmeCol as deleted.
	gone bool
}

func (f fakeObjects) FilterUnit(_ context.Context, scope notify.Scope, id string) (notify.FilterUnit, error) {
	units := map[string]notify.FilterUnit{
		acmeUnit:  {ID: acmeUnit, Tool: notify.ToolOpenTofu, Reference: "opentofu:acme/network", CollectionID: ""},
		otherUnit: {ID: otherUnit, Tool: notify.ToolOpenTofu, Reference: "opentofu:other/network", CollectionID: ""},
	}
	owner := map[string]namespace.ID{acmeUnit: "ns-acme", otherUnit: "ns-other"}

	if f.renamed {
		units[acmeUnit] = notify.FilterUnit{
			ID: acmeUnit, Tool: notify.ToolOpenTofu, Reference: "opentofu:acme/core-network", CollectionID: "",
		}
	}

	u, ok := units[id]
	if !ok || owner[id] != scope.ID() || (f.gone && id == acmeUnit) {
		return notify.FilterUnit{}, notify.ErrNotFound
	}

	return u, nil
}

func (f fakeObjects) FilterReference(ctx context.Context, scope notify.Scope, e notify.ObjectEntry) (string, error) {
	switch e.Kind() {
	case notify.EntryUnit:
		u, err := f.FilterUnit(ctx, scope, e.ID())

		return u.Reference, err
	case notify.EntryCollection:
		if e.ID() != acmeCol || scope.ID() != "ns-acme" || f.gone {
			return "", notify.ErrNotFound
		}

		return "acme/core", nil
	case notify.EntrySettings:
		return "", nil
	default:
		return "", notify.ErrInvalid
	}
}

// noObjects returns the fake with the units and collections as made.
func noObjects() fakeObjects {
	return fakeObjects{renamed: false, gone: false}
}

// recordingSubs is a notify.Subscriptions that holds one sink and keeps each
// put.
type recordingSubs struct {
	subscriptionPort

	puts *[]notify.Subscription
	list []notify.Subscription
}

func (r recordingSubs) Sinks(context.Context, notify.Scope) ([]notify.Sink, error) {
	return []notify.Sink{{
		ID: "snk-1", Scope: notify.NewNamespaceScope("ns-acme", "acme"), Kind: notify.SinkWebhook, Name: "ops",
		Platform: "", Target: "", SecretRefs: nil, CreatedBy: "prn-alice", Version: 1,
	}}, nil
}

func (r recordingSubs) PutSubscription(
	_ context.Context, s notify.Subscription, _ namespace.Fence, _ audit.Entry,
) error {
	*r.puts = append(*r.puts, s)

	return nil
}

func (r recordingSubs) Subscriptions(context.Context, notify.Scope) ([]notify.Subscription, error) {
	return r.list, nil
}

func filterService(t *testing.T, objects fakeObjects, list []notify.Subscription) (
	*subscriptionsvc.Service, *[]notify.Subscription,
) {
	t.Helper()

	puts := &[]notify.Subscription{}

	svc, err := subscriptionsvc.NewService(subscriptionsvc.Config{
		Subscriptions: recordingSubs{subscriptionPort: nil, puts: puts, list: list},
		Deliveries:    fakeDeliveries{Deliveries: nil, rows: nil, countErr: nil},
		Namespaces:    fakeNamespaces{}, Objects: objects, Authorizer: allowAll(), Now: at,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc, puts
}

func filterCaller() *subscriptionsvc.Caller {
	var by audit.Entry

	return &subscriptionsvc.Caller{
		Principal: identity.Principal{
			Subject: "alice", DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
			Kind: identity.KindPerson, Credential: identity.CredentialAccessToken, JobID: "",
		},
		PrincipalID: "prn-alice",
		By:          by,
	}
}

func entryOf(t *testing.T, kind notify.EntryKind, id string) notify.ObjectEntry {
	t.Helper()

	e, err := notify.NewObjectEntry(kind, id)
	if err != nil {
		t.Fatalf("entry %s %s: %v", kind, id, err)
	}

	return e
}

func objectsFilter(es ...notify.ObjectEntry) notify.Filter {
	return notify.Filter{Types: nil, Objects: es, Tools: nil, MinSeverity: notify.SeverityInfo}
}

// TestCreateRefusesObjectsOfOtherNamespaces is the hostile table of the
// service: the namespace must hold each ID, and nothing is stored on a
// refusal. Remove the read of each entry in resolveFilter and the unit of
// another namespace is stored.
func TestCreateRefusesObjectsOfOtherNamespaces(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		objects fakeObjects
		filter  notify.Filter
		want    error
	}{
		{
			"a unit of another namespace",
			noObjects(),
			objectsFilter(entryOf(t, notify.EntryUnit, otherUnit)),
			subscriptionsvc.ErrObjectNotInNamespace,
		},
		{
			"an unknown unit ID",
			noObjects(),
			objectsFilter(entryOf(t, notify.EntryUnit, "ws-unknown1")),
			subscriptionsvc.ErrObjectNotInNamespace,
		},
		{
			"a deleted unit",
			fakeObjects{renamed: false, gone: true},
			objectsFilter(entryOf(t, notify.EntryUnit, acmeUnit)),
			subscriptionsvc.ErrObjectNotInNamespace,
		},
		{
			"a deleted collection",
			fakeObjects{renamed: false, gone: true},
			objectsFilter(entryOf(t, notify.EntryCollection, acmeCol)),
			subscriptionsvc.ErrObjectNotInNamespace,
		},
		{"the zero entry", noObjects(), objectsFilter(notify.ObjectEntry{}), notify.ErrInvalid},
		{"an unknown tool", noObjects(), notify.Filter{
			Types: nil, Objects: nil, Tools: []string{"terraform"}, MinSeverity: notify.SeverityInfo,
		}, notify.ErrInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, puts := filterService(t, tc.objects, nil)

			_, err := svc.Create(
				t.Context(),
				filterCaller(),
				"acme",
				subscriptionsvc.New{Sink: "snk-1", Filter: tc.filter},
			)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Create err = %v, want %v", err, tc.want)
			}

			if len(*puts) != 0 {
				t.Fatalf("Create stored %d subscriptions, want none", len(*puts))
			}
		})
	}
}

// TestCreateStoresTheReferenceOfTheStore shows that a reference that the
// caller sets never stays: the service stores the reference that the store
// reads for the ID.
func TestCreateStoresTheReferenceOfTheStore(t *testing.T) {
	t.Parallel()

	svc, puts := filterService(t, noObjects(), nil)

	forged, err := entryOf(t, notify.EntryUnit, acmeUnit).WithReference("opentofu:other/payments")
	if err != nil {
		t.Fatalf("reference: %v", err)
	}

	filter := objectsFilter(forged, entryOf(t, notify.EntryCollection, acmeCol))
	in := subscriptionsvc.New{Sink: "snk-1", Filter: filter}

	_, err = svc.Create(t.Context(), filterCaller(), "acme", in)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if len(*puts) != 1 {
		t.Fatalf("Create stored %d subscriptions, want 1", len(*puts))
	}

	got := (*puts)[0].Filter.Objects
	if got[0].Reference() != "opentofu:acme/network" || got[1].Reference() != "acme/core" {
		t.Fatalf("stored references = %q and %q, want the references of the store", got[0].Reference(),
			got[1].Reference())
	}
}

// TestListShowsTheCurrentReference shows that a rename changes the label and
// keeps the entry, and that a deleted unit shows as missing.
func TestListShowsTheCurrentReference(t *testing.T) {
	t.Parallel()

	stored := notify.Subscription{
		ID: "sub-1", Scope: notify.NewNamespaceScope("ns-acme", "acme"), Sink: "snk-1",
		Filter: objectsFilter(entryOf(t, notify.EntryUnit, acmeUnit)),
		State:  notify.SubscriptionStateActive, Reason: "", CreatedBy: "prn-alice", Version: 1,
	}

	svc, _ := filterService(t, fakeObjects{renamed: true, gone: false}, []notify.Subscription{stored})

	got, err := svc.Get(t.Context(), filterCaller().Principal, "acme", "sub-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if e := got.Filter.Objects[0]; e.ID() != acmeUnit || e.Reference() != "opentofu:acme/core-network" || e.Missing() {
		t.Fatalf("entry after a rename = %s %q missing %t, want %s with the new reference", e.ID(), e.Reference(),
			e.Missing(), acmeUnit)
	}

	stored.Filter = objectsFilter(entryOf(t, notify.EntryUnit, acmeUnit))
	svc, _ = filterService(t, fakeObjects{renamed: false, gone: true}, []notify.Subscription{stored})

	got, err = svc.Get(t.Context(), filterCaller().Principal, "acme", "sub-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if e := got.Filter.Objects[0]; !e.Missing() || e.Reference() != "" {
		t.Fatalf("entry of a deleted unit: missing %t reference %q, want missing and no reference", e.Missing(),
			e.Reference())
	}
}

// fakeAuthz is an identity.Authorizer that denies the read of the units and
// the collections in hidden, and answers err for every other check when err is
// set.
type fakeAuthz struct {
	identity.Authorizer

	hidden map[string]bool
	err    error
}

func (a fakeAuthz) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.err != nil {
		return a.err
	}

	switch {
	case action == identity.ActionUnitRead && obj.IsUnit() && a.hidden[obj.String()]:
		return fmt.Errorf("%w: unit", identity.ErrDenied)
	case action == identity.ActionCollectionRead && obj.IsCollection() && a.hidden[obj.CollectionID()]:
		return fmt.Errorf("%w: collection", identity.ErrDenied)
	default:
		return nil
	}
}

// allowAll returns the authorizer that allows each read.
func allowAll() fakeAuthz {
	return fakeAuthz{Authorizer: nil, hidden: nil, err: nil}
}

// foreignObjects answers the reference of a unit of another namespace for the
// unit acmeUnit: a store that answers the wrong unit.
type foreignObjects struct {
	fakeObjects
}

func (f foreignObjects) FilterReference(ctx context.Context, scope notify.Scope, e notify.ObjectEntry) (string, error) {
	if e.Kind() == notify.EntryUnit && e.ID() == acmeUnit {
		return "opentofu:other/network", nil
	}

	return f.fakeObjects.FilterReference(ctx, scope, e)
}

// swappedObjects answers the reference of a collection for the unit acmeUnit:
// a store that answers an object of another kind.
type swappedObjects struct {
	fakeObjects
}

func (f swappedObjects) FilterReference(ctx context.Context, scope notify.Scope, e notify.ObjectEntry) (string, error) {
	if e.Kind() == notify.EntryUnit && e.ID() == acmeUnit {
		return "acme/core", nil
	}

	return f.fakeObjects.FilterReference(ctx, scope, e)
}

func authzService(t *testing.T, objects notify.FilterObjects, authz identity.Authorizer, list []notify.Subscription) (
	*subscriptionsvc.Service, *[]notify.Subscription,
) {
	t.Helper()

	puts := &[]notify.Subscription{}

	svc, err := subscriptionsvc.NewService(subscriptionsvc.Config{
		Subscriptions: recordingSubs{subscriptionPort: nil, puts: puts, list: list},
		Deliveries:    fakeDeliveries{Deliveries: nil, rows: nil, countErr: nil},
		Namespaces:    fakeNamespaces{}, Objects: objects, Authorizer: authz, Now: at,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc, puts
}

var errAuthzDown = errors.New("authorizer down")

// TestWriteRefusesObjectsTheCallerCannotRead is the hostile table of the
// service for the read of each entry: a create or a replace that names a unit
// or a collection that the writer cannot read stores nothing. Remove the read
// check of resolveFilter and the hidden unit is stored with its name.
func TestWriteRefusesObjectsTheCallerCannotRead(t *testing.T) {
	t.Parallel()

	stored := notify.Subscription{
		ID: "sub-1", Scope: notify.NewNamespaceScope("ns-acme", "acme"), Sink: "snk-1",
		Filter: objectsFilter(), State: notify.SubscriptionStateActive, Reason: "", CreatedBy: "prn-alice",
		Version: 1,
	}

	cases := []struct {
		name    string
		objects notify.FilterObjects
		authz   fakeAuthz
		filter  notify.Filter
		want    error
	}{
		{
			"a hidden unit", noObjects(),
			fakeAuthz{Authorizer: nil, hidden: map[string]bool{"opentofu:acme/network": true}, err: nil},
			objectsFilter(entryOf(t, notify.EntryUnit, acmeUnit)), subscriptionsvc.ErrObjectNotReadable,
		},
		{
			"a hidden collection", noObjects(),
			fakeAuthz{Authorizer: nil, hidden: map[string]bool{acmeCol: true}, err: nil},
			objectsFilter(entryOf(t, notify.EntryCollection, acmeCol)), subscriptionsvc.ErrObjectNotReadable,
		},
		{
			"a store reference of another namespace",
			foreignObjects{fakeObjects: noObjects()},
			allowAll(),
			objectsFilter(entryOf(t, notify.EntryUnit, acmeUnit)), subscriptionsvc.ErrObjectNotReadable,
		},
		{
			"a store reference of another kind",
			swappedObjects{fakeObjects: noObjects()},
			allowAll(),
			objectsFilter(entryOf(t, notify.EntryUnit, acmeUnit)), subscriptionsvc.ErrObjectNotReadable,
		},
		{
			"an authorizer that cannot decide", noObjects(),
			fakeAuthz{Authorizer: nil, hidden: nil, err: errAuthzDown},
			objectsFilter(entryOf(t, notify.EntryUnit, acmeUnit)), errAuthzDown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, puts := authzService(t, tc.objects, tc.authz, []notify.Subscription{stored})

			_, err := svc.Create(t.Context(), filterCaller(), "acme",
				subscriptionsvc.New{Sink: "snk-1", Filter: tc.filter})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Create err = %v, want %v", err, tc.want)
			}

			_, err = svc.Replace(t.Context(), filterCaller(), "acme", "sub-1", subscriptionsvc.Change{
				Version: 1, Sink: "snk-1", Filter: tc.filter, State: notify.SubscriptionStateActive,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Replace err = %v, want %v", err, tc.want)
			}

			if len(*puts) != 0 {
				t.Fatalf("stored %d subscriptions, want none", len(*puts))
			}
		})
	}
}

// TestReadHidesTheReferenceOfHiddenObjects shows that a reader who cannot
// read a unit or a collection of a filter sees its entry with no reference,
// also not the stored one. Remove the read check of showFilter and the name
// shows.
func TestReadHidesTheReferenceOfHiddenObjects(t *testing.T) {
	t.Parallel()

	unit, err := entryOf(t, notify.EntryUnit, acmeUnit).WithReference("opentofu:acme/network")
	if err != nil {
		t.Fatalf("reference: %v", err)
	}

	col, err := entryOf(t, notify.EntryCollection, acmeCol).WithReference("acme/core")
	if err != nil {
		t.Fatalf("reference: %v", err)
	}

	stored := notify.Subscription{
		ID: "sub-1", Scope: notify.NewNamespaceScope("ns-acme", "acme"), Sink: "snk-1",
		Filter: objectsFilter(unit, col), State: notify.SubscriptionStateActive, Reason: "",
		CreatedBy: "prn-alice", Version: 1,
	}

	authz := fakeAuthz{Authorizer: nil, hidden: map[string]bool{"opentofu:acme/network": true, acmeCol: true}, err: nil}

	for _, objects := range []notify.FilterObjects{noObjects(), foreignObjects{fakeObjects: noObjects()}} {
		svc, _ := authzService(t, objects, authz, []notify.Subscription{stored})
		wantHiddenEntries(t, svc)
	}

	svc, _ := authzService(t, noObjects(), fakeAuthz{Authorizer: nil, hidden: nil, err: errAuthzDown},
		[]notify.Subscription{stored})

	if _, err := svc.List(t.Context(), filterCaller().Principal, "acme"); !errors.Is(err, errAuthzDown) {
		t.Fatalf("List with an authorizer that cannot decide: err = %v, want %v", err, errAuthzDown)
	}
}

// wantHiddenEntries checks that List and Get of sub-1 show each object entry
// with no reference and not missing.
func wantHiddenEntries(t *testing.T, svc *subscriptionsvc.Service) {
	t.Helper()

	listed, err := svc.List(t.Context(), filterCaller().Principal, "acme")
	if err != nil || len(listed) != 1 {
		t.Fatalf("List = %d subscriptions, %v, want 1", len(listed), err)
	}

	got, err := svc.Get(t.Context(), filterCaller().Principal, "acme", "sub-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	for _, objects := range [][]notify.ObjectEntry{listed[0].Filter.Objects, got.Filter.Objects} {
		for _, e := range objects {
			if e.Reference() != "" || e.Missing() {
				t.Fatalf("entry %s %s: reference %q missing %t, want no reference and not missing", e.Kind(),
					e.ID(), e.Reference(), e.Missing())
			}
		}
	}
}
