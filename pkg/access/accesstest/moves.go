package accesstest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/stack"
)

// namedCollections gives every collection the stable ID col-<name>.
type namedCollections struct{}

func (namedCollections) CollectionOf(context.Context, identity.Object) (string, bool, error) {
	return "", false, nil
}

func (namedCollections) CollectionID(_ context.Context, col identity.Object) (string, bool, error) {
	return "col-" + col.CollectionName(), true, nil
}

// missingCollections finds no collection.
type missingCollections struct{}

func (missingCollections) CollectionOf(context.Context, identity.Object) (string, bool, error) {
	return "", false, nil
}

func (missingCollections) CollectionID(context.Context, identity.Object) (string, bool, error) {
	return "", false, nil
}

// fixedCollections gives every collection one stable ID, as a port that holds
// a single generation of the collection answers.
type fixedCollections struct {
	id string
}

func (fixedCollections) CollectionOf(context.Context, identity.Object) (string, bool, error) {
	return "", false, nil
}

func (c fixedCollections) CollectionID(context.Context, identity.Object) (string, bool, error) {
	return c.id, true, nil
}

// moveStore is the store that the move cases need: the grants, the roles and
// the principals, the units and the namespaces.
type moveStore interface {
	access.Store
	access.Callers
	access.Units
	namespace.Store
	principal.Store
}

// moveCases are the cases of the move check and of the collection grants that
// a deleted collection leaves behind.
func moveCases() []struct {
	test func(t *testing.T, s access.Store)
	name string
} {
	return []struct {
		test func(t *testing.T, s access.Store)
		name string
	}{
		{name: "a move keeps the escalation check of the target's grants", test: testMoveEscalation},
		{name: "a move names a missing unit or collection with its own error", test: testMoveMissingTarget},
		{name: "a collection grant with an old stable ID gives nothing", test: testRenamedCollectionGrants},
		{name: "deleting a collection revokes its grants", test: testCollectionDeleteRevokes},
		{name: "a job approval collection follows a renamed stack ID", test: testJobApprovalCollectionAfterRename},
		{name: "a job approval collection refuses a deleted stack ID", test: testJobApprovalCollectionAfterDelete},
		{name: "a job approval collection refuses a reused stack name", test: testJobApprovalCollectionAfterNameReuse},
	}
}

// authorizerOver returns an authorizer and a service over s, with the
// collection port that port answers.
func authorizerOver(t *testing.T, s moveStore, port access.UnitCollections) (*access.Authorizer, *access.Service) {
	t.Helper()

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: s, Callers: s, Collections: port, Units: s, Principals: s,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	svc, err := access.NewService(access.ServiceConfig{
		Store: s, Directory: s, Namespaces: s, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: s, Roles: s, Callers: s, Principals: s, Collections: port, Units: s,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: nil,
		Settings:    nil,
		LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	return authz, svc
}

// seedStack stores the namespace acme and the Pulumi stack web/prod, whose
// stable ID is stk-web, so that the unit resolves through the inventory.
func seedStack(t *testing.T, s access.Store) {
	t.Helper()

	st, ok := s.(interface {
		namespace.Store
		CreateStack(ctx context.Context, st stack.Stack, fence namespace.Fence) error
	})
	if !ok {
		t.Skip("the store keeps no stacks")
	}

	ns := newNamespace("acme")
	if err := st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("stack ref: %v", err)
	}

	stk := stack.Stack{
		NamespaceID: "",
		CreatedAt:   at(0), UpdatedAt: at(0), Tags: map[string]string{}, Ref: ref, ID: "stk-web", Version: 0,
	}
	if err := st.CreateStack(t.Context(), stk, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}
}

// seedPrincipal stores the person with the subject name.
func seedPrincipal(t *testing.T, s moveStore, id, subject string) identity.Principal {
	t.Helper()

	p := principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), ID: id, Subject: subject, DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
		DisabledAt: time.Time{},
	}
	if err := s.CreatePrincipal(t.Context(), p, entry()); err != nil {
		t.Fatalf("create principal %q: %v", subject, err)
	}

	return identity.Principal{
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Subject:                subject,
		DisplayName:            "",
		Admin:                  false,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		Kind:                   "",
		Credential:             "",
		JobID:                  "",
	}
}

