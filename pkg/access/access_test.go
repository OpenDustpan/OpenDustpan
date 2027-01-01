package access_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/access/accesstest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/identity/identitytest"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// collections is a fixed map from the wire form of a unit to its collection.
type collections map[string]string

func (c collections) CollectionOf(_ context.Context, unit identity.Object) (string, bool, error) {
	name, ok := c[unit.String()]

	return name, ok, nil
}

// CollectionID gives a collection that some unit is in the stable ID col-<name>.
// A collection that no unit is in does not exist here.
func (c collections) CollectionID(_ context.Context, col identity.Object) (string, bool, error) {
	for _, name := range c {
		if name == col.CollectionName() {
			return "col-" + name, true, nil
		}
	}

	return "", false, nil
}

// errCollectionAbsent is the answer of the fake for a collection with no unit.
var errCollectionAbsent = errors.New("collection not found")

// CollectionUnitIDs gives the stable IDs of the pulumi units of the collection
// col in its namespace, with the IDs that fixture.unit makes. A unit of another
// namespace is never in the answer, also when its collection has the same name.
func (c collections) CollectionUnitIDs(ctx context.Context, col identity.Object) ([]string, error) {
	if id, found, err := c.CollectionID(ctx, col); err != nil || !found || id != col.CollectionID() {
		return nil, errCollectionAbsent
	}

	prefix := "pulumi:" + col.Namespace().String() + "/"
	ids := []string{}

	for unit, name := range c {
		if name != col.CollectionName() || !strings.HasPrefix(unit, prefix) {
			continue
		}

		ids = append(ids, "stk-"+strings.ReplaceAll(strings.TrimPrefix(unit, prefix), "/", "-"))
	}

	slices.Sort(ids)

	return ids, nil
}

// fixture is one store with an authorizer and a service over it.
type fixture struct {
	store *sqlite.Store
	authz *access.Authorizer
	svc   *access.Service
	units collections
}

func newFixture(tb testing.TB) *fixture {
	tb.Helper()

	units := collections{}

	f := newFixtureWithCollections(tb, units)
	f.units = units

	return f
}

// newFixtureWithCollections returns a fixture whose authorizer reads units
// through the collection port.
func newFixtureWithCollections(tb testing.TB, units access.UnitCollections) *fixture {
	tb.Helper()

	return newFixtureWithSettings(tb, units, nil)
}

// newFixtureWithSettings returns a fixture whose authorizer reads units
// through the collection port and whose service reads the installation
// settings through settings.
func newFixtureWithSettings(tb testing.TB, units access.UnitCollections, settings access.Settings) *fixture {
	tb.Helper()

	return newFixtureAt(tb, units, settings, filepath.Join(tb.TempDir(), "dustpan.db"), nil)
}

func newFixtureAt(
	tb testing.TB,
	units access.UnitCollections,
	settings access.Settings,
	path string,
	now func() time.Time,
) *fixture {
	tb.Helper()
	st, err := sqlite.Open(tb.Context(), path)
	if err != nil {
		tb.Fatalf("open store: %v", err)
	}

	tb.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			tb.Errorf("close store: %v", closeErr)
		}
	})

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: st, Collections: units, Units: st, Principals: st,
	})
	if err != nil {
		tb.Fatalf("new authorizer: %v", err)
	}

	authz = authz.WithSettingsPort(settings)

	// A fixture with no settings port reads the default, true, in its reach too.
	reachSettings := settings
	if reachSettings == nil {
		reachSettings = access.FixedSettings(true)
	}

	svc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st,
			Collections: units, Units: st, Settings: reachSettings,
			Now: nil,
		},
		Now: now, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: settings, LimitGroups: nil,
	})
	if err != nil {
		tb.Fatalf("new service: %v", err)
	}

	f := &fixture{store: st, authz: authz, svc: svc, units: nil}

	for _, ns := range []namespace.Name{"acme", "beta"} {
		f.namespace(tb, ns)
	}

	return f
}

func (f *fixture) namespace(tb testing.TB, ns namespace.Name) {
	tb.Helper()

	err := f.store.CreateNamespace(tb.Context(), namespace.Namespace{
		ID:        namespace.NewID(),
		CreatedAt: time.Unix(0, 0), Name: ns, PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	})
	if err != nil {
		tb.Fatalf("create namespace %q: %v", ns, err)
	}
}

// person stores a principal with the ID "prn-<subject>" and returns its
// caller.
func (f *fixture) person(tb testing.TB, subject string) identity.Principal {
	tb.Helper()

	err := f.store.CreatePrincipal(tb.Context(), principal.Principal{
		CreatedAt:   time.Unix(0, 0),
		UpdatedAt:   time.Unix(0, 0),
		ID:          "prn-" + subject,
		Subject:     subject,
		DisplayName: "",
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
		DisabledAt:  time.Time{},
	}, storetest.ServerChange(time.Unix(0, 0), "principal:prn-"+subject))
	if err != nil {
		tb.Fatalf("create principal %q: %v", subject, err)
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

// group stores the group "grp-<name>" with the members.
func (f *fixture) group(tb testing.TB, name string, members ...string) access.Subject {
	tb.Helper()

	ctx := tb.Context()
	id := "grp-" + name

	grp := principal.Group{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), ID: id, Name: name, Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := f.store.CreateGroup(ctx, grp, storetest.ServerChange(time.Unix(0, 0), "group:"+id)); err != nil {
		tb.Fatalf("create group %q: %v", name, err)
	}

	for _, m := range members {
		mem := principal.Membership{
			AddedAt: time.Unix(0, 0), SuspendedAt: time.Time{}, GroupID: id, PrincipalID: "prn-" + m,
			Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
			Pinned: false,
		}
		allowCheck := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })
		change := storetest.ServerChange(time.Unix(0, 0), "group:"+id)
		if err := f.store.AddMember(ctx, mem, change, allowCheck, nil); err != nil {
			tb.Fatalf("add member %q: %v", m, err)
		}
	}

	return access.Subject{Kind: access.SubjectGroup, ID: id}
}

// unit returns the unit obj with its stable ID, and makes its stack first
// when it does not exist: a grant names a unit that exists.
func (f *fixture) unit(tb testing.TB, obj identity.Object) identity.Object {
	tb.Helper()

	ctx := tb.Context()

	if id, found, err := f.store.UnitID(ctx, obj); err != nil || found {
		if err != nil {
			tb.Fatalf("unit ID: %v", err)
		}

		return obj.WithUnitID(id)
	}

	ns, err := f.store.GetNamespace(ctx, obj.Namespace())
	if err != nil {
		tb.Fatalf("namespace of unit: %v", err)
	}

	project, name, _ := strings.Cut(obj.UnitName(), "/")

	ref, err := stack.ParseRef(obj.Namespace().String(), project, name)
	if err != nil {
		tb.Fatalf("stack ref: %v", err)
	}

	st := stack.Stack{
		NamespaceID: "",
		CreatedAt:   time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), Tags: map[string]string{}, Ref: ref,
		ID: stack.ID("stk-" + strings.ReplaceAll(obj.UnitName(), "/", "-")), Version: 0,
	}
	if err := f.store.CreateStack(ctx, st, ns.Fence()); err != nil {
		tb.Fatalf("create stack: %v", err)
	}

	return obj.WithUnitID(string(st.ID))
}

// grant stores a grant of role on obj to subject, with no check. A unit
// gets its stack first.
// serviceOverGrantStore returns a service like the one of f that reads and writes
// through store.
func (f *fixture) serviceOverGrantStore(tb testing.TB, store access.Store) *access.Service {
	tb.Helper()

	st := f.store

	svc, err := access.NewService(access.ServiceConfig{
		Store: store, Directory: st, Namespaces: st, Authorizer: f.authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		tb.Fatalf("new service: %v", err)
	}

	return svc
}

func (f *fixture) grant(tb testing.TB, subject access.Subject, role string, obj identity.Object) {
	tb.Helper()

	if obj.IsUnit() {
		obj = f.unit(tb, obj)
	}

	if obj.IsCollection() {
		id, found, err := f.units.CollectionID(tb.Context(), obj)
		if err != nil || !found {
			tb.Fatalf("collection %q has no unit: found %t, err %v", obj.String(), found, err)
		}

		obj = obj.WithCollectionID(id)
	}

	fence, e := storetest.GrantWrite(tb, f.store, obj, time.Unix(0, 0), "grant:test")

	err := f.store.CreateGrant(tb.Context(), access.Grant{
		ExpiresAt: nil,
		CreatedAt: time.Unix(0, 0), Condition: nil, Object: obj,
		ID:   accesstest.GrantID(fmt.Sprintf("%s-%s-%s", subject.ID, role, obj.String())),
		Role: role, CreatedBy: "admin", Subject: subject,
	}, fence, e, nil)
	if err != nil {
		tb.Fatalf("create grant: %v", err)
	}
}

// collection makes the collection of obj exist: a unit that the fake
// reports in it. A grant on a collection that does not exist is refused.
func (f *fixture) collection(obj identity.Object) {
	f.units[obj.Namespace().String()+"/member-of-"+obj.CollectionName()] = obj.CollectionName()
}

// admin returns the bootstrap admin caller, which holds every action.
func admin() identity.Principal {
	return identity.Principal{
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Subject:                "admin",
		DisplayName:            "",
		Admin:                  true,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		Kind:                   "",
		Credential:             "",
		JobID:                  "",
	}
}

func prn(subject string) access.Subject {
	return access.Subject{Kind: access.SubjectPrincipal, ID: "prn-" + subject}
}

func unitObject(tb testing.TB, ns namespace.Name, name string) identity.Object {
	tb.Helper()

	obj, err := identity.UnitObject("pulumi", ns, name)
	if err != nil {
		tb.Fatalf("unit object: %v", err)
	}

	return obj
}

// check is one expected decision.
type check struct {
	obj    identity.Object
	action identity.Action
	allow  bool
}

func assertChecks(t *testing.T, authz *access.Authorizer, p identity.Principal, checks []check) {
	t.Helper()

	for i := range checks {
		c := &checks[i]
		err := authz.Authorize(t.Context(), p, c.action, c.obj)

		switch {
		case c.allow && err != nil:
			t.Errorf("%s %s on %q = %v, want allowed", p.Subject, c.action, c.obj.String(), err)
		case !c.allow && !errors.Is(err, identity.ErrDenied):
			t.Errorf("%s %s on %q = %v, want ErrDenied", p.Subject, c.action, c.obj.String(), err)
		default:
		}
	}
}

func TestContainment(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ns := f.person(t, "nsviewer")
	coll := f.person(t, "collviewer")
	site := f.person(t, "siteviewer")
	unitOnly := f.person(t, "unitviewer")

	web := unitObject(t, "acme", "web/prod")
	api := unitObject(t, "acme", "api/prod")
	other := unitObject(t, "beta", "web/prod")
	payments := identity.CollectionObject("acme", "payments")
	f.units[web.String()] = "payments"

	f.grant(t, prn("nsviewer"), access.RoleViewer, identity.NamespaceObject("acme"))
	f.grant(t, prn("collviewer"), access.RoleViewer, payments)
	f.grant(t, prn("siteviewer"), access.RoleViewer, identity.ServerObject())
	f.grant(t, prn("unitviewer"), access.RoleViewer, web)

	read := identity.ActionUnitRead

	assertChecks(t, f.authz, ns, []check{
		{web, read, true},
		{api, read, true},
		{payments, identity.ActionCollectionRead, true},
		{identity.NamespaceObject("acme"), identity.ActionNamespaceRead, true},
		{other, read, false},
		{web, identity.ActionUnitWrite, false},
		{web, identity.ActionUnitReadSecrets, false},
	})
	assertChecks(t, f.authz, coll, []check{
		{web, read, true},
		{payments, identity.ActionCollectionRead, true},
		{api, read, false},
		{identity.NamespaceObject("acme"), identity.ActionNamespaceRead, false},
	})
	assertChecks(t, f.authz, site, []check{{web, read, true}, {api, read, true}, {other, read, true}})
	assertChecks(t, f.authz, unitOnly, []check{
		{web, read, true}, {api, read, false}, {payments, identity.ActionCollectionRead, false},
	})
}

func TestGroupGrants(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	member := f.person(t, "member")
	outsider := f.person(t, "outsider")
	ops := f.group(t, "ops", "member")
	web := unitObject(t, "acme", "web/prod")

	f.grant(t, ops, access.RoleWriter, identity.NamespaceObject("acme"))

	assertChecks(t, f.authz, member, []check{
		{web, identity.ActionUnitWrite, true},
		{web, identity.ActionUnitReadSecrets, true},
	})
	assertChecks(t, f.authz, outsider, []check{{web, identity.ActionUnitRead, false}})

	err := f.store.RemoveMember(
		t.Context(),
		ops.ID,
		"prn-member",
		storetest.ServerChange(time.Unix(0, 0), "group:x"),
	)
	if err != nil {
		t.Fatalf("remove member: %v", err)
	}

	assertChecks(t, f.authz, member, []check{{web, identity.ActionUnitRead, false}})
}

func TestUnknownAndDeletedPrincipals(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	deleted := f.person(t, "deleted")
	unknown := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "nobody",
		DisplayName:    "",
		Admin:          false,
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}
	web := unitObject(t, "acme", "web/prod")

	f.grant(t, prn("deleted"), access.RoleSiteAdministrator, identity.ServerObject())

	// A second site administrator keeps the delete of the first allowed.
	f.person(t, "keeper")
	f.grant(t, prn("keeper"), access.RoleSiteAdministrator, identity.ServerObject())

	err := f.store.DeletePrincipal(
		t.Context(),
		"prn-deleted",
		storetest.ServerChange(time.Unix(0, 0), "p"),
	)
	if err != nil {
		t.Fatalf("delete principal: %v", err)
	}

	for _, p := range []identity.Principal{deleted, unknown} {
		assertChecks(t, f.authz, p, []check{
			{web, identity.ActionUnitRead, false},
			{identity.ServerObject(), identity.ActionServerBackup, false},
			{identity.CallerObject(), identity.ActionCallerRead, true},
		})
	}
}