// testMoveEscalation runs the case of a move that gives the unit the grants of
// the target collection. A caller who may move a unit but holds less than the
// admin role on it is refused, although a direct grant of the admin role on the
// unit is refused too. A target with a role the caller holds is allowed.
func testMoveEscalation(t *testing.T, s access.Store) {
	t.Helper()

	ms, ok := s.(moveStore)
	if !ok {
		t.Skip("the store keeps no units, roles and principals")
	}

	seedStack(t, s)

	mallory := seedPrincipal(t, ms, "prn-mallory", "mallory")
	seedPrincipal(t, ms, "prn-carol", "carol")

	mustCreateRole(t, s, newRole("rol-move", "move",
		identity.ActionUnitRead, identity.ActionUnitManageAccess, identity.ActionUnitMove))
	mustCreateRole(t, s, newRole("rol-reader", "reader", identity.ActionUnitRead))

	unit := unitRef(t, "pulumi", "web/prod").WithUnitID("stk-web")
	sandbox := identity.CollectionObject("acme", "sandbox").WithCollectionID("col-sandbox")
	lab := identity.CollectionObject("acme", "lab").WithCollectionID("col-lab")

	mustCreateGrant(t, s, newGrant("grt-mallory-unit", principalSubject("prn-mallory"), "rol-move", unit))
	mustCreateGrant(t, s, newGrant("grt-carol-sandbox", principalSubject("prn-carol"), access.RoleAdmin, sandbox))
	mustCreateGrant(t, s, newGrant("grt-carol-lab", principalSubject("prn-carol"), "rol-reader", lab))

	_, svc := authorizerOver(t, ms, namedCollections{})

	_, err := svc.Grant(t.Context(), entry(), mallory, access.GrantInput{
		ExpiresAt: nil,
		Object:    unit, Role: access.RoleAdmin, Subject: principalSubject("prn-carol"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("direct grant of admin on the unit = %v, want ErrEscalation", err)
	}

	_, err = svc.CheckMove(t.Context(), mallory, unit, sandbox)
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("move into sandbox = %v, want ErrDenied wrapping ErrEscalation", err)
	}

	if _, err := svc.CheckMove(t.Context(), mallory, unit, lab); err != nil {
		t.Fatalf("move into lab = %v, want nil: the target gives only what the caller holds", err)
	}
}

// testMoveMissingTarget runs the case of a move check for a unit or a target
// collection that does not exist. The error wraps ErrNotFound and the sentinel
// that names the missing object, so a caller can tell the two apart.
func testMoveMissingTarget(t *testing.T, s access.Store) {
	t.Helper()

	ms, ok := s.(moveStore)
	if !ok {
		t.Skip("the store keeps no units, roles and principals")
	}

	seedStack(t, s)

	caller := seedPrincipal(t, ms, "prn-mallory", "mallory")
	unit := unitRef(t, "pulumi", "web/prod")
	gone := unitRef(t, "pulumi", "web/gone")
	sandbox := identity.CollectionObject("acme", "sandbox")

	cases := []struct {
		name       string
		port       access.UnitCollections
		unit       identity.Object
		target     identity.Object
		wantMissed error
		notMissed  error
	}{
		{
			name: "missing target collection", port: missingCollections{}, unit: unit, target: sandbox,
			wantMissed: access.ErrCollectionMissing, notMissed: access.ErrUnitMissing,
		},
		{
			name: "missing unit", port: namedCollections{}, unit: gone, target: sandbox,
			wantMissed: access.ErrUnitMissing, notMissed: access.ErrCollectionMissing,
		},
	}

	for i := range cases {
		tc := &cases[i]
		_, svc := authorizerOver(t, ms, tc.port)

		_, err := svc.CheckMove(t.Context(), caller, tc.unit, tc.target)
		if !errors.Is(err, access.ErrNotFound) || !errors.Is(err, tc.wantMissed) || errors.Is(err, tc.notMissed) {
			t.Errorf("%s: CheckMove = %v, want ErrNotFound wrapping only %v", tc.name, err, tc.wantMissed)
		}
	}
}

// testRenamedCollectionGrants runs the case of a grant on a collection whose
// name has a new stable ID: the grant gives nothing, so a re-created collection
// does not show the grants of the old one.
func testRenamedCollectionGrants(t *testing.T, s access.Store) {
	t.Helper()

	ms, ok := s.(moveStore)
	if !ok {
		t.Skip("the store keeps no principals and roles")
	}

	seedPrincipal(t, ms, "prn-alice", "alice")
	mustCreateRole(t, s, newRole("rol-coll-read", "collection reader", identity.ActionCollectionRead))

	old := identity.CollectionObject("acme", "payments").WithCollectionID("col-old")
	mustCreateGrant(t, s, newGrant("grt-alice-old", principalSubject("prn-alice"), "rol-coll-read", old))

	alice := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "alice",
		DisplayName:    "",
		Admin:          false,
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}

	for _, tc := range []struct {
		name string
		id   string
		want int
	}{
		{name: "the collection now holds another ID", id: "col-new", want: 0},
		{name: "the collection still holds the granted ID", id: "col-old", want: 1},
	} {
		authz, _ := authorizerOver(t, ms, fixedCollections{id: tc.id})

		scope, err := authz.ListObjects(t.Context(), alice, identity.ActionCollectionRead)
		if err != nil {
			t.Fatalf("%s: list objects: %v", tc.name, err)
		}

		if len(scope.Collections) != tc.want {
			t.Fatalf("%s: collections = %d, want %d", tc.name, len(scope.Collections), tc.want)
		}
	}
}