func TestUnclassifiedActionIsDenied(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	site := f.person(t, "site")
	f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())

	assertChecks(t, f.authz, site, []check{{identity.ServerObject(), identity.Action("server:future"), false}})

	admin := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "admin",
		DisplayName:    "",
		Admin:          true,
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}
	assertChecks(t, f.authz, admin, []check{{identity.ServerObject(), identity.Action("server:future"), true}})
}

// unclassifiedActions holds the actions that no role holds. The policy
// check denies them to every principal that is not an administrator. Most
// of them wait for their feature to classify them. runner:join and
// runner:claim stay here on purpose: only a join token holds runner:join,
// and only a runner key or a job session holds runner:claim, never the
// role of a person. This is the one table:
// TestActionsWithoutRoutesAreUnclassified and
// TestEveryCoreActionIsClassifiedOrListed both read it.
func unclassifiedActions() []identity.Action {
	return []identity.Action{
		identity.ActionRunnerClaim,
		identity.ActionAgentUse,
		identity.ActionAgentStartRun,
		identity.ActionNamespaceManageAgent,
		identity.ActionServerAcceptAgentSecretAccess,
		identity.ActionCallerManageAgentOptIns,
		identity.ActionUnitObserve,
		identity.ActionRunnerJoin,
		identity.ActionNamespaceReadUnmanaged,
		identity.ActionNamespaceTriageUnmanaged,
		identity.ActionNamespaceManageSweeps,
		identity.ActionNamespaceStartSweep,
		identity.ActionServerLinkNamespaces,
		identity.ActionBlueprintSetContext,
		// The offer of the first administrator has a route and still no
		// family, on purpose: only a principal with Admin passes the
		// authorizer, and the route also needs the static bootstrap
		// principal. TestFirstAdministratorActions pins it.
		identity.ActionServerOfferFirstAdministrator,
	}
}

// TestActionsWithoutRoutesAreUnclassified checks that each action of the
// unclassified table stays unclassified: no role holds it, and the policy
// check denies it to a site administrator on the installation and on a
// namespace. The table holds the reason of each waiting action.
func TestActionsWithoutRoutesAreUnclassified(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	site := f.person(t, "site")
	f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())

	for _, a := range unclassifiedActions() {
		if fam, ok := access.FamilyOf(a); ok {
			t.Errorf("action %q has the family %v, want none until its routes land", a, fam)
		}

		assertChecks(t, f.authz, site, []check{
			{identity.ServerObject(), a, false},
			{identity.NamespaceObject("acme"), a, false},
		})
	}
}

// TestEveryCoreActionIsClassifiedOrListed checks that the catalog of the
// core is closed: each action of identity.Actions has a family, or sits on
// the unclassified table. An action on the table has no family, so no
// built-in role holds it.
func TestEveryCoreActionIsClassifiedOrListed(t *testing.T) {
	t.Parallel()

	listed := make(map[identity.Action]bool, len(unclassifiedActions()))
	for _, a := range unclassifiedActions() {
		if fam, ok := access.FamilyOf(a); ok {
			t.Errorf(
				"action %q is on the unclassified table and has the family %v, want none until its routes land",
				a,
				fam,
			)
		}

		listed[a] = true
	}

	for _, a := range identity.Actions() {
		if listed[a] {
			continue
		}

		if _, ok := access.FamilyOf(a); !ok {
			t.Errorf(
				"action %q has no family and is not on the unclassified table: classify it in the family table or list it in unclassifiedActions",
				a,
			)
		}
	}
}

// TestOperatorHoldsNoAdministrationOrData checks the operator refusals that
// the families exist for: an operator grant on the installation cannot make
// a principal, cannot grant, and cannot read the state of a unit.
func TestOperatorHoldsNoAdministrationOrData(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	op := f.person(t, "operator")
	f.person(t, "target")
	f.grant(t, prn("operator"), access.RoleInstallationOperator, identity.ServerObject())

	web := unitObject(t, "acme", "web/prod")
	server := identity.ServerObject()

	assertChecks(t, f.authz, op, []check{
		{server, identity.ActionServerBackup, true},
		{server, identity.ActionServerRestore, true},
		{server, identity.ActionServerMaintenance, true},
		{server, identity.ActionServerManagePrincipals, false},
		{server, identity.ActionServerReadPrincipals, false},
		{server, identity.ActionServerManageAccess, false},
		{server, identity.ActionServerCreateNamespace, false},
		{identity.NamespaceObject("acme"), identity.ActionNamespaceManageAccess, false},
		{web, identity.ActionUnitRead, false},
		{web, identity.ActionUnitReadSecrets, false},
	})

	_, err := f.svc.Grant(t.Context(), testEntry(), op, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.NamespaceObject("acme"), Role: access.RoleViewer, Subject: prn("target"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("operator grants viewer = %v, want ErrEscalation", err)
	}
}

// TestBreakFreezeIsDeniedOnANamespaceRole proves that the break-freeze action is
// an installation action: a role that holds it and is granted on a namespace
// does not let its holder break a freeze, on the namespace or on the
// installation.
func TestBreakFreezeIsDeniedOnANamespaceRole(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	r, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
		Name: "ns-breaker", Description: "",
		Actions: []identity.Action{identity.ActionNamespaceBreakFreeze},
	})
	if err != nil {
		t.Fatalf("CreateRole() = %v", err)
	}

	holder := f.person(t, "holder")
	f.grant(t, prn("holder"), r.ID, identity.NamespaceObject("acme"))

	assertChecks(t, f.authz, holder, []check{
		{identity.NamespaceObject("acme"), identity.ActionNamespaceBreakFreeze, false},
		{identity.ServerObject(), identity.ActionNamespaceBreakFreeze, false},
	})
}

// familiesOf returns the sorted families of the actions of r.
func familiesOf(r access.Role) []access.Family {
	var out []access.Family

	for _, a := range r.Actions {
		family, _ := access.FamilyOf(a)
		if !slices.Contains(out, family) {
			out = append(out, family)
		}
	}

	slices.Sort(out)

	return out
}

func TestBuiltInRoleFamilies(t *testing.T) {
	t.Parallel()

	cases := []struct {
		role string
		want []access.Family
	}{
		{access.RoleInstallationOperator, []access.Family{access.FamilyOperator}},
		{
			access.RoleAccountAdministrator,
			[]access.Family{access.FamilyAdministration, access.FamilyData, access.FamilyDelegation},
		},
		{
			access.RoleSiteAdministrator,
			[]access.Family{
				access.FamilyAdministration, access.FamilyData, access.FamilyDelegation, access.FamilyOperator,
			},
		},
		{access.RoleAdmin, []access.Family{access.FamilyData}},
		{access.RoleViewer, []access.Family{access.FamilyData}},
		{access.RoleTokenManager, []access.Family{access.FamilyDelegation}},
	}

	for _, tc := range cases {
		r, ok := access.BuiltInRole(tc.role)
		if !ok {
			t.Fatalf("no built-in role %q", tc.role)
		}

		if got := familiesOf(r); !slices.Equal(got, tc.want) {
			t.Errorf("families of %q = %v, want %v", tc.role, got, tc.want)
		}
	}

	checkSiteAdministratorActions(t)
	checkBreakFreezeHolders(t)
}

// checkBreakFreezeHolders checks the holders of the break-freeze action with
// fixed answers, so that the check does not follow the code that it checks:
// the installation operator does not hold it, and the freeze breaker and the
// site administrator do.
func checkBreakFreezeHolders(t *testing.T) {
	t.Helper()

	cases := []struct {
		role string
		want bool
	}{
		{role: access.RoleInstallationOperator, want: false},
		{role: access.RoleFreezeBreaker, want: true},
		{role: access.RoleSiteAdministrator, want: true},
	}

	for _, tc := range cases {
		r, ok := access.BuiltInRole(tc.role)
		if !ok {
			t.Fatalf("no built-in role %q", tc.role)
		}

		if got := r.Has(identity.ActionNamespaceBreakFreeze); got != tc.want {
			t.Errorf("%s has namespace:break-freeze = %v, want %v", tc.role, got, tc.want)
		}
	}
}

// checkSiteAdministratorActions checks that the site administrator holds each
// action of its families, except the actions that only the housekeeping roles
// hold.
func checkSiteAdministratorActions(t *testing.T) {
	t.Helper()

	// Only the housekeeping roles hold these actions. No other built-in role
	// gets them from its family, the site administrator included.
	housekeepingOnly := []identity.Action{
		identity.ActionServerSweepArtifacts,
		identity.ActionServerSweepBlobs,
		identity.ActionServerSweepCheckpoints,
		identity.ActionServerSweepSource,
		identity.ActionServerSweepRegistry,
		identity.ActionServerPruneNameLocks,
		identity.ActionServerExpireTemporaryAdministrators,
		identity.ActionServerExpireGrants,
		identity.ActionServerSweepAgentReveals,
		identity.ActionJobReconcile,
		identity.ActionJobCleanUp,
		identity.ActionNamespaceManageAgentRuns,
		identity.ActionNamespaceCleanUpItemKeys,
		identity.ActionProfilePurge,
	}

	// No built-in role holds these actions: an administrator gives them with a
	// custom role on purpose.
	customOnly := []identity.Action{
		identity.ActionNamespaceBreakGateError, identity.ActionInstallationBreakGateError,
	}

	// unit:redact is not in the list: the data family holds it, so the site
	// administrator holds it too, and the loop below fails when it does not.
	site, _ := access.BuiltInRole(access.RoleSiteAdministrator)
	families := []access.Family{
		access.FamilyOperator, access.FamilyAdministration, access.FamilyData, access.FamilyDelegation,
	}
	for _, f := range families {
		for _, a := range access.Actions(f) {
			if slices.Contains(housekeepingOnly, a) {
				if site.Has(a) {
					t.Errorf("site administrator holds the housekeeping action %s", a)
				}

				continue
			}

			if site.Has(a) == slices.Contains(customOnly, a) {
				t.Errorf("site administrator holds %s = %v, want the opposite", a, site.Has(a))
			}
		}
	}
}

// TestNoBuiltInRoleBreaksGatesInError proves that a person gets the break-glass
// of a gate in error only from a custom role.
func TestNoBuiltInRoleBreaksGatesInError(t *testing.T) {
	t.Parallel()

	roles := access.BuiltInRoles()
	if len(roles) == 0 {
		t.Fatal("no built-in roles")
	}

	for _, r := range roles {
		for _, a := range []identity.Action{
			identity.ActionNamespaceBreakGateError, identity.ActionInstallationBreakGateError,
		} {
			if r.Has(a) {
				t.Errorf("the built-in role %q holds %s", r.Name, a)
			}
		}
	}
}

// TestContextActionRoles proves which built-in roles hold the actions that set
// context. A viewer never writes. A writer sets the context of units, as it
// can already change the reserved output of a unit with a state write. Only
// the roles that administer a namespace set the context of the namespace,
// because its owners and on-call text are the default of every unit in it.
func TestContextActionRoles(t *testing.T) {
	t.Parallel()

	holders := map[identity.Action][]string{
		identity.ActionUnitSetContext: {
			access.RoleWriter, access.RoleMaintainer, access.RoleAdmin, access.RoleAccountAdministrator,
			access.RoleSiteAdministrator,
		},
		identity.ActionNamespaceSetContext: {
			access.RoleAdmin, access.RoleAccountAdministrator, access.RoleSiteAdministrator,
		},
	}

	for _, role := range access.BuiltInRoles() {
		for action, want := range holders {
			if got := role.Has(action); got != slices.Contains(want, role.ID) {
				t.Errorf("role %q holds %s = %v, want %v", role.ID, action, got, !got)
			}
		}
	}

	for action := range holders {
		if fam, ok := access.FamilyOf(action); !ok || fam != access.FamilyData {
			t.Errorf("family of %s = %v, %v; want the data family", action, fam, ok)
		}
	}
}

// TestRestoreAndPurgeGrants proves the grants of the ADR 47 actions: a
// maintainer may restore a deleted unit but not purge it, because a purge
// cannot be undone, and an admin may do both.
func TestRestoreAndPurgeGrants(t *testing.T) {
	t.Parallel()

	cases := []struct {
		role        string
		wantRestore bool
		wantPurge   bool
	}{
		{role: access.RoleViewer, wantRestore: false, wantPurge: false},
		{role: access.RoleWriter, wantRestore: false, wantPurge: false},
		{role: access.RoleMaintainer, wantRestore: true, wantPurge: false},
		{role: access.RoleAdmin, wantRestore: true, wantPurge: true},
	}

	for _, tc := range cases {
		r, ok := access.BuiltInRole(tc.role)
		if !ok {
			t.Fatalf("no built-in role %q", tc.role)
		}

		if got := r.Has(identity.ActionUnitRestore); got != tc.wantRestore {
			t.Errorf("%s has unit:restore = %v, want %v", tc.role, got, tc.wantRestore)
		}

		if got := r.Has(identity.ActionUnitPurge); got != tc.wantPurge {
			t.Errorf("%s has unit:purge = %v, want %v", tc.role, got, tc.wantPurge)
		}
	}
}

// TestUnitRedactRoles proves which built-in roles hold unit:redact. A
// redaction destroys content and cannot be undone, so only the role that
// administers the unit holds it.
func TestUnitRedactRoles(t *testing.T) {
	t.Parallel()

	cases := []struct {
		role string
		want bool
	}{
		{role: access.RoleViewer, want: false},
		{role: access.RolePlanner, want: false},
		{role: access.RoleWriter, want: false},
		{role: access.RoleMaintainer, want: false},
		{role: access.RoleAdmin, want: true},
	}

	for _, tc := range cases {
		r, ok := access.BuiltInRole(tc.role)
		if !ok {
			t.Fatalf("no built-in role %q", tc.role)
		}

		if got := r.Has(identity.ActionUnitRedact); got != tc.want {
			t.Errorf("%s has unit:redact = %v, want %v", tc.role, got, tc.want)
		}
	}
}

// TestRedactAuthorizationDenied sends a principal that may read the job log
// but may not redact it. The authorizer refuses unit:redact on the unit. The
// job service refuses the call again with its own check, so a new caller
// cannot skip the route check.
func TestRedactAuthorizationDenied(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	logReader := f.person(t, "logreader")
	role, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
		Name: "logreader", Description: "Reads job logs", Actions: []identity.Action{identity.ActionJobReadLogs},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	f.grant(t, prn("logreader"), role.ID, identity.NamespaceObject("acme"))

	for _, role := range []string{access.RoleViewer, access.RolePlanner, access.RoleWriter, access.RoleMaintainer} {
		holder := f.person(t, "holder-"+role)
		f.grant(t, prn("holder-"+role), role, identity.NamespaceObject("acme"))

		assertChecks(t, f.authz, holder, []check{
			{unitObject(t, "acme", "web/prod"), identity.ActionUnitRedact, false},
		})
	}

	assertChecks(t, f.authz, logReader, []check{
		{unitObject(t, "acme", "web/prod"), identity.ActionUnitRedact, false},
	})
}

// errLogOpened is what the log store of the redaction test answers to OpenLog.
// A call that reaches OpenLog passed every check of authorization.
var errLogOpened = errors.New("log store: opened")

// redactLogStore is a job.ArtifactStore that counts the reads and the writes
// of a redaction. Only OpenLog is used before the first write.
type redactLogStore struct {
	job.ArtifactStore

	opens  atomic.Int32
	writes atomic.Int32
}

func (s *redactLogStore) OpenLog(context.Context, namespace.Name, string) (io.ReadCloser, error) {
	s.opens.Add(1)

	return nil, errLogOpened
}

func (s *redactLogStore) ReplaceLog(context.Context, job.LogReplacement) (job.LogRef, error) {
	s.writes.Add(1)

	return job.LogRef{}, errLogOpened
}

// redactJobStore is a job.Store that holds one job.
type redactJobStore struct {
	job.Store

	j job.Job
}

func (s *redactJobStore) Get(context.Context, job.ID) (job.Job, error) { return s.j, nil }

// redactPorts fills the ports of the job service that RedactLog never calls.
type redactPorts struct {
	job.UnitResolver
	job.Planner
	job.Decider
	job.GateGuard
	job.FenceSource
}

// redactExecutor is the executor that the job service needs to start.
type redactExecutor struct{ job.Executor }

func (redactExecutor) Kind() job.ExecutorKind { return job.ExecutorRunner }

// redactJobOn returns a job on unit with a closed plan log version.
func redactJobOn(unit identity.Object) job.Job {
	closed := time.Unix(1_000, 0)
	log := job.LogRef{
		ID: "jlv-1", ItemKey: "itk-1", Version: 1, Chunks: 1, SHA256: "", Size: 20,
		CreatedAt: closed.Add(-time.Minute), ClosedAt: closed, ExpiresAt: time.Time{}, RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0, Replaces: "",
	}
	step := job.StepRecord{
		Name: "plan", Token: 1, ExitCode: 0, StartedAt: closed.Add(-time.Minute), FinishedAt: closed, Log: &log,
		Earlier:     nil,
		CleanupMode: "",
		RunAs:       nil,
	}

	return job.Job{
		ID:          job.ID(job.IDPrefix + "redact1"),
		NamespaceID: "",
		Spec: job.Spec{
			Unit: unit, Operation: job.OperationApply, Purpose: "", Executor: job.ExecutorRunner,
			Location: job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
			Steps:    nil, Pool: "", Profile: "", Edits: nil, Delivery: "", Defaulted: nil, LocationSource: "",
			RefProtected: false,
		},
		State: job.StateRunning,
		Wait:  job.WaitNone, WaitsFor: "",
		Reason: "",
		Phases: []job.Phase{{
			Kind: job.PhasePlan, Operation: "", Claims: 0, Executor: "", Steps: []job.StepRecord{step},
			StateVersion: "", Plan: nil, Gates: nil, Approvals: nil, StartedAt: time.Time{}, FinishedAt: time.Time{},
			ProxyLogs: nil, Refusals: nil, Waits: 0,
			HeldToken:  0,
			Decision:   nil,
			Earlier:    nil,
			ReportedAt: time.Time{},
		}},
		Current:          0,
		StartedBy:        "someone",
		Source:           job.SourceAPI,
		Agent:            "",
		AgentMode:        "",
		BreakGlass:       nil,
		Trigger:          nil,
		Delivery:         nil,
		Closed:           nil,
		Intent:           nil,
		Cleanup:          nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   "",
		RequestHash:      "",
		Version:          1,
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
		StateChangedAt:   time.Time{},
		StartedByID:      "",
		StartedWith:      "",
		Restored:         nil,
	}
}