// testCollectionDeleteRevokes runs the case of a deleted collection: each grant
// on it is revoked, so a grant can neither be revoked by name nor reach a
// collection that is created under the same name later.
func testCollectionDeleteRevokes(t *testing.T, s access.Store) {
	t.Helper()

	cs, ok := s.(collection.Store)
	if !ok {
		t.Skip("the store keeps no collections")
	}

	ms, ok := s.(moveStore)
	if !ok {
		t.Skip("the store keeps no principals, roles and namespaces")
	}

	ns := newNamespace("acme")
	if err := ms.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	seedPrincipal(t, ms, "prn-dave", "dave")

	ref := collection.Ref{Namespace: "acme", Name: "payments"}
	old := collection.Collection{CreatedAt: at(0), ID: "col-old", Ref: ref}
	if err := cs.CreateCollection(t.Context(), old, ns.Fence(), scoped(entry(), "acme")); err != nil {
		t.Fatalf("create collection: %v", err)
	}

	grant := newGrant("grt-dave-old", principalSubject("prn-dave"), access.RoleViewer,
		identity.CollectionObject("acme", "payments").WithCollectionID("col-old"))
	mustCreateGrant(t, s, grant)

	service := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), ID: "prn-col-bot", Subject: "ci-deploy", DisplayName: "",
		Kind: principal.KindService, Source: principal.SourceLocal, Namespace: "acme", GroupCount: 0,
		DisabledAt: time.Time{}, BreakGlass: false,
	})
	if err := ms.CreateNamespacePrincipal(t.Context(), service, ns.Fence(), scoped(entry(), "acme")); err != nil {
		t.Fatalf("create principal: %v", err)
	}

	held := newGrant("grt-bot-old", principalSubject(service.ID), access.RoleViewer, grant.Object)
	mustCreateGrant(t, s, held)

	if err := cs.DeleteCollection(t.Context(), ref, ns.Fence(), scoped(entry(), "acme")); err != nil {
		t.Fatalf("delete collection: %v", err)
	}

	if _, err := s.GetGrant(t.Context(), grant.ID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("grant of a deleted collection = %v, want ErrNotFound", err)
	}

	lister, ok := s.(interface {
		List(ctx context.Context, ns namespace.Name, page audit.Page) (audit.Listing, error)
	})
	if !ok {
		return
	}

	listing, err := lister.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	checkCollectionRevoke(t, listing.Entries, grant, "")
	checkCollectionRevoke(t, listing.Entries, held, "ci-deploy")
}

// checkCollectionRevoke fails unless entries hold the end of g with the whole
// grant as the object and with name as the name of its service principal.
func checkCollectionRevoke(t *testing.T, entries []audit.Entry, g access.Grant, name string) {
	t.Helper()

	i := slices.IndexFunc(entries, func(e audit.Entry) bool { return e.ObjectID == g.ID })
	if i < 0 {
		t.Fatalf("the delete of the collection left no entry of the grant %q", g.ID)
	}

	got := ""

	for _, c := range entries[i].Changes {
		if c.Key == access.EntryNameKey {
			got = c.New
		}
	}

	if entries[i].Object != access.GrantRef(g) || got != name {
		t.Errorf("entry of the end of the grant = %q with the name %q, want %q with %q",
			entries[i].Object, got, access.GrantRef(g), name)
	}
}

type jobApprovalStore interface {
	moveStore
	collection.Store
	stack.Store
}

type jobApprovalWorld struct {
	store       jobApprovalStore
	authz       *access.Authorizer
	collections *collection.Service
	blue        identity.Principal
	green       identity.Principal
	fence       namespace.Fence
	ref         stack.Ref
	stored      identity.Object
}

type jobApprovalCollectionAnswer struct {
	name  string
	found bool
	err   error
}

func newJobApprovalWorld(t *testing.T, s access.Store) *jobApprovalWorld {
	t.Helper()

	store, ok := s.(jobApprovalStore)
	if !ok {
		t.Skip("the store keeps no stacks, collections, roles and principals")
	}

	seedCollections(t, store)

	blue := seedPrincipal(t, store, "prn-blue-admin", "blue-admin")
	green := seedPrincipal(t, store, "prn-green-admin", "green-admin")
	mustCreateGrant(t, store, newGrant("grt-blue-admin", principalSubject("prn-blue-admin"), access.RoleAdmin,
		identity.CollectionObject("acme", "blue").WithCollectionID("col-1")))
	mustCreateGrant(t, store, newGrant("grt-green-admin", principalSubject("prn-green-admin"), access.RoleAdmin,
		identity.CollectionObject("acme", "green").WithCollectionID("col-2")))

	collections, err := collection.NewService(collection.Config{Store: store, Namespaces: store, Now: nil})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now: nil, Store: store, Callers: store, Collections: collections, Units: store, Principals: store,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("stack ref: %v", err)
	}

	return &jobApprovalWorld{
		store: store, authz: authz, collections: collections, blue: blue, green: green,
		fence: fenceOf(t, store, "acme"), ref: ref, stored: webUnit(t),
	}
}

func requireJobApproval(
	t *testing.T, w *jobApprovalWorld, caller identity.Principal, unit identity.Object, want error,
) {
	t.Helper()

	err := w.authz.Authorize(t.Context(), caller, identity.ActionJobApprove, unit)
	if !errors.Is(err, want) {
		t.Fatalf("Authorize(job:approve, %s, %s) = %v, want %v", caller.Subject, unit.String(), err, want)
	}
}

func requireJobApprovalCollectionRead(
	t *testing.T, w *jobApprovalWorld, unit identity.Object, want jobApprovalCollectionAnswer,
) {
	t.Helper()

	ran := false
	var got jobApprovalCollectionAnswer
	check := func(ctx context.Context, reads access.GrantReads) error {
		rr, ok := reads.(access.ReachReads)
		if !ok {
			return errNotReachReads
		}
		ran = true
		got.name, got.found, got.err = rr.CollectionOf(ctx, unit)

		return errCheck
	}

	g := newGrant(
		GrantID("job-approval-collection-read"), principalSubject("prn-blue-admin"),
		access.RoleViewer, identity.NamespaceObject("acme"),
	)
	err := w.store.CreateGrant(t.Context(), g, w.fence, scoped(entry(), "acme"), check)
	if !errors.Is(err, errCheck) {
		t.Fatalf("grant with a collection read check: %v, want the check error", err)
	}
	if !ran {
		t.Fatal("the store did not run the collection read check")
	}
	if got.name != want.name || got.found != want.found || !errors.Is(got.err, want.err) {
		t.Fatalf(
			"transaction CollectionOf(%s) = %q, %t, %v; want %q, %t, %v",
			unit.String(), got.name, got.found, got.err, want.name, want.found, want.err,
		)
	}
}