// newRedactService returns the real job service over the real authorizer of f,
// one job on unit, and a log store that counts its calls.
func newRedactService(t *testing.T, f *fixture, unit identity.Object) *redactService {
	t.Helper()

	j := redactJobOn(unit)
	arts := &redactLogStore{ArtifactStore: nil, opens: atomic.Int32{}, writes: atomic.Int32{}}
	ports := redactPorts{UnitResolver: nil, Planner: nil, Decider: nil, GateGuard: nil, FenceSource: nil}
	executors := []job.Executor{redactExecutor{Executor: nil}}

	svc, err := job.NewService(job.ServiceConfig{
		Execution: nil, Reviews: nil,
		Store:         &redactJobStore{Store: nil, j: j},
		Units:         ports,
		Planner:       ports,
		Executors:     executors,
		Decider:       ports,
		Authorizer:    f.authz,
		FreshAccess:   access.WithRequestCache,
		DeletedLimits: nil,
		Gates:         ports,
		Fences:        ports,
		Denials:       redactDenials{},
		Freezes:       nil,
		SourceLimit:   job.NewSourceLimit(),
		RefProtected:  nil,
		ResolveCommit: nil, SourceFilter: nil,
		Switches:   nil,
		Now:        nil,
		NewID:      nil,
		Log:        slog.New(slog.DiscardHandler),
		Approvers:  nil,
		Groups:     nil,
		Principals: nil,
		Owners:     nil, GroupNames: nil,
		MaxPlanAge: 0,
		Artifacts:  arts,
		FreshGuard: freshstep.Guard{}, DispatchQueued: nil,
	})
	if err != nil {
		t.Fatalf("new job service: %v", err)
	}

	return &redactService{svc: svc, arts: arts, id: j.ID}
}

// redactDenials is the denial auditor of the redaction test: it accepts each
// entry and keeps none.
type redactDenials struct{}

// Append implements job.DenialAuditor.
func (redactDenials) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	return e, nil
}

// redactService is the real job service of the test with its log store.
type redactService struct {
	svc  job.Starter
	arts *redactLogStore
	id   job.ID
}

// TestUnitRedactAuthorizationEndToEnd gives real stored grants to a viewer, a
// writer, a principal whose custom role holds job:read-logs only, and an
// admin. The real authorizer answers the check of the route (unit:redact on the
// unit) and the check inside the real job service. Each denied principal gets a
// denial from both layers, and the service never reads or writes a log. The
// admin is allowed by both, so the test fails when the unit:redact line of the
// action families is removed: a deny-only check cannot show that.
func TestUnitRedactAuthorizationEndToEnd(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	unit := f.unit(t, unitObject(t, "acme", "web/prod"))

	role, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
		Name: "logreader", Description: "Reads job logs", Actions: []identity.Action{identity.ActionJobReadLogs},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	// A principal that holds job:read only passes the read check of the service,
	// so only the unit:redact check of the service can stop it.
	jobReader, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
		Name: "jobreader", Description: "Reads jobs", Actions: []identity.Action{identity.ActionJobRead},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	roles := map[string]string{
		"viewer": access.RoleViewer, "writer": access.RoleWriter, "logreader": role.ID, "jobreader": jobReader.ID,
		"boss": access.RoleAdmin,
	}

	for subject, roleID := range roles {
		f.person(t, subject)
		f.grant(t, prn(subject), roleID, identity.NamespaceObject("acme"))
	}

	rs := newRedactService(t, f, unit)
	svc, arts, id := rs.svc, rs.arts, rs.id
	req := job.RedactRequest{
		Version: "jlv-1", Substitutions: []job.Substitution{{Match: []byte("hunter2")}}, Reason: "a token in the log",
	}

	for _, subject := range []string{"viewer", "writer", "logreader", "jobreader", "boss"} {
		p := identity.Principal{
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: subject, DisplayName: "",
			Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: identity.KindPerson, Credential: "",
			JobID: "",
		}
		allowed := subject == "boss"

		routeErr := f.authz.Authorize(t.Context(), p, identity.ActionUnitRedact, unit)
		checkRedactLayer(t, subject+" at the route", routeErr, allowed, nil)

		before := arts.opens.Load()
		_, svcErr := svc.RedactLog(t.Context(), job.Actor{
			Principal: p, Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{},
		}, id, req)

		// A principal with no job:read gets the answer for an unknown job. The
		// built-in viewer and writer roles hold job:read, so they get the
		// refusal of unit:redact.
		var notFound error
		if subject == "logreader" {
			notFound = job.ErrNotFound
		}

		checkRedactLayer(t, subject+" in the service", svcErr, allowed, notFound)

		if got := arts.opens.Load() - before; (got == 1) != allowed || arts.writes.Load() != 0 {
			t.Errorf("%s: %d log reads and %d writes, want a read only when allowed", subject, got, arts.writes.Load())
		}
	}
}

// checkRedactLayer checks the answer of one layer. An allowed call passes the
// check: the route returns nil and the service reaches the log store, which
// answers errLogOpened. A denied call returns identity.ErrDenied, or notFound
// when that is set.
func checkRedactLayer(t *testing.T, name string, err error, allowed bool, notFound error) {
	t.Helper()

	switch {
	case allowed && (err == nil || errors.Is(err, errLogOpened)):
	case allowed:
		t.Errorf("%s = %v, want allowed", name, err)
	case notFound != nil && errors.Is(err, notFound):
	case notFound == nil && errors.Is(err, identity.ErrDenied):
	default:
		t.Errorf("%s = %v, want a denial", name, err)
	}
}

func TestEscalation(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	nsAdmin := f.person(t, "nsadmin")
	collAdmin := f.person(t, "colladmin")
	account := f.person(t, "account")
	f.person(t, "target")

	payments := identity.CollectionObject("acme", "payments")
	f.collection(payments)
	f.grant(t, prn("nsadmin"), access.RoleAdmin, identity.NamespaceObject("acme"))
	f.grant(t, prn("colladmin"), access.RoleAdmin, payments)
	f.grant(t, prn("account"), access.RoleAccountAdministrator, identity.ServerObject())

	cases := []struct {
		obj     identity.Object
		granter identity.Principal
		name    string
		role    string
		want    error
	}{
		{
			name: "namespace admin gives writer on a unit", granter: nsAdmin, role: access.RoleWriter,
			obj: unitObject(t, "acme", "web/prod"), want: nil,
		},
		{
			name: "namespace admin gives admin on its namespace", granter: nsAdmin, role: access.RoleAdmin,
			obj: identity.NamespaceObject("acme"), want: nil,
		},
		{
			name: "namespace admin gives viewer on another namespace", granter: nsAdmin, role: access.RoleViewer,
			obj: identity.NamespaceObject("beta"), want: access.ErrEscalation,
		},
		{
			name: "namespace admin gives viewer on the installation", granter: nsAdmin, role: access.RoleViewer,
			obj: identity.ServerObject(), want: access.ErrEscalation,
		},
		{
			name: "collection admin gives viewer on its namespace", granter: collAdmin, role: access.RoleViewer,
			obj: identity.NamespaceObject("acme"), want: access.ErrEscalation,
		},
		{
			name: "collection admin gives writer on its collection", granter: collAdmin, role: access.RoleWriter,
			obj: payments, want: nil,
		},
		{
			name: "a grant on a collection that does not exist is refused", granter: collAdmin, role: access.RoleWriter,
			obj: identity.CollectionObject("acme", "missing"), want: access.ErrNotFound,
		},
		{
			name: "account administrator gives operator", granter: account, role: access.RoleInstallationOperator,
			obj: identity.ServerObject(), want: access.ErrEscalation,
		},
		{
			name: "account administrator gives account administrator", granter: account,
			role: access.RoleAccountAdministrator, obj: identity.ServerObject(), want: nil,
		},
		{
			name: "an administration role on a namespace", granter: account, role: access.RoleAccountAdministrator,
			obj: identity.NamespaceObject("acme"), want: access.ErrInvalid,
		},
	}

	for _, tc := range cases {
		if tc.obj.IsUnit() {
			f.unit(t, tc.obj)
		}

		_, err := f.svc.Grant(t.Context(), testEntry(), tc.granter, access.GrantInput{
			ExpiresAt: nil,
			Object:    tc.obj, Role: tc.role, Subject: prn("target"),
		})

		switch {
		case tc.want == nil && err != nil:
			t.Errorf("%s = %v, want nil", tc.name, err)
		case tc.want != nil && !errors.Is(err, tc.want):
			t.Errorf("%s = %v, want %v", tc.name, err, tc.want)
		default:
		}
	}
}

func TestGrantChecksSubjectAndNamespace(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	admin := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "admin",
		DisplayName:    "",
		Admin:          true,
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}
	f.person(t, "target")

	cases := []struct {
		in   access.GrantInput
		want error
	}{
		{
			access.GrantInput{
				ExpiresAt: nil,
				Object:    identity.NamespaceObject("acme"),
				Role:      access.RoleViewer,
				Subject:   prn("ghost"),
			},
			principal.ErrNotFound,
		},
		{access.GrantInput{
			ExpiresAt: nil,
			Object:    identity.NamespaceObject("acme"), Role: access.RoleViewer,
			Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-ghost"},
		}, principal.ErrNotFound},
		{
			access.GrantInput{
				ExpiresAt: nil,
				Object:    identity.NamespaceObject("gamma"),
				Role:      access.RoleViewer,
				Subject:   prn("target"),
			},
			namespace.ErrNotFound,
		},
		{
			access.GrantInput{
				ExpiresAt: nil,
				Object:    identity.NamespaceObject("acme"),
				Role:      "rol-ghost",
				Subject:   prn("target"),
			},
			access.ErrNotFound,
		},
		{
			access.GrantInput{
				ExpiresAt: nil,
				Object:    identity.CallerObject(),
				Role:      access.RoleViewer,
				Subject:   prn("target"),
			},
			access.ErrInvalid,
		},
	}

	for _, tc := range cases {
		if _, err := f.svc.Grant(t.Context(), testEntry(), admin, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("grant %+v = %v, want %v", tc.in, err, tc.want)
		}
	}
}

// TestPlacementRuleDoesNotAuthorize checks that the right to create a unit
// is checked on the collection that the unit goes to. A placement rule that
// routes a unit to a collection where the caller has no grant is refused,
// although the caller can create units in another collection.
func TestPlacementRuleDoesNotAuthorize(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	dev := f.person(t, "dev")
	f.collection(identity.CollectionObject("acme", "sandbox"))
	f.grant(t, prn("dev"), access.RoleMaintainer, identity.CollectionObject("acme", "sandbox"))

	// A placement rule routes "payments-*" units to the collection payments.
	target := identity.CollectionObject("acme", "payments")
	f.collection(target)

	assertChecks(t, f.authz, dev, []check{
		{identity.CollectionObject("acme", "sandbox"), identity.ActionCollectionCreateUnit, true},
		{target, identity.ActionCollectionCreateUnit, false},
	})
}