func deleteJobApprovalStack(t *testing.T, w *jobApprovalWorld) {
	t.Helper()

	deletion := inventory.Deletion{Entry: scoped(entry(), "acme"), PurgeAfter: at(10)}
	if err := w.store.DeleteStack(t.Context(), w.ref, w.fence, stack.EmptyGuard(), deletion); err != nil {
		t.Fatalf("delete stack: %v", err)
	}
}

func testJobApprovalCollectionAfterRename(t *testing.T, s access.Store) {
	t.Helper()

	w := newJobApprovalWorld(t, s)
	requireJobApproval(t, w, w.blue, w.stored, nil)
	requireJobApproval(t, w, w.green, w.stored, identity.ErrDenied)

	if err := w.store.RenameStack(t.Context(), w.ref, "prod-2", w.fence, scoped(entry(), "acme")); err != nil {
		t.Fatalf("rename stack: %v", err)
	}

	requireJobApproval(t, w, w.blue, w.stored, nil)
	requireJobApproval(t, w, w.green, w.stored, identity.ErrDenied)
	requireJobApprovalCollectionRead(t, w, w.stored, jobApprovalCollectionAnswer{name: "blue", found: true, err: nil})

	name, found, err := w.collections.CollectionOf(t.Context(), w.stored)
	if err != nil || !found || name != "blue" {
		t.Fatalf("CollectionOf after rename = %q, %t, %v; want blue, true, nil", name, found, err)
	}
}

func testJobApprovalCollectionAfterDelete(t *testing.T, s access.Store) {
	t.Helper()

	w := newJobApprovalWorld(t, s)
	deleteJobApprovalStack(t, w)

	requireJobApproval(t, w, w.blue, w.stored, collection.ErrUnitNotFound)
	requireJobApprovalCollectionRead(t, w, w.stored, jobApprovalCollectionAnswer{
		name: "", found: false, err: collection.ErrUnitNotFound,
	})

	name, found, err := w.collections.CollectionOf(t.Context(), w.stored)
	if found || name != "" || !errors.Is(err, collection.ErrUnitNotFound) {
		t.Fatalf("CollectionOf after delete = %q, %t, %v; want empty, false, ErrUnitNotFound", name, found, err)
	}
}

func testJobApprovalCollectionAfterNameReuse(t *testing.T, s access.Store) {
	t.Helper()

	w := newJobApprovalWorld(t, s)
	deleteJobApprovalStack(t, w)

	replacement := stack.Stack{
		NamespaceID: "", CreatedAt: at(1), UpdatedAt: at(1), Tags: map[string]string{},
		Ref: w.ref, ID: "stk-new", Version: 0,
	}
	if err := w.store.CreateStack(t.Context(), replacement, w.fence); err != nil {
		t.Fatalf("create replacement stack: %v", err)
	}

	move := moveTo("", "green", "col-2")
	if err := w.store.SetUnitCollection(t.Context(), move, w.fence, scoped(entry(), "acme")); err != nil {
		t.Fatalf("place replacement stack: %v", err)
	}

	requireJobApproval(t, w, w.green, w.stored, collection.ErrUnitNotFound)
	requireJobApprovalCollectionRead(t, w, w.stored, jobApprovalCollectionAnswer{
		name: "", found: false, err: collection.ErrUnitNotFound,
	})
	requireJobApproval(t, w, w.green, w.stored.WithUnitID("stk-new"), nil)
	requireJobApproval(t, w, w.blue, w.stored.WithUnitID("stk-new"), identity.ErrDenied)
	requireJobApprovalCollectionRead(t, w, w.stored.WithUnitID("stk-new"), jobApprovalCollectionAnswer{
		name: "green", found: true, err: nil,
	})
}