func TestExplain(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.person(t, "alice")
	ops := f.group(t, "ops", "alice")
	web := unitObject(t, "acme", "web/prod")

	f.grant(t, prn("alice"), access.RoleViewer, identity.NamespaceObject("acme"))
	f.grant(t, ops, access.RoleWriter, web)
	f.grant(t, ops, access.RoleWriter, unitObject(t, "acme", "api/prod"))

	got, err := f.authz.Explain(t.Context(), p, web)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}

	writer, _ := access.BuiltInRole(access.RoleWriter)
	if !slices.Equal(got.Actions, writer.Actions) {
		t.Errorf("actions = %v, want %v", got.Actions, writer.Actions)
	}

	if len(got.Grants) != 2 {
		t.Errorf("grants = %+v, want the namespace grant and the unit grant", got.Grants)
	}
}

// TestGrantIDsFor proves that the answer names each grant that gives the
// action, through the principal and through a group, and no other grant that
// the principal holds on the object.
func TestGrantIDsFor(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.person(t, "alice")
	ops := f.group(t, "ops", "alice")
	acme := identity.NamespaceObject("acme")

	f.grant(t, prn("alice"), access.RoleViewer, acme)
	f.grant(t, ops, access.RoleAdmin, acme)
	f.grant(t, ops, access.RoleAdmin, identity.NamespaceObject("beta"))

	all, err := f.authz.Explain(t.Context(), p, acme)
	if err != nil || len(all.Grants) != 2 {
		t.Fatalf("explain = %+v, %v; want 2 grants", all.Grants, err)
	}

	want := map[string]string{}
	for _, g := range all.Grants {
		want[g.Role] = g.ID
	}

	admin := p
	admin.Admin = true

	both := []string{want[access.RoleViewer], want[access.RoleAdmin]}
	slices.Sort(both)

	for _, tc := range []struct {
		p      identity.Principal
		action identity.Action
		want   []string
	}{
		{p, identity.ActionNamespaceRead, both},
		{p, identity.ActionRegistryManage, []string{want[access.RoleAdmin]}},
		{p, identity.ActionServerBackup, nil},
		{admin, identity.ActionRegistryManage, nil},
	} {
		got, err := f.authz.GrantIDsFor(t.Context(), tc.p, tc.action, acme)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("grants of %s (admin %t) = %v, %v; want %v", tc.action, tc.p.Admin, got, err, tc.want)
		}
	}
}

// reversedStore returns the grants of the store in the reversed order.
type reversedStore struct{ access.Store }

func (s reversedStore) GrantsOn(
	ctx context.Context, subjects []access.Subject, objects []identity.Object,
) ([]access.Grant, error) {
	grants, err := s.Store.GrantsOn(ctx, subjects, objects)
	slices.Reverse(grants)

	return grants, err
}

// TestGrantIDsFor_Order proves that the IDs come in order for each order of the
// store, so that two entries with the same grants hold the same text.
func TestGrantIDsFor_Order(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.person(t, "alice")
	acme := identity.NamespaceObject("acme")

	f.grant(t, prn("alice"), access.RoleViewer, acme)
	f.grant(t, f.group(t, "ops", "alice"), access.RoleAdmin, acme)
	f.grant(t, f.group(t, "dev", "alice"), access.RoleViewer, acme)

	reversed := reversedStore{Store: f.store}

	other, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now: nil, Store: reversed, Callers: f.store, Collections: nil, Units: f.store, Principals: f.store,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	for name, authz := range map[string]*access.Authorizer{"the store": f.authz, "the reversed store": other} {
		got, err := authz.GrantIDsFor(t.Context(), p, identity.ActionNamespaceRead, acme)
		if err != nil || len(got) != 3 || !slices.IsSorted(got) {
			t.Errorf("grants of %s = %v, %v; want 3 in order", name, got, err)
		}
	}
}

// TestGrantIDsFor_NoGrantGives stores a role that names a self action and an
// action that no family holds, as a row from another source could, and grants
// it on the installation. Authorize gives the first and denies the second
// through no grant, so the answer names none.
func TestGrantIDsFor_NoGrantGives(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.person(t, "alice")
	at := time.Unix(0, 0)
	unknown := identity.Action("unit:unknown")

	r := access.Role{
		CreatedAt: at, UpdatedAt: at, ID: "rol-odd", Name: "odd", Description: "", BuiltIn: false,
		Actions: []identity.Action{identity.ActionCallerRead, unknown, identity.ActionServerBackup},
	}
	if err := f.store.CreateRole(t.Context(), r, storetest.ServerChange(at, "role:rol-odd")); err != nil {
		t.Fatalf("create role: %v", err)
	}

	f.grant(t, prn("alice"), r.ID, identity.ServerObject())

	for action, want := range map[identity.Action]int{
		identity.ActionCallerRead: 0, unknown: 0, identity.ActionServerBackup: 1,
	} {
		got, err := f.authz.GrantIDsFor(t.Context(), p, action, identity.ServerObject())
		if err != nil || len(got) != want {
			t.Errorf("grants of %s = %v, %v; want %d", action, got, err, want)
		}
	}
}

// TestExplainListsOnlyGrantsThatGive proves that an answer lists only the
// grants that give an action: not a grant whose custom role no longer
// exists, and not a grant below the installation whose role gives no data
// action. The store refuses to delete a role that a grant holds, and the
// Service refuses an operator role below the installation, so the test
// reads the role through a store that has lost it and stores the operator
// role directly, as a role change that races a grant could leave them.
func TestExplainListsOnlyGrantsThatGive(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	p := f.person(t, "alice")
	acme := identity.NamespaceObject("acme")

	gone, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "gone", Description: "", Actions: []identity.Action{identity.ActionUnitRead},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	at := time.Unix(0, 0)
	backup := access.Role{
		CreatedAt: at, UpdatedAt: at, ID: "rol-backup", Name: "backup", Description: "", BuiltIn: false,
		Actions: []identity.Action{identity.ActionServerBackup},
	}
	err = f.store.CreateRole(ctx, backup, storetest.ServerChange(at, "role:rol-backup"))
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	f.grant(t, prn("alice"), access.RoleViewer, acme)
	f.grant(t, prn("alice"), gone.ID, acme)
	f.grant(t, prn("alice"), backup.ID, acme)

	lost := &lostRoleStore{Store: f.store, role: gone.ID}

	authz, err := access.NewAuthorizer(
		access.AuthorizerConfig{
			Now:   nil,
			Store: lost, Callers: lost, Collections: nil, Units: lost, Principals: lost,
		},
	)
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	got, err := authz.Explain(ctx, p, acme)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}

	viewer, _ := access.BuiltInRole(access.RoleViewer)
	if !slices.Equal(got.Actions, viewer.Actions) {
		t.Errorf("actions = %v, want %v", got.Actions, viewer.Actions)
	}

	if len(got.Grants) != 1 || got.Grants[0].Role != access.RoleViewer {
		t.Errorf("grants = %+v, want the viewer grant only", got.Grants)
	}
}

// lostRoleStore reads the custom role with the ID role as deleted.
type lostRoleStore struct {
	*sqlite.Store

	role string
}

func (l *lostRoleStore) GetRoles(ctx context.Context, ids []string) ([]access.Role, error) {
	roles, err := l.Store.GetRoles(ctx, ids)

	return slices.DeleteFunc(roles, func(r access.Role) bool { return r.ID == l.role }), err
}

func TestListObjects(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.person(t, "alice")
	ops := f.group(t, "ops", "alice")
	web := unitObject(t, "acme", "web/prod")

	f.grant(t, prn("alice"), access.RoleViewer, identity.NamespaceObject("acme"))
	f.grant(t, ops, access.RoleWriter, web)
	f.collection(identity.CollectionObject("beta", "payments"))
	f.grant(t, ops, access.RoleViewer, identity.CollectionObject("beta", "payments"))

	scope, err := f.authz.ListObjects(t.Context(), p, identity.ActionUnitRead)
	if err != nil {
		t.Fatalf("list objects: %v", err)
	}

	if scope.CoversEveryObject() || len(scope.Namespaces) != 1 || len(scope.Collections) != 1 || len(scope.Units) != 1 {
		t.Fatalf("read scope = %+v, want one namespace, one collection and one unit", scope)
	}

	scope, err = f.authz.ListObjects(t.Context(), p, identity.ActionUnitWrite)
	if err != nil {
		t.Fatalf("list objects: %v", err)
	}

	if scope.CoversEveryObject() || len(scope.Namespaces) != 0 || len(scope.Units) != 1 ||
		scope.Units[0].String() != web.String() {
		t.Fatalf("write scope = %+v, want the unit only", scope)
	}
}

func TestCreateNamespaceGrantsTheCreator(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	account := f.person(t, "account")
	admin := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "admin",
		DisplayName:    "",
		Admin:          true,
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}

	ns := namespace.Namespace{
		ID:        namespace.NewID(),
		CreatedAt: time.Unix(0, 0), Name: "gamma", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}

	g, err := f.svc.CreateNamespace(
		t.Context(),
		testEntry(),
		account,
		ns,
		access.CreateOptions{DefaultPlacement: false},
	)
	if err != nil || g == nil {
		t.Fatalf("create namespace = %v, %v, want a grant", g, err)
	}

	if g.Role != access.RoleNamespaceAdmin || g.Subject != prn("account") || g.Object.String() != "gamma" {
		t.Fatalf("grant = %+v, want admin on gamma to the creator", g)
	}

	assertChecks(t, f.authz, account, []check{
		{identity.NamespaceObject("gamma"), identity.ActionNamespaceManageAccess, true},
		{identity.NamespaceObject("acme"), identity.ActionNamespaceRead, false},
	})

	ns.Name = "delta"
	ns.ID = namespace.NewID()

	g, err = f.svc.CreateNamespace(t.Context(), testEntry(), admin, ns, access.CreateOptions{DefaultPlacement: false})
	if err != nil || g != nil {
		t.Fatalf("bootstrap admin create namespace = %v, %v, want no grant", g, err)
	}
}

func TestCustomRoles(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	r, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "deployer", Description: "Runs updates",
		Actions: []identity.Action{identity.ActionUnitWrite, identity.ActionUnitRead, identity.ActionUnitWrite},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	if want := []identity.Action{identity.ActionUnitRead, identity.ActionUnitWrite}; !slices.Equal(r.Actions, want) {
		t.Fatalf("actions = %v, want %v", r.Actions, want)
	}

	invalid := []access.RoleInput{
		{Name: "Viewer", Description: "", Actions: []identity.Action{identity.ActionUnitRead}},
		{Name: "bad name", Description: "", Actions: []identity.Action{identity.ActionUnitRead}},
		{Name: "empty", Description: "", Actions: nil},
		{Name: "future", Description: "", Actions: []identity.Action{"unit:future"}},
		{Name: "self", Description: "", Actions: []identity.Action{identity.ActionCallerRead}},
	}

	for _, in := range invalid {
		if _, createErr := f.svc.CreateRole(ctx, testEntry(), admin(), in); !errors.Is(createErr, access.ErrInvalid) {
			t.Errorf("create role %+v = %v, want ErrInvalid", in, createErr)
		}
	}

	in := access.RoleInput{
		Name: "x", Description: "", Actions: []identity.Action{identity.ActionUnitRead},
	}
	_, err = f.svc.UpdateRole(ctx, testEntry(), admin(), access.RoleViewer, in)
	if !errors.Is(err, access.ErrBuiltIn) {
		t.Errorf("update built-in role = %v, want ErrBuiltIn", err)
	}

	if err := f.svc.DeleteRole(ctx, testEntry(), access.RoleViewer); !errors.Is(err, access.ErrBuiltIn) {
		t.Errorf("delete built-in role = %v, want ErrBuiltIn", err)
	}

	p := f.person(t, "deployer")
	web := unitObject(t, "acme", "web/prod")
	f.grant(t, prn("deployer"), r.ID, web)

	assertChecks(t, f.authz, p, []check{{web, identity.ActionUnitWrite, true}, {web, identity.ActionUnitManage, false}})
}

func TestRevokeChecksTheObject(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	admin := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "admin",
		DisplayName:    "",
		Admin:          true,
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}
	f.person(t, "target")

	g, err := f.svc.Grant(t.Context(), testEntry(), admin, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.NamespaceObject("acme"), Role: access.RoleViewer, Subject: prn("target"),
	})
	if err != nil {
		t.Fatalf("grant: %v", err)
	}

	_, err = f.svc.Revoke(t.Context(), testEntry(), admin, identity.NamespaceObject("beta"), g.ID)
	if !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("revoke through another namespace = %v, want ErrNotFound", err)
	}

	_, err = f.svc.Revoke(t.Context(), testEntry(), admin, identity.NamespaceObject("acme"), g.ID)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
}

func TestRevokeByID(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	f.person(t, "target")

	payments := identity.CollectionObject("acme", "payments")
	f.collection(payments)

	web := f.unit(t, unitObject(t, "acme", "web/prod"))

	const svcID = "prn-svc-byid"

	svcErr := f.store.CreatePrincipal(ctx, principal.Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), ID: svcID, Subject: "svc-byid",
		DisplayName: "", Kind: principal.KindService, Source: principal.SourceLocal, GroupCount: 0,
		DisabledAt: time.Time{}, Namespace: "", BreakGlass: false,
	}, storetest.ServerChange(time.Unix(0, 0), "principal:"+svcID))
	if svcErr != nil {
		t.Fatalf("create service principal: %v", svcErr)
	}

	for _, tc := range []struct {
		name   string
		object identity.Object
		role   string
	}{
		{name: "installation", object: identity.ServerObject(), role: access.RoleViewer},
		{name: "namespace", object: identity.NamespaceObject("acme"), role: access.RoleViewer},
		{name: "collection", object: payments, role: access.RoleViewer},
		{name: "unit", object: web, role: access.RoleViewer},
		{name: "principal", object: identity.PrincipalObject(svcID), role: access.RoleTokenManager},
	} {
		checkRevokeByID(t, f, tc.object, tc.role, tc.name)
	}

	if _, err := f.svc.RevokeByID(ctx, testEntry(), admin(), "grt-missing"); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("revoke unknown grant by ID = %v, want ErrNotFound", err)
	}

	nsadmin := f.person(t, "nsadmin")
	f.grant(t, prn("nsadmin"), access.RoleAdmin, identity.NamespaceObject("acme"))

	held, err := f.svc.Grant(ctx, testEntry(), admin(), access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.ServerObject(), Role: access.RoleViewer, Subject: prn("target"),
	})
	if err != nil {
		t.Fatalf("grant on the installation: %v", err)
	}

	if _, err := f.svc.RevokeByID(ctx, testEntry(), nsadmin, held.ID); !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("revoke beyond held actions = %v, want ErrEscalation", err)
	}
}

// checkRevokeByID grants role on obj to the target, revokes it by ID and
// checks that the grant is gone.
func checkRevokeByID(t *testing.T, f *fixture, obj identity.Object, role, name string) {
	t.Helper()

	ctx := t.Context()

	g, err := f.svc.Grant(ctx, testEntry(), admin(), access.GrantInput{
		ExpiresAt: nil,
		Object:    obj, Role: role, Subject: prn("target"),
	})
	if err != nil {
		t.Fatalf("grant on %s: %v", name, err)
	}

	revoked, err := f.svc.RevokeByID(ctx, testEntry(), admin(), g.ID)
	if err != nil {
		t.Fatalf("revoke %s grant by ID: %v", name, err)
	}

	if revoked.ID != g.ID || revoked.Object.String() != g.Object.String() {
		t.Fatalf("revoked = %+v, want %+v", revoked, g)
	}

	if _, err := f.store.GetGrant(ctx, g.ID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("grant after revoke = %v, want ErrNotFound", err)
	}
}

// testEntry is the entry of a caller, as the HTTP adapter builds it.
func testEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "server:manage-access", Object: "", Version: "", ValuePath: "", ValueCount: nil,
		Changes:  nil,
		SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: "", Outcome: "",
		RequestID: "", PrevHash: "", Hash: "", Sequence: 0,
		ObjectID:      "",
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// countingStore counts the reads that a decision makes.
type countingStore struct {
	*sqlite.Store

	subjects atomic.Int64
	roles    atomic.Int64
}

func (c *countingStore) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	c.subjects.Add(1)

	return c.Store.SubjectsOf(ctx, subject)
}

func (c *countingStore) GetRoles(ctx context.Context, ids []string) ([]access.Role, error) {
	c.roles.Add(1)

	return c.Store.GetRoles(ctx, ids)
}

// TestRequestCache proves that the decisions of one request read the
// subjects of the caller once and the custom roles once, and that a new
// request reads them again, so a change takes effect on the next request.
func TestRequestCache(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.person(t, "alice")
	ops := f.group(t, "ops", "alice")
	dev := f.group(t, "dev", "alice")

	ctx := t.Context()

	reader, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "reader", Description: "", Actions: []identity.Action{identity.ActionUnitRead},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	f.grant(t, ops, reader.ID, identity.NamespaceObject("acme"))
	f.grant(t, dev, reader.ID, identity.NamespaceObject("beta"))

	counted := &countingStore{Store: f.store, subjects: atomic.Int64{}, roles: atomic.Int64{}}

	authz, err := access.NewAuthorizer(
		access.AuthorizerConfig{
			Now:         nil,
			Store:       counted,
			Callers:     counted,
			Collections: nil,
			Units:       counted,
			Principals:  counted,
		},
	)
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	request := access.WithRequestCache(ctx)

	for _, obj := range []identity.Object{
		unitObject(t, "acme", "web/prod"), unitObject(t, "acme", "api/prod"), unitObject(t, "beta", "web/prod"),
	} {
		err = authz.Authorize(request, p, identity.ActionUnitRead, obj)
		if err != nil {
			t.Fatalf("authorize %q: %v", obj.String(), err)
		}
	}

	if got := counted.subjects.Load(); got != 1 {
		t.Errorf("subject reads in one request = %d, want 1", got)
	}

	if got := counted.roles.Load(); got != 1 {
		t.Errorf("role reads in one request = %d, want 1", got)
	}

	err = f.store.RemoveMember(ctx, ops.ID, "prn-alice", storetest.ServerChange(time.Unix(0, 0), "m"))
	if err != nil {
		t.Fatalf("remove member: %v", err)
	}

	next := access.WithRequestCache(ctx)

	err = authz.Authorize(next, p, identity.ActionUnitRead, unitObject(t, "acme", "web/prod"))
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("authorize after the removal = %v, want ErrDenied on the next request", err)
	}

	if got := counted.subjects.Load(); got != 2 {
		t.Errorf("subject reads after a new request = %d, want 2", got)
	}
}

// ciAcmeSubject is the subject of the principal prn-ci-acme that namespaceBot
// stores.
const ciAcmeSubject = principal.NamespaceSubjectPrefix + "prn-ci-acme"

// namespaceBot stores a service principal of ns with the ID id and the name
// name.
func (f *fixture) namespaceBot(tb testing.TB, id, name string, ns namespace.Name) {
	tb.Helper()

	at := time.Unix(0, 0)
	p := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: name,
		DisplayName: name, Kind: principal.KindService, Source: principal.SourceLocal,
		Namespace: ns, GroupCount: 0, BreakGlass: false,
	})

	fence, e := storetest.GrantWrite(tb, f.store, identity.NamespaceObject(ns), at, principal.Ref(id))
	if err := f.store.CreateNamespacePrincipal(tb.Context(), p, fence, e); err != nil {
		tb.Fatalf("create principal %q in %q: %v", name, ns, err)
	}
}

// installationService stores a service principal of the installation.
func (f *fixture) installationService(tb testing.TB, id, subject string) {
	tb.Helper()

	at := time.Unix(0, 0)
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: subject,
		DisplayName: subject, Kind: principal.KindService, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	if err := f.store.CreatePrincipal(tb.Context(), p, storetest.ServerChange(at, principal.Ref(id))); err != nil {
		tb.Fatalf("create principal %q: %v", subject, err)
	}
}

// tokenRole creates a custom role with only namespace:manage-principal-tokens.
func (f *fixture) tokenRole(tb testing.TB, name string) access.Role {
	tb.Helper()

	r, err := f.svc.CreateRole(tb.Context(), testEntry(), admin(), access.RoleInput{
		Name: name, Description: "",
		Actions: []identity.Action{identity.ActionNamespaceManagePrincipalTokens},
	})
	if err != nil {
		tb.Fatalf("create role %q: %v", name, err)
	}

	return r
}

// namespaceTokenFixture holds the callers and the principals of the
// namespace token test.
type namespaceTokenFixture struct {
	alice   identity.Principal
	bob     identity.Principal
	carol   identity.Principal
	acmeBot identity.Object
	betaBot identity.Object
	deploy  identity.Object
}

// seedNamespaceTokens stores two namespace bots, one installation service,
// and the grants of the test, and returns the callers.
func seedNamespaceTokens(t *testing.T, f *fixture) namespaceTokenFixture {
	t.Helper()

	alice := f.person(t, "alice")
	bob := f.person(t, "bob")
	carol := f.person(t, "carol")

	f.namespaceBot(t, "prn-bot-acme", "ci-acme", "acme")
	f.namespaceBot(t, "prn-bot-beta", "ci-beta", "beta")
	f.installationService(t, "prn-deploy", "ci-deploy")

	tokenRole := f.tokenRole(t, "ns-token")

	f.grant(t, prn("alice"), access.RoleAdmin, identity.NamespaceObject("acme"))
	f.grant(t, prn("bob"), access.RoleViewer, identity.NamespaceObject("acme"))
	f.grant(t, prn("carol"), tokenRole.ID, identity.ServerObject())

	return namespaceTokenFixture{
		alice: alice, bob: bob, carol: carol, acmeBot: identity.PrincipalObject("prn-bot-acme"),
		betaBot: identity.PrincipalObject("prn-bot-beta"), deploy: identity.PrincipalObject("prn-deploy"),
	}
}

// checkNamespaceTokenDecisions proves who holds principal:manage-tokens on
// each principal, and that a namespace grant gives no data action on it.
func checkNamespaceTokenDecisions(t *testing.T, f *fixture, fx *namespaceTokenFixture) {
	t.Helper()

	manage := identity.ActionPrincipalManageTokens

	assertChecks(t, f.authz, fx.alice, []check{
		{fx.acmeBot, manage, true},
		{fx.betaBot, manage, false},
		{fx.deploy, manage, false},
		{fx.acmeBot, identity.ActionNamespaceRead, false},
		{fx.acmeBot, identity.ActionUnitRead, false},
	})
	assertChecks(t, f.authz, fx.bob, []check{
		{fx.acmeBot, manage, false},
		{fx.betaBot, manage, false},
	})
	assertChecks(t, f.authz, fx.carol, []check{
		{fx.acmeBot, manage, false},
		{fx.betaBot, manage, false},
		{fx.deploy, manage, false},
	})
}

// checkNamespaceTokenExplain proves that Explain lists only the namespace
// grant that gives principal:manage-tokens.
func checkNamespaceTokenExplain(t *testing.T, f *fixture, fx *namespaceTokenFixture) {
	t.Helper()

	ctx := t.Context()
	manage := identity.ActionPrincipalManageTokens

	got, err := f.authz.Explain(ctx, fx.alice, fx.acmeBot)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}

	if len(got.Actions) != 1 || got.Actions[0] != manage {
		t.Fatalf("actions on acme bot = %v, want only %s", got.Actions, manage)
	}

	if len(got.Grants) != 1 || got.Grants[0].Object.String() != "acme" {
		t.Fatalf("grants on acme bot = %+v, want the namespace grant only", got.Grants)
	}

	none, explainErr := f.authz.Explain(ctx, fx.bob, fx.acmeBot)
	if explainErr != nil {
		t.Fatalf("explain: %v", explainErr)
	}

	if len(none.Actions) != 0 || len(none.Grants) != 0 {
		t.Fatalf("actions of bob on acme bot = %+v, want none", none)
	}
}

// TestNamespacePrincipalTokens proves the namespace token rule: a grant on
// the namespace with namespace:manage-principal-tokens gives
// principal:manage-tokens on a principal of that namespace only, never a
// data action on the principal, and never on another namespace or on the
// installation. A grant on the installation with the action gives it on no
// principal: on the installation, only principal:manage-tokens does.
func TestNamespacePrincipalTokens(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	fx := seedNamespaceTokens(t, f)

	checkNamespaceTokenDecisions(t, f, &fx)
	checkNamespaceTokenExplain(t, f, &fx)
	checkNamespaceTokenLists(t, f, &fx)
}

// checkNamespaceTokenLists proves that ListObjects names the principals of
// the namespaces where the caller holds the action.
func checkNamespaceTokenLists(t *testing.T, f *fixture, fx *namespaceTokenFixture) {
	t.Helper()

	ctx := t.Context()
	manage := identity.ActionPrincipalManageTokens

	scope, err := f.authz.ListObjects(ctx, fx.alice, manage)
	if err != nil {
		t.Fatalf("list objects: %v", err)
	}

	if scope.CoversEveryObject() || len(scope.Principals) != 1 || scope.Principals[0].String() != fx.acmeBot.String() {
		t.Fatalf("principals of alice = %+v, want only %q", scope, fx.acmeBot.String())
	}

	empty, listErr := f.authz.ListObjects(ctx, fx.bob, manage)
	if listErr != nil {
		t.Fatalf("list objects: %v", listErr)
	}

	if empty.CoversEveryObject() || len(empty.Principals) != 0 {
		t.Fatalf("principals of bob = %+v, want none", empty)
	}
}

// TestNamespaceTokenGrantRule proves who can give
// namespace:manage-principal-tokens: a holder of every data action on the
// namespace, or of server:manage-access on the installation. A holder of
// namespace:manage-access and the action, without the other data actions,
// cannot.
func TestNamespaceTokenGrantRule(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	f.person(t, "target")
	f.person(t, "target2")

	tokenRole := f.tokenRole(t, "ns-token-give")
	limited, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "ns-limited", Description: "",
		Actions: []identity.Action{identity.ActionNamespaceManageAccess, identity.ActionNamespaceManagePrincipalTokens},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	accessOnly, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "access-only", Description: "", Actions: []identity.Action{identity.ActionServerManageAccess},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	partial := f.person(t, "partial")
	full := f.person(t, "full")
	root := f.person(t, "root")

	f.grant(t, prn("partial"), limited.ID, identity.NamespaceObject("acme"))
	f.grant(t, prn("full"), access.RoleAdmin, identity.NamespaceObject("acme"))
	// The route of a grant on acme authorizes namespace:manage-access on
	// acme first, so root holds it with the token action.
	f.grant(t, prn("root"), limited.ID, identity.NamespaceObject("acme"))
	f.grant(t, prn("root"), accessOnly.ID, identity.ServerObject())

	acme := identity.NamespaceObject("acme")

	_, partialErr := f.svc.Grant(ctx, testEntry(), partial, access.GrantInput{
		ExpiresAt: nil,
		Object:    acme, Role: tokenRole.ID, Subject: prn("target"),
	})
	if !errors.Is(partialErr, access.ErrEscalation) {
		t.Fatalf("grant by a holder without every data action = %v, want ErrEscalation", partialErr)
	}

	_, fullErr := f.svc.Grant(ctx, testEntry(), full, access.GrantInput{
		ExpiresAt: nil,
		Object:    acme, Role: tokenRole.ID, Subject: prn("target"),
	})
	if fullErr != nil {
		t.Fatalf("grant by a holder of every data action: %v", fullErr)
	}

	_, rootErr := f.svc.Grant(ctx, testEntry(), root, access.GrantInput{
		ExpiresAt: nil,
		Object:    acme, Role: tokenRole.ID, Subject: prn("target2"),
	})
	if rootErr != nil {
		t.Fatalf("grant by a holder of server:manage-access: %v", rootErr)
	}

	_, installErr := f.svc.Grant(ctx, testEntry(), partial, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.ServerObject(), Role: tokenRole.ID, Subject: prn("target"),
	})
	if !errors.Is(installErr, access.ErrEscalation) {
		t.Fatalf("grant on the installation without server:manage-access = %v, want ErrEscalation", installErr)
	}
}

// TestListObjectsWithinAuthorize proves that each object that ListObjects
// lists for a grant passes Authorize, alone and behind SelfAllowed: a grant
// on a unit, on a namespace, through a group, and on the installation.
func TestListObjectsWithinAuthorize(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	webProd := f.unit(t, mustUnit(t, "acme", "web/prod"))
	betaUnit := f.unit(t, mustUnit(t, "beta", "api/prod"))

	una := f.person(t, "una")
	nora := f.person(t, "nora")
	gale := f.person(t, "gale")
	ida := f.person(t, "ida")

	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-una"}, access.RoleViewer, webProd)
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-nora"}, access.RoleViewer,
		identity.NamespaceObject("acme"))
	f.grant(t, f.group(t, "readers", "gale"), access.RoleWriter, identity.NamespaceObject("beta"))
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-ida"}, access.RoleViewer, identity.ServerObject())

	every := []identity.Object{
		identity.NamespaceObject("acme"), identity.NamespaceObject("beta"), webProd, betaUnit,
	}

	for _, p := range []identity.Principal{una, nora, gale, ida} {
		scope, err := f.authz.ListObjects(t.Context(), p, identity.ActionUnitRead)
		if err != nil || scope.IsEmpty() {
			t.Fatalf("%s lists unit:read = %+v, %v, want an object", p.Subject, scope, err)
		}
	}
	actions := []identity.Action{identity.ActionNamespaceRead, identity.ActionUnitRead, identity.ActionUnitWrite}

	for _, authz := range []identity.Authorizer{
		f.authz,
		identity.SelfAllowed{Next: f.authz, Actions: []identity.Action{identity.ActionTokenManageOwn}},
	} {
		for _, p := range []identity.Principal{una, nora, gale, ida} {
			for _, action := range actions {
				identitytest.CheckListWithinAuthorize(t.Context(), t, identitytest.ListCheck{
					Authorizer: authz, Principal: p, Action: action, Every: every,
				})
				identitytest.CheckExactScope(t.Context(), t, identitytest.ListCheck{
					Authorizer: authz, Principal: p, Action: action, Every: every,
				})
			}
		}
	}
}

// mustUnit returns the Pulumi unit name in ns.
func mustUnit(t *testing.T, ns namespace.Name, name string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("pulumi", ns, name)
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return obj
}

// TestBuiltInRolesHoldTheGateActions proves that each role that reads
// namespaces can read the gate configuration, so that a person whom a rule
// gates can read that rule, and that only the roles of the data family and
// above can change it.
func TestBuiltInRolesHoldTheGateActions(t *testing.T) {
	t.Parallel()

	read, manage := identity.ActionNamespaceReadGates, identity.ActionNamespaceManageGates

	tests := []struct {
		role       string
		wantRead   bool
		wantManage bool
	}{
		{access.RoleViewer, true, false},
		{access.RoleSecretViewer, true, false},
		{access.RolePlanner, true, false},
		{access.RoleAuditor, true, false},
		{access.RoleWriter, true, false},
		{access.RoleMaintainer, true, false},
		{access.RoleAdmin, true, true},
		{access.RoleAccountAdministrator, true, true},
		{access.RoleSiteAdministrator, true, true},
		{access.RoleTokenManager, false, false},
		{access.RoleInstallationOperator, false, false},
	}

	for _, tt := range tests {
		r, ok := access.BuiltInRole(tt.role)
		if !ok {
			t.Fatalf("no built-in role %q", tt.role)
		}

		if got := slices.Contains(r.Actions, read); got != tt.wantRead {
			t.Errorf("%s holds %s = %t, want %t", tt.role, read, got, tt.wantRead)
		}

		if got := slices.Contains(r.Actions, manage); got != tt.wantManage {
			t.Errorf("%s holds %s = %t, want %t", tt.role, manage, got, tt.wantManage)
		}
	}
}

// TestBuiltInRolesHoldTheNotificationAction proves that only the roles of the
// data family and above manage the notification sinks of a namespace, and that
// the action is in the data family.
func TestBuiltInRolesHoldTheNotificationAction(t *testing.T) {
	t.Parallel()

	manage := identity.ActionNamespaceManageNotifications

	if family, ok := access.FamilyOf(manage); !ok || family != access.FamilyData {
		t.Fatalf("family of %s = %q, %t, want the data family", manage, family, ok)
	}

	tests := []struct {
		role string
		want bool
	}{
		{access.RoleViewer, false},
		{access.RoleSecretViewer, false},
		{access.RolePlanner, false},
		{access.RoleAuditor, false},
		{access.RoleWriter, false},
		{access.RoleMaintainer, false},
		{access.RoleAdmin, true},
		{access.RoleAccountAdministrator, true},
		{access.RoleSiteAdministrator, true},
		{access.RoleTokenManager, false},
		{access.RoleInstallationOperator, false},
	}

	for _, tt := range tests {
		r, ok := access.BuiltInRole(tt.role)
		if !ok {
			t.Fatalf("no built-in role %q", tt.role)
		}

		if got := slices.Contains(r.Actions, manage); got != tt.want {
			t.Errorf("%s holds %s = %t, want %t", tt.role, manage, got, tt.want)
		}
	}
}

// TestBuiltInRolesHoldTheOutputSharingActions proves that each built-in role
// that holds unit:read also holds unit:read-outputs, so that no holder of a
// built-in role loses a read of outputs, and that of the namespace roles only
// the administrator manages the sharing rules and the setting.
func TestBuiltInRolesHoldTheOutputSharingActions(t *testing.T) {
	t.Parallel()

	read, manage := identity.ActionUnitReadOutputs, identity.ActionUnitManageSharing

	for _, action := range []identity.Action{read, manage} {
		if family, ok := access.FamilyOf(action); !ok || family != access.FamilyData {
			t.Fatalf("family of %s = %q, %t, want the data family", action, family, ok)
		}
	}

	tests := []struct {
		role       string
		wantRead   bool
		wantManage bool
	}{
		{access.RoleViewer, true, false},
		{access.RoleSecretViewer, true, false},
		{access.RolePlanner, true, false},
		{access.RoleAuditor, true, false},
		{access.RoleWriter, true, false},
		{access.RoleMaintainer, true, false},
		{access.RoleAdmin, true, true},
		{access.RoleAccountAdministrator, true, true},
		{access.RoleSiteAdministrator, true, true},
		{access.RoleTokenManager, false, false},
		{access.RoleInstallationOperator, false, false},
	}

	for _, tt := range tests {
		r, ok := access.BuiltInRole(tt.role)
		if !ok {
			t.Fatalf("no built-in role %q", tt.role)
		}

		if got := slices.Contains(r.Actions, read); got != tt.wantRead {
			t.Errorf("%s holds %s = %t, want %t", tt.role, read, got, tt.wantRead)
		}

		if got := slices.Contains(r.Actions, manage); got != tt.wantManage {
			t.Errorf("%s holds %s = %t, want %t", tt.role, manage, got, tt.wantManage)
		}
	}

	for _, r := range access.BuiltInRoles() {
		if r.Has(identity.ActionUnitRead) && !r.Has(read) {
			t.Errorf("%s holds %s and not %s", r.ID, identity.ActionUnitRead, read)
		}
	}
}

// TestCustomRoleWithUnitReadOnlyDoesNotReadOutputs proves that a custom role
// that holds unit:read and not unit:read-outputs is denied unit:read-outputs
// on a unit, a collection and a namespace, whereas it still reads the unit.
// No action implies another one.
func TestCustomRoleWithUnitReadOnlyDoesNotReadOutputs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	r, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "reader", Description: "Reads units only",
		Actions: []identity.Action{identity.ActionUnitRead},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	p := f.person(t, "reader")
	web := unitObject(t, "acme", "web/prod")
	payments := identity.CollectionObject("acme", "payments")
	f.units[web.String()] = "payments"

	f.grant(t, prn("reader"), r.ID, identity.NamespaceObject("acme"))
	f.grant(t, prn("reader"), r.ID, payments)
	f.grant(t, prn("reader"), r.ID, web)

	read := identity.ActionUnitRead
	outputs := identity.ActionUnitReadOutputs

	assertChecks(t, f.authz, p, []check{
		{web, read, true},
		{web, outputs, false},
		{payments, read, true},
		{payments, outputs, false},
		{identity.NamespaceObject("acme"), read, true},
		{identity.NamespaceObject("acme"), outputs, false},
	})
}

// TestOnlyOperatorAndSiteAdministratorHoldStoreCheck checks that the store
// check action, which writes to the blob store of the installation, belongs to
// the operator family alone: the installation operator and the site
// administrator hold it, and no other built-in role does, also with a grant on
// the installation.
func TestOnlyOperatorAndSiteAdministratorHoldStoreCheck(t *testing.T) {
	t.Parallel()

	roles := []struct {
		role string
		want bool
	}{
		{access.RoleInstallationOperator, true},
		{access.RoleSiteAdministrator, true},
		{access.RoleAccountAdministrator, false},
		{access.RoleAdmin, false},
		{access.RoleMaintainer, false},
		{access.RoleWriter, false},
		{access.RoleViewer, false},
		{access.RoleAuditor, false},
		{access.RoleSecretViewer, false},
		{access.RoleTokenManager, false},
	}

	for _, tc := range roles {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			holder := f.person(t, "holder")
			f.grant(t, prn("holder"), tc.role, identity.ServerObject())

			assertChecks(t, f.authz, holder, []check{
				{identity.ServerObject(), identity.ActionInstallationStoreCheck, tc.want},
			})
		})
	}

	t.Run("a principal with no grant", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		nobody := f.person(t, "nobody")

		assertChecks(t, f.authz, nobody, []check{
			{identity.ServerObject(), identity.ActionInstallationStoreCheck, false},
		})
	})
}

// TestOnlyOperatorAndSiteAdministratorHoldManageGates checks that the action
// that saves and deletes the gates of the installation belongs to the operator
// family alone: the installation operator and the site administrator hold it,
// and no other built-in role does. It also checks the hostile cases: a holder
// of the namespace action only, a holder of the installation read action
// only, a grant on a namespace object only, and a custom role with the action
// that is granted outside the installation.
func TestOnlyOperatorAndSiteAdministratorHoldManageGates(t *testing.T) {
	t.Parallel()

	manage := identity.ActionInstallationManageGates

	if fam, ok := access.FamilyOf(manage); !ok || fam != access.FamilyOperator {
		t.Fatalf("FamilyOf(%s) = %v, %t; want the operator family", manage, fam, ok)
	}

	roles := []struct {
		role string
		want bool
	}{
		{access.RoleInstallationOperator, true},
		{access.RoleSiteAdministrator, true},
		{access.RoleAccountAdministrator, false},
		{access.RoleAdmin, false},
		{access.RoleMaintainer, false},
		{access.RoleWriter, false},
		{access.RoleViewer, false},
		{access.RoleAuditor, false},
		{access.RoleSecretViewer, false},
		{access.RoleTokenManager, false},
	}

	for _, tc := range roles {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			holder := f.person(t, "holder")
			f.grant(t, prn("holder"), tc.role, identity.ServerObject())

			assertChecks(t, f.authz, holder, []check{{identity.ServerObject(), manage, tc.want}})
		})
	}

	hostile := []struct {
		name string
		role string
		obj  identity.Object
	}{
		{"viewer on the installation", access.RoleViewer, identity.ServerObject()},
		{"namespace administrator on its namespace", access.RoleAdmin, identity.NamespaceObject("acme")},
		{"installation operator on a namespace", access.RoleInstallationOperator, identity.NamespaceObject("acme")},
	}

	for _, tc := range hostile {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			holder := f.person(t, "holder")
			f.grant(t, prn("holder"), tc.role, tc.obj)

			assertChecks(t, f.authz, holder, []check{{identity.ServerObject(), manage, false}})
		})
	}

	t.Run("a custom role that holds only the namespace action", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)

		r, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
			Name: "ns-gates", Description: "",
			Actions: []identity.Action{identity.ActionNamespaceManageGates, identity.ActionInstallationReadGates},
		})
		if err != nil {
			t.Fatalf("CreateRole() = %v", err)
		}

		holder := f.person(t, "holder")
		f.grant(t, prn("holder"), r.ID, identity.ServerObject())

		assertChecks(t, f.authz, holder, []check{{identity.ServerObject(), manage, false}})
	})

	t.Run("a custom role with the action, granted on a namespace", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)

		r, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
			Name: "inst-gates", Description: "", Actions: []identity.Action{manage},
		})
		if err != nil {
			t.Fatalf("CreateRole() = %v", err)
		}

		holder := f.person(t, "holder")
		f.grant(t, prn("holder"), r.ID, identity.NamespaceObject("acme"))

		assertChecks(t, f.authz, holder, []check{
			{identity.ServerObject(), manage, false},
			{identity.NamespaceObject("acme"), manage, false},
		})
	})
}

// TestFirstAdministratorActions pins the three actions of the first
// administrator: the offer has no family, so the authorizer allows it to
// Admin only; the read is in the operator family; the redeem is in the self
// family, so each signed-in principal reaches the handler.
func TestFirstAdministratorActions(t *testing.T) {
	t.Parallel()

	if fam, ok := access.FamilyOf(identity.ActionServerOfferFirstAdministrator); ok {
		t.Errorf("offer action has the family %q, want none so that only Admin passes", fam)
	}

	families := []struct {
		action identity.Action
		want   access.Family
	}{
		{action: identity.ActionServerReadFirstAdministrator, want: access.FamilyOperator},
		{action: identity.ActionCallerRedeemFirstAdministrator, want: access.FamilySelf},
	}

	for _, tc := range families {
		got, ok := access.FamilyOf(tc.action)
		if !ok || got != tc.want {
			t.Errorf("FamilyOf(%q) = %q, %t, want %q", tc.action, got, ok, tc.want)
		}
	}

	if access.IsSensitive(identity.ActionServerReadFirstAdministrator) {
		t.Errorf("IsSensitive(%q) = true, want false: a read cannot raise a privilege",
			identity.ActionServerReadFirstAdministrator)
	}

	f := newFixture(t)
	site := f.person(t, "site")
	operator := f.person(t, "operator")
	plain := f.person(t, "plain")

	f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())
	f.grant(t, prn("operator"), access.RoleInstallationOperator, identity.ServerObject())

	server := identity.ServerObject()

	// Each of the three roles of a person, and the administrator flag.
	assertChecks(t, f.authz, admin(), []check{
		{server, identity.ActionServerOfferFirstAdministrator, true},
		{server, identity.ActionServerReadFirstAdministrator, true},
		{server, identity.ActionCallerRedeemFirstAdministrator, true},
	})

	for _, person := range []identity.Principal{site, operator, plain} {
		assertChecks(t, f.authz, person, []check{
			{server, identity.ActionServerOfferFirstAdministrator, false},
			{server, identity.ActionCallerRedeemFirstAdministrator, true},
		})
	}

	assertChecks(t, f.authz, operator, []check{{server, identity.ActionServerReadFirstAdministrator, true}})
	assertChecks(t, f.authz, plain, []check{{server, identity.ActionServerReadFirstAdministrator, false}})
}

func TestRegistryManageGrant(t *testing.T) {
	t.Parallel()

	// The string pins the wire value of the action, not only the Go
	// constant: a rename of identity.ActionRegistryManage must fail here.
	const action identity.Action = "registry:manage"
	if !slices.Contains(identity.Actions(), action) {
		t.Fatal("missing registry management action")
	}
	if family, ok := access.FamilyOf(action); !ok || family != access.FamilyData {
		t.Fatalf("registry management family = %v, known = %v", family, ok)
	}
}
