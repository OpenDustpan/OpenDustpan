package accesstest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// reachStore is what the reach cases need: the grants and roles, the
// subjects of each caller, the principals, the units, and the namespaces
// whose fences the writes check. Both SQL stores are one.
type reachStore interface {
	access.Store
	access.Callers
	access.Units
	access.PrincipalNamespaces
	access.ServicePrincipals
	namespace.Store
	principal.Store
}

// reachCases are the cases of access.ReachOf and of
// access.ServicePrincipals. A store that does not keep principals skips
// them.
func reachCases() []struct {
	test func(t *testing.T, s access.Store)
	name string
} {
	return []struct {
		test func(t *testing.T, s access.Store)
		name string
	}{
		{name: "service principals list every service", test: testListServicePrincipals},
		{name: "reach follows direct, group and act-as grants", test: testReach},
		{name: "reach follows act-as edges past the first hop", test: testReachChain},
		{name: "a namespace token grant reaches the principals of the namespace", test: testReachNamespaceTokens},
		{name: "grants answer on the objects they hold", test: testReachHierarchy},
		{name: "a grant on a deleted unit gives nothing", test: testReachDeletedUnit},
		{name: "a grant on a collection with another stable ID gives nothing", test: testReachStaleCollection},
		{name: "a disabled principal is no act-as target", test: testReachDisabled},
		{name: "a target reach counts a disabled principal in a chain", test: testTargetReachDisabledChain},
		{name: "a data role behind a disabled principal protects the group", test: testTargetReachDisabledDataRole},
		{name: "a target reach counts a disabled principal of a namespace", test: testTargetReachDisabledBot},
		{name: "reach of each operator action", test: testReachOperators},
		{name: "reach covers holds each action on each object", test: testReachCovers},
		{name: "reach stops on a cycle", test: testReachCycle},
		{name: "the protected check of a group", test: testGroupProtected},
		{
			name: "an action that no family classifies fails the protected check closed",
			test: testGroupProtectedUnknownAction,
		},
		{name: "a reach config without a required port fails closed", test: testReachConfigPorts},
		{
			name: "installation reach denies a grant on the installation inside a namespace when the setting is false",
			test: testInstallationReachOff,
		},
		{
			name: "installation reach allows a grant on the installation inside a namespace when the setting is true",
			test: testInstallationReachOn,
		},
		{
			name: "installation reach keeps the operator actions of a grant on the installation when the setting is false",
			test: testInstallationReachOperators,
		},
		{
			name: "installation reach keeps a grant on a namespace inside it when the setting is false",
			test: testInstallationReachNamespaceGrant,
		},
	}
}

// reachStores returns s as a reachStore, or skips t.
//
//nolint:ireturn // The suite tests the port: a store has no other shared type.
func reachStores(t *testing.T, s access.Store) reachStore {
	t.Helper()

	rs, ok := s.(reachStore)
	if !ok {
		t.Skip("the store keeps no principals")
	}

	return rs
}

// reachConfig reads the reach dependencies from s.
func reachConfig(s reachStore) access.ReachConfig {
	return access.ReachConfig{
		Grants: s, Roles: s, Callers: s, Principals: s,
		Collections: testCollections(), Units: s, Settings: access.FixedSettings(true),
		Now: nil,
	}
}

// reachCollections maps the wire form of a unit to its collection. Each
// named collection has the stable ID col-<name>.
type reachCollections map[string]string

// testCollections returns the collections of the reach cases: the Pulumi
// stack web/prod is in the collection payments of the namespace acme, and
// no other unit is in a collection.
func testCollections() reachCollections {
	return reachCollections{"pulumi:acme/web/prod": "payments"}
}

func (m reachCollections) CollectionOf(_ context.Context, unit identity.Object) (string, bool, error) {
	name, ok := m[unit.String()]

	return name, ok, nil
}

func (m reachCollections) CollectionID(_ context.Context, col identity.Object) (string, bool, error) {
	for _, name := range m {
		if name == col.CollectionName() {
			return "col-" + name, true, nil
		}
	}

	return "", false, nil
}

// mustCreatePerson stores a person with the ID id and the subject.
func mustCreatePerson(t *testing.T, s reachStore, id, subject string) {
	t.Helper()

	p := principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), ID: id, Subject: subject, DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		DisabledAt: time.Time{}, BreakGlass: false,
	}
	if err := s.CreatePrincipal(t.Context(), p, entry()); err != nil {
		t.Fatalf("create principal %q: %v", subject, err)
	}
}

// mustCreateService stores a service principal of the installation.
func mustCreateService(t *testing.T, s reachStore, id, subject string) {
	t.Helper()

	p := principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), ID: id, Subject: subject, DisplayName: "",
		Kind: principal.KindService, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		DisabledAt: time.Time{}, BreakGlass: false,
	}
	if err := s.CreatePrincipal(t.Context(), p, entry()); err != nil {
		t.Fatalf("create principal %q: %v", subject, err)
	}
}

// mustCreateBot stores a service principal of the namespace ns.
func mustCreateBot(t *testing.T, s reachStore, id, subject string, ns namespace.Name) {
	t.Helper()

	p := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), ID: id, Subject: subject, DisplayName: "",
		Kind: principal.KindService, Source: principal.SourceLocal, Namespace: ns, GroupCount: 0,
		DisabledAt: time.Time{}, BreakGlass: false,
	})

	fence := fenceOf(t, s, ns)
	if err := s.CreateNamespacePrincipal(t.Context(), p, fence, scoped(entry(), ns)); err != nil {
		t.Fatalf("create principal %q in %q: %v", subject, ns, err)
	}
}

// mustCreateMemberGroup stores the group id with the principal principalID
// as its only member.
func mustCreateMemberGroup(t *testing.T, s reachStore, id, name, principalID string) access.Subject {
	t.Helper()

	ctx := t.Context()

	g := principal.Group{
		CreatedAt: at(0), UpdatedAt: at(0), ID: id, Name: name, Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := s.CreateGroup(ctx, g, entry()); err != nil {
		t.Fatalf("create group %q: %v", name, err)
	}

	m := principal.Membership{
		AddedAt: at(1), SuspendedAt: time.Time{}, GroupID: id, PrincipalID: principalID,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
		Pinned: false,
	}
	allowCheck := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })
	if err := s.AddMember(ctx, m, entry(), allowCheck, nil); err != nil {
		t.Fatalf("add member to %q: %v", name, err)
	}

	return access.Subject{Kind: access.SubjectGroup, ID: id}
}

// reachOf returns the reach of the principal id.
func reachOf(t *testing.T, s reachStore, id string) access.Reach {
	t.Helper()

	r, err := access.ReachOf(t.Context(), reachConfig(s), id)
	if err != nil {
		t.Fatalf("reach of %q: %v", id, err)
	}

	return r
}

// reachHas reports whether the reach r holds action on obj, and fails t on
// a resolver error.
func reachHas(t *testing.T, r access.Reach, action identity.Action, obj identity.Object) bool {
	t.Helper()

	got, err := r.Has(t.Context(), action, obj)
	if err != nil {
		t.Fatalf("reach holds %s on %q: %v", action, obj.String(), err)
	}

	return got
}

// targetReachOf returns the target reach of the principal id.
func targetReachOf(t *testing.T, s reachStore, id string) access.Reach {
	t.Helper()

	r, err := access.TargetReachOf(t.Context(), reachConfig(s), id)
	if err != nil {
		t.Fatalf("target reach of %q: %v", id, err)
	}

	return r
}

// targetGives reports whether the target reach r gives action on obj, and
// fails t on a resolver error.
func targetGives(t *testing.T, r access.Reach, action identity.Action, obj identity.Object) bool {
	t.Helper()

	got, err := r.Gives(t.Context(), action, obj)
	if err != nil {
		t.Fatalf("target reach gives %s on %q: %v", action, obj.String(), err)
	}

	return got
}

// reachCovers reports whether the reach a covers the reach b, and fails t
// on a resolver error.
func reachCovers(t *testing.T, a, b access.Reach) bool {
	t.Helper()

	got, err := a.Covers(t.Context(), b)
	if err != nil {
		t.Fatalf("covers: %v", err)
	}

	return got
}

func testListServicePrincipals(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	ctx := t.Context()

	seeded, err := rs.ListServicePrincipals(ctx)
	if err != nil {
		t.Fatalf("list the seeded service principals: %v", err)
	}

	if len(seeded) == 0 {
		t.Fatal("the install has no service principals")
	}

	mustCreatePerson(t, rs, "prn-alice", "alice")
	mustCreateService(t, rs, "prn-deploy", "ci-deploy")
	mustCreateService(t, rs, "prn-other", "ci-other")
	mustCreateBot(t, rs, "prn-bot", "ci-acme", "acme")
	mustCreateService(t, rs, "prn-gone", "ci-gone")

	err = rs.DeletePrincipal(ctx, "prn-gone", entry())
	if err != nil {
		t.Fatalf("delete principal: %v", err)
	}

	got, err := rs.ListServicePrincipals(ctx)
	if err != nil {
		t.Fatalf("list service principals: %v", err)
	}

	slices.Sort(got)

	want := append(slices.Clone(seeded), "prn-bot", "prn-deploy", "prn-other")
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Fatalf("service principals = %v, want %v", got, want)
	}

	cases := []struct {
		id   string
		want bool
	}{
		{id: "prn-deploy", want: true},
		{id: "prn-other", want: true},
		{id: "prn-bot", want: true},
		{id: "prn-alice", want: false},
		{id: "prn-gone", want: false},
		{id: "prn-missing", want: false},
	}

	for _, tc := range cases {
		if listed := slices.Contains(got, tc.id); listed != tc.want {
			t.Errorf("service principals list %q = %t, want %t", tc.id, listed, tc.want)
		}
	}
}

// testReach follows the grants of one principal through its groups and its
// act-as edges: an account administrator holds principal:manage-tokens on
// the installation, so its reach includes the operator grant of a service
// principal, and a member reaches through a group grant of
// principal:manage-tokens.
func testReach(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	server := identity.ServerObject()
	acme := identity.NamespaceObject("acme")

	mustCreatePerson(t, rs, "prn-account", "account")
	mustCreateService(t, rs, "prn-deploy", "ci-deploy")
	mustCreatePerson(t, rs, "prn-member", "member")
	mustCreatePerson(t, rs, "prn-outsider", "outsider")
	mustCreateService(t, rs, "prn-direct", "ci-direct")
	mustCreatePerson(t, rs, "prn-planner", "planner")
	mustCreateBot(t, rs, "prn-bot", "ci-acme", "acme")

	ops := mustCreateMemberGroup(t, rs, "grp-ops", "ops", "prn-member")

	mustCreateGrant(t, rs, newGrant(
		"grt-account", principalSubject("prn-account"), access.RoleAccountAdministrator, server,
	))
	mustCreateGrant(t, rs, newGrant(
		"grt-operator", principalSubject("prn-deploy"), access.RoleInstallationOperator, server,
	))
	mustCreateGrant(t, rs, newGrant("grt-group", ops, access.RoleTokenManager, identity.PrincipalObject("prn-direct")))
	mustCreateGrant(t, rs, newGrant("grt-direct", principalSubject("prn-direct"), access.RoleViewer, acme))
	mustCreateGrant(t, rs, newGrant("grt-bot", principalSubject("prn-planner"), access.RoleAdmin, acme))

	cases := []struct {
		action identity.Action
		obj    identity.Object
		id     string
		name   string
		want   bool
	}{
		{
			name: "an account administrator does not reach an operator action through its act-as edge",
			id:   "prn-account", action: identity.ActionServerBackup, obj: server, want: false,
		},
		{
			name: "an account administrator keeps its administration actions",
			id:   "prn-account", action: identity.ActionServerManageAccess, obj: server, want: true,
		},
		{
			name: "a member reaches through a group grant of principal:manage-tokens",
			id:   "prn-member", action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
		{
			name: "a member holds principal:manage-tokens on the service principal",
			id:   "prn-member", action: identity.ActionPrincipalManageTokens,
			obj: identity.PrincipalObject("prn-direct"), want: true,
		},
		{
			name: "an outsider misses the grant of the group",
			id:   "prn-outsider", action: identity.ActionNamespaceRead, obj: acme, want: false,
		},
		{
			name: "a namespace grant does not reach another namespace",
			id:   "prn-direct", action: identity.ActionNamespaceRead,
			obj: identity.NamespaceObject("beta"), want: false,
		},
		{
			name: "a namespace admin does not reach an operator action",
			id:   "prn-planner", action: identity.ActionServerBackup, obj: server, want: false,
		},
		{
			name: "an unknown principal has an empty reach",
			id:   "prn-missing", action: identity.ActionUnitRead, obj: acme, want: false,
		},
	}

	for i := range cases {
		tc := &cases[i]

		if got := reachHas(t, reachOf(t, rs, tc.id), tc.action, tc.obj); got != tc.want {
			t.Errorf("%s: reach of %q holds %s on %q = %t, want %t",
				tc.name, tc.id, tc.action, tc.obj.String(), got, tc.want)
		}
	}
}

// testReachChain follows act-as edges past the first hop: alice manages
// the tokens of the middle service principal, which manages the tokens of
// the last one, which holds a grant on the namespace.
func testReachChain(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	acme := identity.NamespaceObject("acme")

	mustCreatePerson(t, rs, "prn-alice", "alice")
	mustCreatePerson(t, rs, "prn-outsider", "outsider")
	mustCreateService(t, rs, "prn-middle", "ci-middle")
	mustCreateService(t, rs, "prn-last", "ci-last")

	mustCreateGrant(t, rs, newGrant(
		"grt-first", principalSubject("prn-alice"), access.RoleTokenManager,
		identity.PrincipalObject("prn-middle"),
	))
	mustCreateGrant(t, rs, newGrant(
		"grt-second", principalSubject("prn-middle"), access.RoleTokenManager,
		identity.PrincipalObject("prn-last"),
	))
	mustCreateGrant(t, rs, newGrant("grt-viewer", principalSubject("prn-last"), access.RoleViewer, acme))

	cases := []struct {
		id     string
		action identity.Action
		obj    identity.Object
		name   string
		want   bool
	}{
		{
			name: "a principal reaches past the first hop", id: "prn-alice",
			action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
		{
			name: "the middle of the chain reaches the end", id: "prn-middle",
			action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
		{
			name: "the end reaches its own grant", id: "prn-last",
			action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
		{
			name: "an outsider misses the chain", id: "prn-outsider",
			action: identity.ActionNamespaceRead, obj: acme, want: false,
		},
	}

	for i := range cases {
		tc := &cases[i]

		if got := reachHas(t, reachOf(t, rs, tc.id), tc.action, tc.obj); got != tc.want {
			t.Errorf("%s: reach of %q holds %s on %q = %t, want %t",
				tc.name, tc.id, tc.action, tc.obj.String(), got, tc.want)
		}
	}
}

// testReachNamespaceTokens follows a namespace act-as edge: a grant of a
// role with namespace:manage-principal-tokens on a namespace reaches the
// service principals of that namespace and their actions.
func testReachNamespaceTokens(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	acme := identity.NamespaceObject("acme")
	bot := identity.PrincipalObject("prn-bot")

	mustCreateRole(t, s, newRole(
		"rol-ns-tokens", "namespace token manager", identity.ActionNamespaceManagePrincipalTokens,
	))
	mustCreatePerson(t, rs, "prn-manager", "manager")
	mustCreatePerson(t, rs, "prn-outsider", "outsider")
	mustCreateBot(t, rs, "prn-bot", "ci-acme", "acme")

	mustCreateGrant(t, rs, newGrant("grt-manager", principalSubject("prn-manager"), "rol-ns-tokens", acme))
	mustCreateGrant(t, rs, newGrant("grt-bot", principalSubject("prn-bot"), access.RoleViewer, acme))

	cases := []struct {
		id     string
		action identity.Action
		obj    identity.Object
		name   string
		want   bool
	}{
		{
			name: "a token grant on a namespace reaches the principals of the namespace",
			id:   "prn-manager", action: identity.ActionPrincipalManageTokens, obj: bot, want: true,
		},
		{
			name: "a token grant on a namespace reaches through the principals",
			id:   "prn-manager", action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
		{
			name: "a token grant on a namespace gives only what the principals hold",
			id:   "prn-manager", action: identity.ActionUnitWrite, obj: acme, want: false,
		},
		{
			name: "an outsider misses the principals of the namespace",
			id:   "prn-outsider", action: identity.ActionPrincipalManageTokens, obj: bot, want: false,
		},
		{
			name: "an outsider misses the grants of the principals",
			id:   "prn-outsider", action: identity.ActionNamespaceRead, obj: acme, want: false,
		},
	}

	for i := range cases {
		tc := &cases[i]

		if got := reachHas(t, reachOf(t, rs, tc.id), tc.action, tc.obj); got != tc.want {
			t.Errorf("%s: reach of %q holds %s on %q = %t, want %t",
				tc.name, tc.id, tc.action, tc.obj.String(), got, tc.want)
		}
	}
}

// testReachHierarchy checks the chain of a grant: a grant on the
// installation answers on a namespace, a collection and a unit inside it,
// a grant on a namespace answers on a collection and a unit inside it, and
// a grant on a collection answers on a unit inside it and on nothing else.
func testReachHierarchy(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	acme := identity.NamespaceObject("acme")
	beta := identity.NamespaceObject("beta")
	payments := identity.CollectionObject("acme", "payments").WithCollectionID("col-payments")

	mustCreatePerson(t, rs, "prn-site", "site")
	mustCreatePerson(t, rs, "prn-ns", "ns")
	mustCreatePerson(t, rs, "prn-coll", "coll")
	mustCreatePerson(t, rs, "prn-outsider", "outsider")

	mustCreateGrant(
		t,
		rs,
		newGrant("grt-site", principalSubject("prn-site"), access.RoleViewer, identity.ServerObject()),
	)
	mustCreateGrant(t, rs, newGrant("grt-ns", principalSubject("prn-ns"), access.RoleViewer, acme))
	mustCreateGrant(t, rs, newGrant("grt-coll", principalSubject("prn-coll"), access.RoleViewer, payments))

	web, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	api, err := identity.UnitObject("pulumi", "acme", "api/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	other, err := identity.UnitObject("pulumi", "beta", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	cases := []struct {
		id     string
		action identity.Action
		obj    identity.Object
		name   string
		want   bool
	}{
		{
			name: "a grant on the installation answers on a namespace",
			id:   "prn-site", action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
		{
			name: "a grant on the installation answers on a unit",
			id:   "prn-site", action: identity.ActionUnitRead, obj: web, want: true,
		},
		{
			name: "a grant on the installation answers on a collection",
			id:   "prn-site", action: identity.ActionCollectionRead, obj: payments, want: true,
		},
		{
			name: "a grant on a namespace answers on a unit inside it",
			id:   "prn-ns", action: identity.ActionUnitRead, obj: web, want: true,
		},
		{
			name: "a grant on a namespace answers on a collection inside it",
			id:   "prn-ns", action: identity.ActionCollectionRead, obj: payments, want: true,
		},
		{
			name: "a grant on a namespace misses a unit outside it",
			id:   "prn-ns", action: identity.ActionUnitRead, obj: other, want: false,
		},
		{
			name: "a grant on a collection answers on a unit inside it",
			id:   "prn-coll", action: identity.ActionUnitRead, obj: web, want: true,
		},
		{
			name: "a grant on a collection answers on itself",
			id:   "prn-coll", action: identity.ActionCollectionRead, obj: payments, want: true,
		},
		{
			name: "a grant on a collection misses a unit outside it",
			id:   "prn-coll", action: identity.ActionUnitRead, obj: api, want: false,
		},
		{
			name: "a grant on a collection misses another namespace",
			id:   "prn-coll", action: identity.ActionNamespaceRead, obj: beta, want: false,
		},
		{
			name: "an outsider misses the collection",
			id:   "prn-outsider", action: identity.ActionUnitRead, obj: web, want: false,
		},
	}

	for i := range cases {
		tc := &cases[i]

		if got := reachHas(t, reachOf(t, rs, tc.id), tc.action, tc.obj); got != tc.want {
			t.Errorf("%s: reach of %q holds %s on %q = %t, want %t",
				tc.name, tc.id, tc.action, tc.obj.String(), got, tc.want)
		}
	}
}

// testReachDeletedUnit checks that a grant on a deleted unit gives nothing:
// the grant row stays, but the unit has no stable ID, so the reach leaves
// the grant out. A grant on a unit that exists still answers.
func testReachDeletedUnit(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	ctx := t.Context()

	ws, ok := any(s).(interface {
		access.Units
		namespace.Store
		CreateWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error
		workspace.Store
		workspace.StateStore
	})
	if !ok {
		t.Skip("the store keeps no workspaces")
	}

	mustCreatePerson(t, rs, "prn-reader", "reader")

	live := workspaceObject(t, "live", "ws-live")
	gone := workspaceObject(t, "gone", "ws-gone")

	mustCreateWorkspace(t, s, ws, "live", "ws-live")
	mustCreateWorkspace(t, s, ws, "gone", "ws-gone")
	mustCreateGrant(t, rs, newGrant("grt-live", principalSubject("prn-reader"), access.RoleViewer, live))
	mustCreateGrant(t, rs, newGrant("grt-gone", principalSubject("prn-reader"), access.RoleViewer, gone))

	name, err := workspace.ParseName("gone")
	if err != nil {
		t.Fatalf("workspace name: %v", err)
	}

	deleted := entry()
	deleted.Namespace, deleted.Action, deleted.Object = "acme", "unit:manage", "opentofu:acme/gone"
	deletion := inventory.Deletion{Entry: deleted, PurgeAfter: deleted.At.Add(time.Hour)}

	deleteErr := workspacetest.ForceDelete(
		ctx, ws,
		workspace.Ref{Namespace: "acme", Name: name},
		fenceOf(t, s, "acme"),
		deletion,
	)
	if deleteErr != nil {
		t.Fatalf("delete workspace: %v", deleteErr)
	}

	if _, err := s.GetGrant(ctx, "grt-gone"); err != nil {
		t.Fatalf("grant of a deleted unit: %v, want the row to stay", err)
	}

	if got := reachHas(t, reachOf(t, rs, "prn-reader"), identity.ActionUnitRead, live); !got {
		t.Errorf("reach holds %s on the live unit = %t, want true", identity.ActionUnitRead, got)
	}

	if got := reachHas(t, reachOf(t, rs, "prn-reader"), identity.ActionUnitRead, gone); got {
		t.Errorf("reach holds %s on the deleted unit = %t, want false", identity.ActionUnitRead, got)
	}
}

// workspaceObject returns the OpenTofu unit called name in the namespace
// acme with the stable ID id.
func workspaceObject(t *testing.T, name, id string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("opentofu", "acme", name)
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return obj.WithUnitID(id)
}

// mustCreateWorkspace stores the OpenTofu workspace called name with the
// stable ID id in the namespace acme.
func mustCreateWorkspace(t *testing.T, s access.Store, ws interface {
	CreateWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error
}, name, id string,
) {
	t.Helper()

	parsed, err := workspace.ParseName(name)
	if err != nil {
		t.Fatalf("workspace name: %v", err)
	}

	w := workspace.Workspace{
		NamespaceID: "",
		CreatedAt:   at(0),
		UpdatedAt:   at(0),
		Lock:        workspace.Lock{TokenID: "", JobID: "", LockedAt: at(0), ID: "", Holder: "", Reason: ""},
		LastRelease: workspace.NoRelease(),
		ID:          workspace.ID(id),
		Ref:         workspace.Ref{Namespace: "acme", Name: parsed},
		Overrides: namespace.Overrides{
			Forced:   false,
			Unlocked: false,
		},
		Revision:     1,
		Origin:       identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}

	if err := ws.CreateWorkspace(t.Context(), w, fenceOf(t, s, "acme")); err != nil {
		t.Fatalf("create workspace %q: %v", name, err)
	}
}

// testReachStaleCollection checks that a grant on a collection with another
// stable ID gives nothing: the collection was deleted and created again
// under its name, so it is a new collection. The grant row stays.
func testReachStaleCollection(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	ctx := t.Context()

	mustCreatePerson(t, rs, "prn-reader", "reader")

	old := identity.CollectionObject("acme", "payments").WithCollectionID("col-old")
	current := identity.CollectionObject("acme", "payments").WithCollectionID("col-payments")

	mustCreateGrant(t, rs, newGrant("grt-old", principalSubject("prn-reader"), access.RoleViewer, old))

	if _, err := s.GetGrant(ctx, "grt-old"); err != nil {
		t.Fatalf("grant on the old collection: %v, want the row to stay", err)
	}

	if got := reachHas(t, reachOf(t, rs, "prn-reader"), identity.ActionCollectionRead, current); got {
		t.Errorf("reach holds %s on the new collection = %t, want false", identity.ActionCollectionRead, got)
	}
}

// disabledAs answers the record rec for the principal id and s otherwise,
// so a test can disable a principal that the store cannot disable.
type disabledAs struct {
	access.PrincipalNamespaces

	id  string
	rec principal.Principal
}

func (f disabledAs) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == f.id {
		return f.rec, nil
	}

	return f.PrincipalNamespaces.GetPrincipal(ctx, id)
}

// testReachDisabled checks that a disabled principal is no act-as target of
// ReachOf: a holder of principal:manage-tokens on it gets none of its
// grants. The disabled principal itself keeps its own grants. The protected
// check counts an act-as right on a disabled principal of the installation:
// the server can enable it again, and the right then works.
func testReachDisabled(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	ctx := t.Context()
	acme := identity.NamespaceObject("acme")

	mustCreatePerson(t, rs, "prn-holder", "holder")
	mustCreateService(t, rs, "prn-deploy", "ci-deploy")

	mustCreateGrant(t, rs, newGrant(
		"grt-manage", principalSubject("prn-holder"), access.RoleTokenManager,
		identity.PrincipalObject("prn-deploy"),
	))
	mustCreateGrant(t, rs, newGrant("grt-viewer", principalSubject("prn-deploy"), access.RoleViewer, acme))

	// The group holds an act-as right on the disabled principal. The other
	// group holds an act-as right on a principal that does not exist.
	disabledGroup := mustCreateMemberGroup(t, rs, "grp-disabled", "grp-disabled", "prn-holder")
	mustCreateGrant(t, rs, newGrant(
		"grt-group-manage", disabledGroup, access.RoleTokenManager, identity.PrincipalObject("prn-deploy"),
	))

	goneGroup := mustCreateMemberGroup(t, rs, "grp-gone", "grp-gone", "prn-holder")
	mustCreateGrant(t, rs, newGrant(
		"grt-group-gone", goneGroup, access.RoleTokenManager, identity.PrincipalObject("prn-gone"),
	))

	rec, err := rs.GetPrincipal(ctx, "prn-deploy")
	if err != nil {
		t.Fatalf("get principal: %v", err)
	}

	rec.DisabledAt = at(3)

	cfg := reachConfig(rs)
	cfg.Principals = disabledAs{PrincipalNamespaces: rs, id: "prn-deploy", rec: rec}

	holder, err := access.ReachOf(ctx, cfg, "prn-holder")
	if err != nil {
		t.Fatalf("reach of the holder: %v", err)
	}

	if got := reachHas(t, holder, identity.ActionNamespaceRead, acme); got {
		t.Errorf("reach of the holder holds %s on %q = %t, want false",
			identity.ActionNamespaceRead, acme.String(), got)
	}

	enabled, err := access.ReachOf(ctx, reachConfig(rs), "prn-holder")
	if err != nil {
		t.Fatalf("reach of the holder with the principal enabled: %v", err)
	}

	if got := reachHas(t, enabled, identity.ActionNamespaceRead, acme); !got {
		t.Errorf("reach of the holder with the principal enabled holds %s on %q = %t, want true",
			identity.ActionNamespaceRead, acme.String(), got)
	}

	target, err := access.ReachOf(ctx, cfg, "prn-deploy")
	if err != nil {
		t.Fatalf("reach of the disabled principal: %v", err)
	}

	if got := reachHas(t, target, identity.ActionNamespaceRead, acme); !got {
		t.Errorf("reach of the disabled principal holds %s on %q = %t, want true",
			identity.ActionNamespaceRead, acme.String(), got)
	}

	// The protected check counts an act-as right on a disabled principal of
	// the installation: the server can enable it again, and the right then
	// works.
	if got := protectedOf(t, cfg, disabledGroup.ID); !got {
		t.Errorf("protected of group %q with the act-as right on the disabled principal = %t, want true",
			disabledGroup.ID, got)
	}

	// A principal that does not exist gives no protection.
	if got := protectedOf(t, cfg, goneGroup.ID); got {
		t.Errorf("protected of group %q with the act-as right on the deleted principal = %t, want false",
			goneGroup.ID, got)
	}
}

// testReachOperators checks the reach of each role that holds an operator
// action: the installation operator and the site administrator hold every
// operator action on the installation, and the account administrator holds
// none without an act-as edge.
func testReachOperators(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	server := identity.ServerObject()

	mustCreatePerson(t, rs, "prn-op", "operator")
	mustCreatePerson(t, rs, "prn-site", "site")
	mustCreatePerson(t, rs, "prn-account", "account")
	mustCreatePerson(t, rs, "prn-breaker", "breaker")

	mustCreateGrant(t, rs, newGrant("grt-op", principalSubject("prn-op"), access.RoleInstallationOperator, server))
	mustCreateGrant(t, rs, newGrant("grt-site", principalSubject("prn-site"), access.RoleSiteAdministrator, server))
	mustCreateGrant(t, rs, newGrant(
		"grt-account", principalSubject("prn-account"), access.RoleAccountAdministrator, server,
	))
	mustCreateGrant(t, rs, newGrant(
		"grt-breaker", principalSubject("prn-breaker"), access.RoleFreezeBreaker, server,
	))

	reaches := map[string]access.Reach{
		access.RoleInstallationOperator: reachOf(t, rs, "prn-op"),
		access.RoleSiteAdministrator:    reachOf(t, rs, "prn-site"),
		access.RoleAccountAdministrator: reachOf(t, rs, "prn-account"),
		access.RoleFreezeBreaker:        reachOf(t, rs, "prn-breaker"),
	}

	operatorActions := access.Actions(access.FamilyOperator)

	cases := make([]struct {
		role   string
		action identity.Action
		want   bool
	}, 0, 3*len(operatorActions))

	for _, action := range operatorActions {
		// The housekeeping roles hold some operator actions alone: the
		// operator roles hold the others. break-freeze is held only through the
		// installation grant of RoleFreezeBreaker, so RoleInstallationOperator
		// does not reach it: operator.Has answers false for it.
		operator, _ := access.BuiltInRole(access.RoleInstallationOperator)
		site, _ := access.BuiltInRole(access.RoleSiteAdministrator)

		cases = append(cases,
			struct {
				role   string
				action identity.Action
				want   bool
			}{role: access.RoleInstallationOperator, action: action, want: operator.Has(action)},
			struct {
				role   string
				action identity.Action
				want   bool
			}{role: access.RoleSiteAdministrator, action: action, want: site.Has(action)},
			struct {
				role   string
				action identity.Action
				want   bool
			}{role: access.RoleAccountAdministrator, action: action, want: false},
		)
	}

	// The freeze-breaker role reaches break-freeze on the installation.
	cases = append(cases, struct {
		role   string
		action identity.Action
		want   bool
	}{role: access.RoleFreezeBreaker, action: identity.ActionNamespaceBreakFreeze, want: true})

	if len(cases) == 0 {
		t.Fatal("no operator action is classified")
	}

	for _, tc := range cases {
		if got := reachHas(t, reaches[tc.role], tc.action, server); got != tc.want {
			t.Errorf("reach of %q holds %s = %t, want %t", tc.role, tc.action, got, tc.want)
		}
	}
}

// testReachCovers checks the covers comparison: a reach covers another
// when it holds each action of the other on each object of the other.
func testReachCovers(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	server := identity.ServerObject()
	acme := identity.NamespaceObject("acme")

	mustCreatePerson(t, rs, "prn-admin", "admin-user")
	mustCreatePerson(t, rs, "prn-viewer", "viewer")
	mustCreatePerson(t, rs, "prn-other", "other")
	mustCreatePerson(t, rs, "prn-empty", "empty")
	mustCreateService(t, rs, "prn-deploy", "ci-deploy")
	mustCreatePerson(t, rs, "prn-account", "account")

	mustCreateGrant(t, rs, newGrant("grt-admin", principalSubject("prn-admin"), access.RoleAdmin, acme))
	mustCreateGrant(t, rs, newGrant("grt-viewer", principalSubject("prn-viewer"), access.RoleViewer, acme))
	mustCreateGrant(t, rs, newGrant("grt-other", principalSubject("prn-other"), access.RoleViewer, acme))
	mustCreateGrant(t, rs, newGrant(
		"grt-site", principalSubject("prn-deploy"), access.RoleInstallationOperator, server,
	))
	mustCreateGrant(t, rs, newGrant(
		"grt-account", principalSubject("prn-account"), access.RoleAccountAdministrator, server,
	))

	cases := []struct {
		a    string
		b    string
		name string
		want bool
	}{
		{name: "an admin covers a viewer on the same namespace", a: "prn-admin", b: "prn-viewer", want: true},
		{name: "a viewer does not cover an admin", a: "prn-viewer", b: "prn-admin", want: false},
		{name: "an equal reach covers itself", a: "prn-viewer", b: "prn-other", want: true},
		{name: "every reach covers an empty reach", a: "prn-viewer", b: "prn-empty", want: true},
		{name: "an empty reach covers nothing else", a: "prn-empty", b: "prn-viewer", want: false},
		{
			name: "an account administrator does not cover an operator",
			a:    "prn-account", b: "prn-deploy", want: false,
		},
		{
			name: "an operator does not cover an account administrator",
			a:    "prn-deploy", b: "prn-account", want: false,
		},
	}

	for i := range cases {
		tc := &cases[i]

		if got := reachCovers(t, reachOf(t, rs, tc.a), targetReachOf(t, rs, tc.b)); got != tc.want {
			t.Errorf("%s: covers = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// testReachCycle proves that mutual act-as edges stop: two service
// principals that manage the tokens of each other share one reach.
func testReachCycle(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	acme := identity.NamespaceObject("acme")

	mustCreateService(t, rs, "prn-left", "ci-left")
	mustCreateService(t, rs, "prn-right", "ci-right")

	mustCreateGrant(
		t,
		rs,
		newGrant(
			"grt-left",
			principalSubject("prn-left"),
			access.RoleTokenManager,
			identity.PrincipalObject("prn-right"),
		),
	)
	mustCreateGrant(
		t,
		rs,
		newGrant(
			"grt-right",
			principalSubject("prn-right"),
			access.RoleTokenManager,
			identity.PrincipalObject("prn-left"),
		),
	)
	mustCreateGrant(t, rs, newGrant("grt-viewer", principalSubject("prn-right"), access.RoleViewer, acme))

	cases := []struct {
		id     string
		action identity.Action
		obj    identity.Object
		want   bool
	}{
		{
			id: "prn-left", action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
		{
			id: "prn-right", action: identity.ActionNamespaceRead, obj: acme, want: true,
		},
	}

	for i := range cases {
		tc := &cases[i]

		if got := reachHas(t, reachOf(t, rs, tc.id), tc.action, tc.obj); got != tc.want {
			t.Errorf("reach of %q holds %s on %q = %t, want %t",
				tc.id, tc.action, tc.obj.String(), got, tc.want)
		}
	}

	for _, side := range [][2]string{{"prn-left", "prn-right"}, {"prn-right", "prn-left"}} {
		if !reachCovers(t, reachOf(t, rs, side[0]), targetReachOf(t, rs, side[1])) {
			t.Errorf("%s does not cover %s, want each side of a cycle to cover the other", side[0], side[1])
		}
	}
}

// protectedCase is one row of the protected check of a group.
type protectedCase struct {
	name  string
	group string
	want  bool
}

// groupReachOf returns the reach of the group id.
func groupReachOf(t *testing.T, s reachStore, id string) access.Reach {
	t.Helper()

	r, err := access.GroupTargetReachOf(t.Context(), reachConfig(s), id)
	if err != nil {
		t.Fatalf("reach of group %q: %v", id, err)
	}

	return r
}

// protectedOf returns the protected check of the group id, and fails t on an
// error.
func protectedOf(t *testing.T, cfg access.ReachConfig, id string) bool {
	t.Helper()

	protected, err := access.Protected(t.Context(), cfg, id)
	if err != nil {
		t.Fatalf("protected of group %q: %v", id, err)
	}

	return protected
}

// failingGrants fails each read of the grants of a subject.
type failingGrants struct {
	access.GrantLookups

	err error
}

// errGrantsDown is the error of failingGrants.
var errGrantsDown = errors.New("grant store is down")

func (f failingGrants) GrantsOf(context.Context, access.Subject) ([]access.Grant, error) {
	return nil, f.err
}

func (f failingGrants) GrantsOfSubjects(context.Context, []access.Subject) ([]access.Grant, error) {
	return nil, f.err
}

// failingGrantsOfOne answers the batch read of the grants and fails each
// read of the grants of one subject, so that the walk of a group fails after
// its seed.
type failingGrantsOfOne struct {
	access.GrantLookups

	err error
}

func (f failingGrantsOfOne) GrantsOf(context.Context, access.Subject) ([]access.Grant, error) {
	return nil, f.err
}

// strayGrants adds to the batch read of the grants one grant of a subject
// that the read did not ask for.
type strayGrants struct {
	access.GrantLookups
}

func (f strayGrants) GrantsOfSubjects(ctx context.Context, subjects []access.Subject) ([]access.Grant, error) {
	grants, err := f.GrantLookups.GrantsOfSubjects(ctx, subjects)
	if err != nil {
		return nil, err
	}

	stray := newGrant("grt-stray", access.Subject{Kind: access.SubjectGroup, ID: "grp-stray"},
		access.RoleInstallationOperator, identity.ServerObject())

	return append(grants, stray), nil
}

// failingGrantsAfterSeed answers the first read of the grants and fails
// each later read, so that the seed of a group succeeds and the walker then
// fails.
type failingGrantsAfterSeed struct {
	access.GrantLookups

	err  error
	seen int
}

func (f *failingGrantsAfterSeed) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	f.seen++
	if f.seen > 1 {
		return nil, f.err
	}

	return f.GrantLookups.GrantsOf(ctx, subject)
}

// failingCollections fails each read of the stable ID of a collection.
type failingCollections struct {
	access.UnitCollections

	err error
}

// errCollectionsDown is the error of failingCollections.
var errCollectionsDown = errors.New("collection store is down")

func (f failingCollections) CollectionID(context.Context, identity.Object) (string, bool, error) {
	return "", false, f.err
}

// sensitiveGroupCases stores one group per sensitive action, with a custom
// role that holds only that action on the installation, and returns the rows
// of the protected check. A new sensitive action joins the list with no other
// change.
func sensitiveGroupCases(t *testing.T, s reachStore, server identity.Object) []protectedCase {
	t.Helper()

	actions := access.SensitiveActions()

	out := make([]protectedCase, 0, len(actions))

	for i := range actions {
		action := actions[i]
		id := fmt.Sprintf("grp-sensitive-%d", i)
		role := newRole("rol-"+id, "rol-"+id, action)

		mustCreateRole(t, s, role)
		mustCreateMemberGroup(t, s, id, id, "prn-member")
		mustCreateGrant(
			t,
			s,
			newGrant("grt-"+id, access.Subject{Kind: access.SubjectGroup, ID: id}, role.ID, server),
		)

		out = append(out, protectedCase{
			name: "the group holds " + string(action) + " on the installation", group: id, want: true,
		})
	}

	return out
}

// dataActionProtects says for each data action whether a group that holds it
// on the installation is protected. A new data action needs a row here, so
// that somebody decides it: checkDataActionsDecided fails without the row.
func dataActionProtects() map[identity.Action]bool {
	return map[identity.Action]bool{
		identity.ActionBlueprintPublish:                  true,
		identity.ActionBlueprintRead:                     false,
		identity.ActionBlueprintRetire:                   true,
		identity.ActionChangeOrderAuthor:                 true,
		identity.ActionChangeOrderRead:                   false,
		identity.ActionCollectionCreate:                  true,
		identity.ActionCollectionCreateUnit:              true,
		identity.ActionCollectionDelete:                  true,
		identity.ActionCollectionManageAccess:            true,
		identity.ActionCollectionRead:                    false,
		identity.ActionCollectionReadAccess:              false,
		identity.ActionCollectionSetContext:              true,
		identity.ActionCollectionSetUnitDefaults:         true,
		identity.ActionCollectionUpdate:                  true,
		identity.ActionJobApprove:                        true,
		identity.ActionJobCancel:                         true,
		identity.ActionJobCleanUp:                        true,
		identity.ActionJobRead:                           false,
		identity.ActionJobReadLogs:                       true,
		identity.ActionJobReadPlans:                      true,
		identity.ActionJobReconcile:                      true,
		identity.ActionNamespaceAdmin:                    true,
		identity.ActionNamespaceCleanUpItemKeys:          true,
		identity.ActionNamespaceBreakGateError:           true,
		identity.ActionNamespaceManageAccess:             true,
		identity.ActionNamespaceManageAgentRuns:          true,
		identity.ActionNamespaceManageFreezes:            true,
		identity.ActionNamespaceManageGates:              true,
		identity.ActionNamespaceManageGitHostConnections: true,
		identity.ActionNamespaceManageIssuer:             true,
		identity.ActionNamespaceManageNotifications:      true,
		identity.ActionNamespaceManagePlacementRules:     true,
		identity.ActionNamespaceManagePrincipalTokens:    true,
		identity.ActionNamespaceManagePrincipals:         true,
		identity.ActionNamespaceManageProxyRules:         true,
		identity.ActionNamespaceManageRunners:            true,
		identity.ActionNamespaceManageSettings:           true,
		identity.ActionNamespaceManageTrustRules:         true,
		identity.ActionNamespaceRead:                     false,
		identity.ActionNamespaceReadAccess:               false,
		identity.ActionNamespaceReadAudit:                false,
		identity.ActionNamespaceReadGates:                false,
		identity.ActionNamespaceReadGitHostConnections:   true,
		identity.ActionNamespaceReadPlacementRules:       true,
		identity.ActionNamespaceReadRunners:              false,
		identity.ActionNamespaceReadSettings:             true,
		identity.ActionNamespaceSetContext:               true,
		identity.ActionNamespaceSetOverrides:             true,
		identity.ActionNamespaceUseGitHostConnection:     true,
		identity.ActionProfileAttach:                     true,
		identity.ActionProfileManage:                     true,
		identity.ActionProfileOpen:                       true,
		identity.ActionProfilePurge:                      true,
		identity.ActionProfileRead:                       false,
		identity.ActionProfileWrite:                      true,
		identity.ActionRegistryManage:                    true,
		identity.ActionRegistryManageKeys:                true,
		identity.ActionRegistryPublish:                   true,
		identity.ActionRegistryRead:                      true,
		identity.ActionUnitClaimRegister:                 true,
		identity.ActionUnitDecrypt:                       true,
		identity.ActionUnitDefineSteps:                   true,
		identity.ActionUnitDeleteForced:                  true,
		identity.ActionUnitEncrypt:                       true,
		identity.ActionUnitLock:                          true,
		identity.ActionUnitManage:                        true,
		identity.ActionUnitManageAccess:                  true,
		identity.ActionUnitManageProxyRules:              true,
		identity.ActionUnitManageSharing:                 true,
		identity.ActionUnitMove:                          true,
		identity.ActionUnitPurge:                         true,
		identity.ActionUnitRead:                          false,
		identity.ActionUnitReadAccess:                    false,
		identity.ActionUnitReadOutputs:                   false,
		identity.ActionUnitReadSecrets:                   true,
		identity.ActionUnitRedact:                        true,
		identity.ActionUnitRestore:                       true,
		identity.ActionUnitRunApply:                      true,
		identity.ActionUnitRunDestroy:                    true,
		identity.ActionUnitRunPlan:                       true,
		identity.ActionUnitSetContext:                    true,
		identity.ActionUnitSetOverrides:                  true,
		identity.ActionUnitWrite:                         true,
		identity.ActionUnitWriteBack:                     true,
		identity.ActionUnitWriteForced:                   true,
		identity.ActionUnitWriteUnlocked:                 true,
		identity.ActionViewCreate:                        false,
		identity.ActionViewDelete:                        false,
		identity.ActionViewRead:                          false,
	}
}

// checkDataActionsDecided proves that dataActionProtects has one row for each
// data action, and no row for another action.
func checkDataActionsDecided(t *testing.T) {
	t.Helper()

	decided := dataActionProtects()
	actions := access.Actions(access.FamilyData)

	for _, action := range actions {
		if _, ok := decided[action]; !ok {
			t.Errorf("data action %q has no row in dataActionProtects: decide whether a group "+
				"that holds it on the installation is protected", action)
		}
	}

	if len(decided) != len(actions) {
		t.Errorf("dataActionProtects has %d rows for %d data actions", len(decided), len(actions))
	}
}

// dataGroupCases stores one group per data action, with a custom role that
// holds only that action on the installation, and returns the rows of the
// protected check.
func dataGroupCases(t *testing.T, s reachStore, server identity.Object) []protectedCase {
	t.Helper()

	checkDataActionsDecided(t)

	decided := dataActionProtects()
	actions := access.Actions(access.FamilyData)
	out := make([]protectedCase, 0, len(actions))

	for i, action := range actions {
		id := fmt.Sprintf("grp-data-action-%d", i)
		role := newRole("rol-"+id, "rol-"+id, action)

		mustCreateRole(t, s, role)
		mustCreateMemberGroup(t, s, id, id, "prn-outsider")
		mustCreateGrant(
			t,
			s,
			newGrant("grt-"+id, access.Subject{Kind: access.SubjectGroup, ID: id}, role.ID, server),
		)

		out = append(out, protectedCase{
			name: "the group holds " + string(action) + " on the installation", group: id, want: decided[action],
		})
	}

	return out
}

// dataRoleGroupCases stores one group per built-in data role on the
// installation, and the same role on one namespace, and returns the rows of
// the protected check. A role that only reads does not protect. No role on
// one namespace protects.
func dataRoleGroupCases(
	t *testing.T, s reachStore, server, ns identity.Object,
) ([]protectedCase, []causeCase) {
	t.Helper()

	roles := []struct {
		id   string
		want bool
	}{
		{id: access.RoleViewer, want: false},
		{id: access.RoleAuditor, want: false},
		{id: access.RoleSecretViewer, want: true},
		{id: access.RolePlanner, want: true},
		{id: access.RoleWriter, want: true},
		{id: access.RoleMaintainer, want: true},
		{id: access.RoleAdmin, want: true},
	}

	rows := make([]protectedCase, 0, 2*len(roles))
	causes := make([]causeCase, 0, len(roles))

	for _, role := range roles {
		wide := mustCreateMemberGroup(t, s, "grp-wide-"+role.id, "grp-wide-"+role.id, "prn-outsider")
		one := mustCreateMemberGroup(t, s, "grp-one-"+role.id, "grp-one-"+role.id, "prn-outsider")

		mustCreateGrant(t, s, newGrant("grt-wide-"+role.id, wide, role.id, server))
		mustCreateGrant(t, s, newGrant("grt-one-"+role.id, one, role.id, ns))

		rows = append(rows,
			protectedCase{name: role.id + " on the installation", group: wide.ID, want: role.want},
			protectedCase{name: role.id + " on one namespace", group: one.ID, want: false},
		)

		if role.want {
			causes = append(causes, causeCase{
				group: wide.ID, grant: "grt-wide-" + role.id, object: server.String(), action: "",
			})
		}
	}

	return rows, causes
}

// readOnlyServerGroupCases stores one group per read-only server action,
// with a custom role that holds only that action on the installation, and
// returns the rows of the protected check. A read-only action cannot raise
// a privilege, so the group is not protected.
func readOnlyServerGroupCases(t *testing.T, s reachStore, server identity.Object) []protectedCase {
	t.Helper()

	actions := []identity.Action{
		identity.ActionServerReadPrincipals,
		identity.ActionServerReadAccess,
		identity.ActionServerReadTokens,
		identity.ActionServerReadAudit,
		identity.ActionServerReadSettings,
		identity.ActionServerReadInstances,
		identity.ActionServerReadGitHost,
		identity.ActionServerReadFirstAdministrator,
	}

	out := make([]protectedCase, 0, len(actions))

	for i := range actions {
		id := fmt.Sprintf("grp-read-only-%d", i)
		role := newRole("rol-"+id, "rol-"+id, actions[i])

		mustCreateRole(t, s, role)
		mustCreateMemberGroup(t, s, id, id, "prn-member")
		mustCreateGrant(
			t,
			s,
			newGrant("grt-"+id, access.Subject{Kind: access.SubjectGroup, ID: id}, role.ID, server),
		)

		out = append(out, protectedCase{
			name: "the group holds " + string(actions[i]) + " on the installation", group: id, want: false,
		})
	}

	return out
}

// delegatingGroupCases stores two groups for each data action that gives
// access to others: one with a grant on the installation, which covers every
// namespace, and one with a grant on ns. It returns the rows of the protected
// check. Only the grant on the installation protects its group.
func delegatingGroupCases(t *testing.T, s reachStore, server, ns identity.Object) []protectedCase {
	t.Helper()

	actions := []identity.Action{
		identity.ActionNamespaceManageAccess,
		identity.ActionCollectionManageAccess,
		identity.ActionUnitManageAccess,
		identity.ActionNamespaceManagePrincipals,
		identity.ActionNamespaceManagePrincipalTokens,
		identity.ActionNamespaceManageTrustRules,
	}

	out := make([]protectedCase, 0, 2*len(actions))

	places := []struct {
		suffix string
		obj    identity.Object
		want   bool
	}{
		{suffix: "server", obj: server, want: true},
		{suffix: "namespace", obj: ns, want: false},
	}

	for i, action := range actions {
		role := newRole(fmt.Sprintf("rol-delegating-%d", i), fmt.Sprintf("rol-delegating-%d", i), action)
		mustCreateRole(t, s, role)

		for k := range places {
			on := &places[k]
			id := fmt.Sprintf("grp-delegating-%d-%s", i, on.suffix)

			mustCreateMemberGroup(t, s, id, id, "prn-outsider")
			mustCreateGrant(t, s, newGrant(
				"grt-"+id, access.Subject{Kind: access.SubjectGroup, ID: id}, role.ID, on.obj,
			))

			out = append(out, protectedCase{
				name:  "the group holds " + string(action) + " on " + on.obj.String(),
				group: id, want: on.want,
			})
		}
	}

	return out
}

// mustCreateSensitiveGrantOn stores a custom role that holds one operator
// action and one data action and grants it to the group on obj. The Service
// refuses that grant, because the object holds no operator action: the store
// writes it to prove that the protected check reads the object too.
func mustCreateSensitiveGrantOn(t *testing.T, s reachStore, group access.Subject, obj identity.Object) {
	t.Helper()

	id := "rol-operator-" + group.ID
	role := newRole(id, id, identity.ActionServerBackup, identity.ActionNamespaceRead)

	mustCreateRole(t, s, role)
	mustCreateGrant(t, s, newGrant("grt-"+id, group, role.ID, obj))
}

// checkGroupProtectedObjects proves that the objects inside one namespace
// leave a group unprotected while their grants are live: the reach of the
// group holds the data action of the same role on each object, and the walker
// records no operator action there.
func checkGroupProtectedObjects(t *testing.T, s reachStore, groups []protectedObjectCase) {
	t.Helper()

	for i := range groups {
		tc := &groups[i]
		r := groupReachOf(t, s, tc.group)

		if got := targetGives(t, r, identity.ActionNamespaceRead, tc.obj); !got {
			t.Errorf("reach of group %q holds %s on %q = %t, want true: the grant is live",
				tc.group, identity.ActionNamespaceRead, tc.obj.String(), got)
		}

		if got := targetGives(t, r, identity.ActionServerBackup, tc.obj); got {
			t.Errorf("reach of group %q holds %s on %q = %t, want false: the walker records no sensitive action there",
				tc.group, identity.ActionServerBackup, tc.obj.String(), got)
		}
	}
}

// protectedObjectCase is one object that holds a grant of the protected
// cases: the group and the object.
type protectedObjectCase struct {
	obj   identity.Object
	group string
}

// checkGroupProtectedEdges proves that an act-as edge gives the group the
// operator action of the service principal, that the same delegation on a
// service principal with no grant does not, and that a delegation on a
// disabled service principal of the installation still makes the group
// protected: the server can enable the principal again.
func checkGroupProtectedEdges(t *testing.T, s reachStore, server identity.Object) {
	t.Helper()

	ctx := t.Context()
	actAs, ofServer := "grp-act-as", "grp-principal"

	if got := targetGives(t, groupReachOf(t, s, actAs), identity.ActionServerBackup, server); !got {
		t.Errorf("reach of group %q holds %s on %q = %t, want true through the act-as edge",
			actAs, identity.ActionServerBackup, server.String(), got)
	}

	if got := targetGives(t, groupReachOf(t, s, ofServer), identity.ActionServerBackup, server); got {
		t.Errorf("reach of group %q holds %s on %q = %t, want false with no act-as edge",
			ofServer, identity.ActionServerBackup, server.String(), got)
	}

	// The member keeps its own reach: the group rows above read no grant of
	// the member.
	if got := reachHas(t, reachOf(t, s, "prn-member"), identity.ActionServerBackup, server); !got {
		t.Errorf("reach of the member holds %s on %q = %t, want true",
			identity.ActionServerBackup, server.String(), got)
	}

	rec, err := s.GetPrincipal(ctx, "prn-other")
	if err != nil {
		t.Fatalf("get principal: %v", err)
	}

	rec.DisabledAt = at(3)

	disabled := reachConfig(s)
	disabled.Principals = disabledAs{PrincipalNamespaces: s, id: "prn-other", rec: rec}

	if got := protectedOf(t, disabled, actAs); !got {
		t.Errorf("protected of group %q with the service principal disabled = %t, want true: "+
			"the server can enable the principal again", actAs, got)
	}
}

// causeCase is the expected cause of the protected flag of one group. An
// empty grant means that the group is not protected and has no cause.
type causeCase struct {
	group  string
	grant  string
	object string
	// action is the action that the cause must name, or "" for any action
	// that protects a group. checkProtectionCauses compares it.
	action identity.Action
}

// causeAnswer is one answer of ProtectedBy: the flag and the cause.
type causeAnswer struct {
	protected bool
	called    int
	grantID   string
	held      access.HeldAction
	actAs     []string
}

// causeOfReach calls ProtectedBy on reach and returns its answer.
func causeOfReach(t *testing.T, reach access.Reach) causeAnswer {
	t.Helper()

	var out causeAnswer

	protected, err := reach.ProtectedBy(t.Context(), func(grantID string, held access.HeldAction, actAs []string) {
		out.called++
		out.grantID, out.held, out.actAs = grantID, held, actAs
	})
	if err != nil {
		t.Fatalf("protected by: %v", err)
	}

	out.protected = protected

	return out
}

// checkProtectionCauses proves that ProtectedBy, on the reach of GroupTargetReachOf
// and on the reach of GroupReaches, names the grant and the object that make
// each group protected, with a sensitive action and no act-as path for a
// grant of the group itself, and names no cause for a group that is not
// protected. Each row of sensitive gets the grant of its one action.
func checkProtectionCauses(t *testing.T, cfg access.ReachConfig, cases []causeCase, sensitive []protectedCase) {
	t.Helper()

	all := slices.Clone(cases)

	for i, action := range access.SensitiveActions() {
		if i >= len(sensitive) {
			t.Fatalf("%d sensitive actions and %d rows of sensitive groups", i+1, len(sensitive))
		}

		all = append(all, causeCase{
			group: sensitive[i].group, grant: "grt-" + sensitive[i].group, object: identity.ServerObject().String(),
			action: action,
		})
	}

	ids := make([]string, 0, len(all))
	for i := range all {
		ids = append(ids, all[i].group)
	}

	batch, err := access.GroupReaches(t.Context(), cfg, ids)
	if err != nil {
		t.Fatalf("group reaches: %v", err)
	}

	for i := range all {
		tc := &all[i]

		one, err := access.GroupTargetReachOf(t.Context(), cfg, tc.group)
		if err != nil {
			t.Fatalf("group reach of %q: %v", tc.group, err)
		}

		for _, reach := range []access.Reach{one, batch[tc.group]} {
			got := causeOfReach(t, reach)
			checkCause(t, tc, got)

			// The row of a sensitive action names that action.
			if tc.action != "" && got.held.Action != tc.action {
				t.Errorf("cause action of group %q = %q, want %q", tc.group, got.held.Action, tc.action)
			}
		}
	}
}

// checkCause checks one answer of ProtectedBy against tc.
func checkCause(t *testing.T, tc *causeCase, got causeAnswer) {
	t.Helper()

	if tc.grant == "" {
		if got.protected || got.called != 0 {
			t.Errorf("protection of group %q = %+v, want not protected with no cause", tc.group, got)
		}

		return
	}

	switch {
	case !got.protected || got.called != 1:
		t.Errorf("protection of group %q = %+v, want protected with one cause", tc.group, got)
	case got.grantID != tc.grant || got.held.Object.String() != tc.object || len(got.actAs) != 0:
		t.Errorf("cause of group %q = %+v, want grant %q on %q with no act-as path",
			tc.group, got, tc.grant, tc.object)
	case !access.IsSensitive(got.held.Action) && !dataActionProtects()[got.held.Action]:
		t.Errorf("cause action of group %q = %q, want an action that protects", tc.group, got.held.Action)
	default:
		// The cause is the one that tc names.
	}
}

// checkProtectedGroups reads the protected flag of every group of cases
// with one ProtectedGroups call, and checks that it answers the flag that
// Protected answers for each group alone. It checks the same for one
// ProtectedGroupsIn call in the transaction of a write.
func checkProtectedGroups(t *testing.T, s reachStore, cfg access.ReachConfig, cases []protectedCase) {
	t.Helper()

	ids := make([]string, 0, len(cases))
	for i := range cases {
		ids = append(ids, cases[i].group)
	}

	got, err := access.ProtectedGroups(t.Context(), cfg, ids)
	if err != nil {
		t.Fatalf("protected groups: %v", err)
	}

	checkFlags(t, "protected groups", got, cases)

	in, err := protectedInWrite(t, s, ids)
	if err != nil {
		t.Fatalf("protected groups in a write: %v", err)
	}

	checkFlags(t, "protected groups in a write", in, cases)
}

// checkFlags checks the flags got, which the call named call answered, against
// cases.
func checkFlags(t *testing.T, call string, got map[string]bool, cases []protectedCase) {
	t.Helper()

	for i := range cases {
		tc := &cases[i]

		flag, ok := got[tc.group]
		if !ok || flag != tc.want {
			t.Errorf("%s: %s answers %t (present %t) for group %q, want %t",
				tc.name, call, flag, ok, tc.group, tc.want)
		}
	}
}

// errStopWrite refuses the write of protectedInWrite after its check ran.
var errStopWrite = errors.New("the test stops the write")

// protectedInWrite answers ProtectedGroupsIn of ids in the transaction of a
// member add, which it then refuses. The batch read of the grants and the
// settings of the service fail, so a call that uses the ports of the service
// in place of the reads of the transaction gives an error.
func protectedInWrite(t *testing.T, s reachStore, ids []string) (map[string]bool, error) {
	t.Helper()

	const person, group = "prn-in-write", "grp-in-write"

	if _, err := s.GetPrincipal(t.Context(), person); errors.Is(err, principal.ErrNotFound) {
		mustCreatePerson(t, s, person, "in-write")
		mustCreatePerson(t, s, "prn-in-write-first", "in-write-first")
		mustCreateMemberGroup(t, s, group, "in-write", "prn-in-write-first")
	}

	reach := reachConfig(s)
	reach.Grants = failingGrants{GrantLookups: s, err: errGrantsDown}
	reach.Settings = failedReach{}

	svc, err := access.NewService(access.ServiceConfig{
		Store: s, Directory: s, Namespaces: s, Reach: reach, Settings: reach.Settings,
		Authorizer: installationAuthorizer(t, s, true).WithSettingsPort(failedReach{}),
		Now:        nil, NewID: nil, BootstrapAdmins: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	var (
		flags    map[string]bool
		checkErr error
	)

	err = s.AddMember(t.Context(), principal.Membership{
		AddedAt: at(2), SuspendedAt: time.Time{}, GroupID: group, PrincipalID: person,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}, entry(), func(ctx context.Context, r principal.GroupReads) error {
		flags, checkErr = svc.ProtectedGroupsIn(ctx, r, ids)

		return errStopWrite
	}, nil)
	if !errors.Is(err, errStopWrite) {
		t.Fatalf("member add = %v, want the error of its check", err)
	}

	return flags, checkErr
}

// checkProtectedGroupsErrors proves that ProtectedGroups fails closed as
// Protected does: an invalid group ID, a list that is too long, a failed
// batch read, a failed read of the walk after the seed, a failed read of a
// collection, and a grant of a subject that the batch read did not ask for
// each answer an error and no flag.
func checkProtectedGroupsErrors(t *testing.T, s reachStore) {
	t.Helper()

	ctx := t.Context()
	cfg := reachConfig(s)

	tooMany := make([]string, principal.MaxLimit+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("grp-%05d", i)
	}

	failing := cfg
	failing.Grants = failingGrants{GrantLookups: s, err: errGrantsDown}

	walk := cfg
	walk.Grants = failingGrantsOfOne{GrantLookups: s, err: errGrantsDown}

	collections := cfg
	collections.Collections = failingCollections{UnitCollections: testCollections(), err: errCollectionsDown}

	stray := cfg
	stray.Grants = strayGrants{GrantLookups: s}

	cases := []struct {
		name string
		cfg  access.ReachConfig
		ids  []string
		want error
	}{
		{"an empty group ID", cfg, []string{"grp-none", ""}, access.ErrInvalid},
		{"a malformed group ID", cfg, []string{"grp bad"}, access.ErrInvalid},
		{"an overlong group ID", cfg, []string{"grp-" + strings.Repeat("g", 64)}, access.ErrInvalid},
		{"more groups than one page", cfg, tooMany, access.ErrInvalid},
		{"a failed batch read of the grants", failing, []string{"grp-none"}, errGrantsDown},
		{"a failed read of the walk after the seed", walk, []string{"grp-none", "grp-act-as"}, errGrantsDown},
		{"a failed read of a collection", collections, []string{"grp-collection"}, errCollectionsDown},
		{"a grant of a subject that the read did not ask for", stray, []string{"grp-none"}, access.ErrInvalid},
	}

	for i := range cases {
		tc := &cases[i]

		got, err := access.ProtectedGroups(ctx, tc.cfg, tc.ids)
		if !errors.Is(err, tc.want) {
			t.Errorf("protected groups with %s = %v, want %v", tc.name, err, tc.want)
		}

		if got != nil {
			t.Errorf("protected groups with %s = %v with an error, want no flags", tc.name, got)
		}
	}
}

// checkGroupProtectedErrors proves that an empty, a malformed and an
// overlong group ID answer an error, and that a failed read at each step of
// the walk answers an error: the seed of the group, the walker, and the
// finish. Protected answers false with the error, never a false flag. The
// caller stores the groups grp-act-as and grp-collection with their grants.
func checkGroupProtectedErrors(t *testing.T, s reachStore) {
	t.Helper()

	ctx := t.Context()
	cfg := reachConfig(s)

	for _, id := range []string{"", "grp bad", "grp-" + strings.Repeat("g", 64)} {
		protected, err := access.Protected(ctx, cfg, id)

		if !errors.Is(err, access.ErrInvalid) {
			t.Errorf("protected of group ID %q = %v, want access.ErrInvalid", id, err)
		}

		if protected {
			t.Errorf("protected of group ID %q = true with an error, want false", id)
		}

		if _, err := access.GroupTargetReachOf(ctx, cfg, id); !errors.Is(err, access.ErrInvalid) {
			t.Errorf("reach of group ID %q = %v, want access.ErrInvalid", id, err)
		}
	}

	broken := errGrantsDown
	failing := cfg
	failing.Grants = failingGrants{GrantLookups: s, err: broken}

	protected, err := access.Protected(ctx, failing, "grp-none")
	if !errors.Is(err, broken) {
		t.Errorf("protected of a group over a failed grant read = %v, want the read error", err)
	}

	if protected {
		t.Error("protected of a group over a failed grant read = true with an error, want false")
	}

	// The walker fails after the seed of the group: the check fails closed.
	later := cfg
	later.Grants = &failingGrantsAfterSeed{GrantLookups: s, err: broken, seen: 0}

	protected, err = access.Protected(ctx, later, "grp-act-as")
	if !errors.Is(err, broken) {
		t.Errorf("protected of a group over a walker read that fails = %v, want the read error", err)
	}

	if protected {
		t.Error("protected of a group over a walker read that fails = true with an error, want false")
	}

	// The finish fails on the read of a collection: the check fails closed.
	collections := cfg
	collections.Collections = failingCollections{
		UnitCollections: testCollections(), err: errCollectionsDown,
	}

	protected, err = access.Protected(ctx, collections, "grp-collection")
	if !errors.Is(err, errCollectionsDown) {
		t.Errorf("protected of a group over a failed collection read = %v, want the read error", err)
	}

	if protected {
		t.Error("protected of a group over a failed collection read = true with an error, want false")
	}
}

// testGroupProtected checks the protected check of a group: the group is
// protected when the reach of the group alone holds, on the installation or on
// a principal of the installation, a sensitive action or a data action that is
// not on the read-only list. A grant inside one
// namespace, a grant on a principal of one namespace, and the grants of a
// member as a person leave the group unprotected.
func testGroupProtected(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	server := identity.ServerObject()
	acme := identity.NamespaceObject("acme")
	payments := identity.CollectionObject("acme", "payments").WithCollectionID("col-payments")

	mustCreatePerson(t, rs, "prn-outsider", "outsider")
	mustCreatePerson(t, rs, "prn-member", "member")
	mustCreateService(t, rs, "prn-deploy", "ci-deploy")
	mustCreateService(t, rs, "prn-other", "ci-other")
	mustCreateBot(t, rs, "prn-bot-beta", "ci-beta", "beta")

	// The member holds an operator grant as a person. The grant is not one
	// of the group.
	mustCreateGrant(t, rs, newGrant(
		"grt-member", principalSubject("prn-member"), access.RoleInstallationOperator, server,
	))

	none := mustCreateMemberGroup(t, rs, "grp-none", "grp-none", "prn-outsider")
	member := mustCreateMemberGroup(t, rs, "grp-member", "grp-member", "prn-member")
	data := mustCreateMemberGroup(t, rs, "grp-data", "grp-data", "prn-outsider")
	inNamespace := mustCreateMemberGroup(t, rs, "grp-namespace", "grp-namespace", "prn-outsider")
	collection := mustCreateMemberGroup(t, rs, "grp-collection", "grp-collection", "prn-outsider")
	ofServer := mustCreateMemberGroup(t, rs, "grp-principal", "grp-principal", "prn-outsider")
	ofNamespace := mustCreateMemberGroup(t, rs, "grp-bot", "grp-bot", "prn-outsider")
	actAs := mustCreateMemberGroup(t, rs, "grp-act-as", "grp-act-as", "prn-outsider")

	mustCreateGrant(t, rs, newGrant("grt-data", data, access.RoleViewer, server))
	mustCreateGrant(t, rs, newGrant(
		"grt-principal", ofServer, access.RoleTokenManager, identity.PrincipalObject("prn-deploy"),
	))
	mustCreateGrant(t, rs, newGrant(
		"grt-bot", ofNamespace, access.RoleTokenManager, identity.PrincipalObject("prn-bot-beta"),
	))
	mustCreateGrant(t, rs, newGrant(
		"grt-act-as", actAs, access.RoleTokenManager, identity.PrincipalObject("prn-other"),
	))
	mustCreateGrant(t, rs, newGrant(
		"grt-other", principalSubject("prn-other"), access.RoleInstallationOperator, server,
	))

	// The group holds no data role itself. It can act as a service principal
	// of the installation that holds one.
	mustCreateService(t, rs, "prn-writer", "ci-writer")
	mustCreateGrant(t, rs, newGrant(
		"grt-writer", principalSubject("prn-writer"), access.RoleWriter, server,
	))
	actAsData := mustCreateMemberGroup(t, rs, "grp-act-as-data", "grp-act-as-data", "prn-outsider")
	mustCreateGrant(t, rs, newGrant(
		"grt-act-as-data", actAsData, access.RoleTokenManager, identity.PrincipalObject("prn-writer"),
	))

	// One grant gives a data action and a sensitive action. The cause names the
	// sensitive one, also when the data action comes first by name.
	mixed := mustCreateMemberGroup(t, rs, "grp-mixed", "grp-mixed", "prn-outsider")
	mixedRole := newRole("rol-mixed", "rol-mixed", identity.ActionCollectionCreate, identity.ActionServerBackup)
	mustCreateRole(t, rs, mixedRole)
	mustCreateGrant(t, rs, newGrant("grt-mixed", mixed, mixedRole.ID, server))

	mustCreateSensitiveGrantOn(t, rs, inNamespace, acme)
	mustCreateSensitiveGrantOn(t, rs, collection, payments)

	// A namespace-wide act-as edge reaches each service principal of the
	// namespace. One of them holds a planted grant on the installation. The
	// authorizer honors no such grant of a principal of a namespace, so the
	// reach drops it too and the group is not protected through the edge. A
	// restored backup can hold such a grant: the suite writes the grant
	// before the principal, so that the store does not refuse it for the
	// namespace of the principal.
	namespaceWide := mustCreateMemberGroup(t, rs, "grp-namespace-wide", "grp-namespace-wide", "prn-outsider")
	nsTokens := newRole("rol-namespace-wide", "rol-namespace-wide", identity.ActionNamespaceManagePrincipalTokens)
	mustCreateRole(t, rs, nsTokens)
	mustCreateGrant(t, rs, newGrant("grt-namespace-wide", namespaceWide, nsTokens.ID, acme))

	botRole := newRole("rol-bot-acme", "rol-bot-acme", identity.ActionServerManagePrincipals)
	mustCreateRole(t, rs, botRole)
	mustCreateGrant(t, rs, newGrant("grt-bot-acme", principalSubject("prn-bot-acme"), botRole.ID, server))

	mustCreateBot(t, rs, "prn-bot-acme", "ci-acme", "acme")

	named := []protectedCase{
		{name: "a group with no grant is not protected", group: none.ID, want: false},
		{name: "an operator grant of a member as a person does not protect its group", group: member.ID, want: false},
		{name: "a read-only data role on the installation does not protect", group: data.ID, want: false},
		{
			name:  "a group that can act as a service principal with a data role is protected",
			group: actAsData.ID,
			want:  true,
		},
		{name: "an operator action on a namespace is not sensitive", group: inNamespace.ID, want: false},
		{name: "an operator action on a collection is not sensitive", group: collection.ID, want: false},
		{name: "a delegation action on a principal of the installation is sensitive", group: ofServer.ID, want: true},
		{
			name:  "a delegation action on a principal of a namespace is not sensitive",
			group: ofNamespace.ID,
			want:  false,
		},
		{name: "an act-as edge reaches the operator action of the service principal", group: actAs.ID, want: true},
		{
			name:  "a namespace-wide act-as edge does not reach a planted installation grant of a namespace principal",
			group: namespaceWide.ID, want: false,
		},
		{name: "an unknown group is not protected", group: "grp-missing", want: false},
	}

	// One row per sensitive action, and one row per read-only server
	// action: a read-only action cannot raise a privilege.
	actions := sensitiveGroupCases(t, rs, server)
	readOnly := readOnlyServerGroupCases(t, rs, server)
	delegating := delegatingGroupCases(t, rs, server, acme)

	dataActions := dataGroupCases(t, rs, server)
	dataRoles, dataCauses := dataRoleGroupCases(t, rs, server, acme)

	cases := make([]protectedCase, 0,
		len(named)+len(actions)+len(readOnly)+len(delegating)+len(dataActions)+len(dataRoles))
	cases = append(cases, named...)
	cases = append(cases, delegating...)
	cases = append(cases, actions...)
	cases = append(cases, readOnly...)
	cases = append(cases, dataActions...)
	cases = append(cases, dataRoles...)

	cfg := reachConfig(rs)

	for i := range cases {
		tc := &cases[i]

		if got := protectedOf(t, cfg, tc.group); got != tc.want {
			t.Errorf("%s: protected of group %q = %t, want %t", tc.name, tc.group, got, tc.want)
		}
	}

	checkProtectedGroups(t, rs, cfg, cases)
	checkProtectionCauses(t, cfg, append(dataCauses, []causeCase{
		{group: none.ID, grant: "", object: "", action: ""},
		{group: data.ID, grant: "", object: "", action: ""},
		{group: mixed.ID, grant: "grt-mixed", object: server.String(), action: identity.ActionServerBackup},
		{group: actAsData.ID, grant: "grt-act-as-data", object: "principal:prn-writer", action: ""},
		{group: ofServer.ID, grant: "grt-principal", object: "principal:prn-deploy", action: ""},
		// The edge grant is itself sensitive on a principal of the
		// installation, and it is the shortest cause.
		{group: actAs.ID, grant: "grt-act-as", object: "principal:prn-other", action: ""},
		{
			group: "grp-delegating-0-server", grant: "grt-grp-delegating-0-server", object: server.String(),
			action: identity.ActionNamespaceManageAccess,
		},
	}...), actions)

	checkGroupProtectedObjects(t, rs, []protectedObjectCase{
		{group: inNamespace.ID, obj: acme}, {group: collection.ID, obj: payments},
	})
	checkGroupProtectedEdges(t, rs, server)
	checkGroupProtectedErrors(t, rs)
	checkProtectedGroupsErrors(t, rs)

	// The delegation grant on a principal of a namespace is live: the object
	// of the grant keeps the group unprotected, not the grant itself.
	bot := groupReachOf(t, rs, ofNamespace.ID)
	holds := targetGives(t, bot, identity.ActionPrincipalManageTokens, identity.PrincipalObject("prn-bot-beta"))

	if !holds {
		t.Errorf("reach of group %q holds %s on %q = %t, want true: the grant is live",
			ofNamespace.ID, identity.ActionPrincipalManageTokens, "principal:prn-bot-beta", holds)
	}
}

// testGroupProtectedUnknownAction checks that a group whose grant holds an
// action that no family classifies fails the protected check closed: the
// check answers an error, never a false flag.
func testGroupProtectedUnknownAction(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	ctx := t.Context()

	mustCreatePerson(t, rs, "prn-member", "member")
	mustCreateMemberGroup(t, rs, "grp-unknown", "grp-unknown", "prn-member")

	unknown := identity.Action("future:read-installation")
	mustCreateRole(t, rs, newRole("rol-unknown", "rol-unknown", unknown))
	mustCreateGrant(t, rs, newGrant(
		"grt-unknown", access.Subject{Kind: access.SubjectGroup, ID: "grp-unknown"}, "rol-unknown",
		identity.ServerObject(),
	))

	protected, err := access.Protected(ctx, reachConfig(rs), "grp-unknown")
	if !errors.Is(err, access.ErrUnknownAction) {
		t.Errorf("protected of a group with an unclassified action = %v, want access.ErrUnknownAction", err)
	}

	if protected {
		t.Error("protected of a group with an unclassified action = true with an error, want false")
	}

	flags, err := access.ProtectedGroups(ctx, reachConfig(rs), []string{"grp-unknown"})
	if !errors.Is(err, access.ErrUnknownAction) || flags != nil {
		t.Errorf("protected groups with an unclassified action = %v, %v; want access.ErrUnknownAction and no flags",
			flags, err)
	}
}

// installationAuthorizer returns an Authorizer over s whose settings port
// answers the reach setting with reaches.
func installationAuthorizer(t *testing.T, s reachStore, reaches bool) *access.Authorizer {
	t.Helper()

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: s, Callers: s, Collections: testCollections(), Units: s, Principals: s,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	return authz.WithSettingsPort(access.FixedSettings(reaches))
}

// subjectCaller returns a signed-in caller with the subject. It is not an
// administrator, and it holds no token of a stored access token.
func subjectCaller(subject string) identity.Principal {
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

// installationCase is one decision that an installation reach case checks.
type installationCase struct {
	name    string
	subject string
	action  identity.Action
	obj     identity.Object
	want    bool
}

// assertInstallationCases checks each decision of cases with authz. A refused
// action is a denial; any other error fails the test.
func assertInstallationCases(t *testing.T, authz *access.Authorizer, cases []installationCase) {
	t.Helper()

	for i := range cases {
		tc := &cases[i]

		got := true

		err := authz.Authorize(t.Context(), subjectCaller(tc.subject), tc.action, tc.obj)
		if err != nil {
			if _, ok := errors.AsType[*identity.DeniedError](err); !ok {
				t.Fatalf("%s: authorize %s on %q: %v", tc.name, tc.action, tc.obj.String(), err)
			}

			got = false
		}

		if got != tc.want {
			t.Errorf("%s: %q may %s on %q = %t, want %t",
				tc.name, tc.subject, tc.action, tc.obj.String(), got, tc.want)
		}
	}
}

// testInstallationReachOff checks that a grant on the installation with a
// role of namespace actions gives no action inside a namespace while the
// setting is false: not on the namespace, a unit, a collection, or a token of a
// principal of the namespace.
func testInstallationReachOff(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	installationCallers(t, rs)
	authz := installationAuthorizer(t, rs, false)

	web, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	acme := identity.NamespaceObject("acme")
	payments := identity.CollectionObject("acme", "payments").WithCollectionID("col-payments")
	bot := identity.PrincipalObject("bot-acme")

	assertInstallationCases(t, authz, []installationCase{
		{name: "namespace", subject: "site", action: identity.ActionNamespaceRead, obj: acme, want: false},
		{name: "unit", subject: "site", action: identity.ActionUnitRead, obj: web, want: false},
		{name: "collection", subject: "site", action: identity.ActionCollectionRead, obj: payments, want: false},
		{
			name: "principal in namespace", subject: "tok", action: identity.ActionPrincipalManageTokens,
			obj: bot, want: false,
		},
	})
}

// testInstallationReachOn checks that the same grants on the installation give
// their actions inside a namespace while the setting is true.
func testInstallationReachOn(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	installationCallers(t, rs)
	authz := installationAuthorizer(t, rs, true)

	web, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	acme := identity.NamespaceObject("acme")
	bot := identity.PrincipalObject("bot-acme")

	assertInstallationCases(t, authz, []installationCase{
		{name: "namespace", subject: "site", action: identity.ActionNamespaceRead, obj: acme, want: true},
		{name: "unit", subject: "site", action: identity.ActionUnitRead, obj: web, want: true},
		{
			name: "principal in namespace", subject: "tok", action: identity.ActionPrincipalManageTokens,
			obj: bot, want: true,
		},
	})
}

// testInstallationReachOperators checks that the operator actions of a grant on
// the installation stay on the installation while the setting is false: the
// operator action on the installation and the token of a principal of the
// installation.
func testInstallationReachOperators(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	installationCallers(t, rs)
	mustCreatePerson(t, rs, "prn-ops", "ops")
	mustCreateGrant(t, rs, newGrant("grt-ops", principalSubject("prn-ops"), access.RoleInstallationOperator,
		identity.ServerObject()))
	authz := installationAuthorizer(t, rs, false)

	site := identity.PrincipalObject("prn-site")

	assertInstallationCases(t, authz, []installationCase{
		{
			name: "operator action on the installation", subject: "ops", action: identity.ActionServerBackup,
			obj: identity.ServerObject(), want: true,
		},
		{
			name: "token of an installation principal", subject: "tok", action: identity.ActionPrincipalManageTokens,
			obj: site, want: true,
		},
	})
}

// testInstallationReachNamespaceGrant checks that a grant on a namespace still
// gives its actions inside that namespace while the setting is false, and that
// it gives none on another namespace.
func testInstallationReachNamespaceGrant(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	mustCreatePerson(t, rs, "prn-ns", "ns")
	mustCreateGrant(t, rs, newGrant("grt-ns", principalSubject("prn-ns"), access.RoleViewer,
		identity.NamespaceObject("acme")))

	web, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	other, err := identity.UnitObject("pulumi", "beta", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	authz := installationAuthorizer(t, rs, false)
	acme := identity.NamespaceObject("acme")

	assertInstallationCases(t, authz, []installationCase{
		{name: "unit of the namespace", subject: "ns", action: identity.ActionUnitRead, obj: web, want: true},
		{name: "namespace", subject: "ns", action: identity.ActionNamespaceRead, obj: acme, want: true},
		{name: "unit of another namespace", subject: "ns", action: identity.ActionUnitRead, obj: other, want: false},
	})
}

// installationCallers stores the callers of the installation cases: a
// person with a viewer grant on the installation, a token manager of the
// installation, and a service principal of the namespace acme.
func installationCallers(t *testing.T, rs reachStore) {
	t.Helper()

	mustCreatePerson(t, rs, "prn-site", "site")
	mustCreateGrant(t, rs, newGrant("grt-site", principalSubject("prn-site"), access.RoleViewer,
		identity.ServerObject()))
	mustCreatePerson(t, rs, "prn-tok", "tok")
	mustCreateGrant(t, rs, newGrant("grt-tok", principalSubject("prn-tok"), access.RoleTokenManager,
		identity.ServerObject()))
	mustCreateBot(t, rs, "bot-acme", "bot-acme", "acme")
}

// testReachConfigPorts checks that ReachOf, GroupTargetReachOf and Protected
// refuse a config that lacks a required port, one port at a time.
func testReachConfigPorts(t *testing.T, s access.Store) {
	t.Helper()

	rs := reachStores(t, s)
	full := reachConfig(rs)

	cases := []struct {
		name string
		cfg  access.ReachConfig
	}{
		{
			name: "settings",
			cfg: access.ReachConfig{
				Grants: full.Grants, Roles: full.Roles, Callers: full.Callers, Principals: full.Principals,
				Collections: full.Collections, Units: full.Units, Settings: nil,
				Now: nil,
			},
		},
		{
			name: "grants",
			cfg: access.ReachConfig{
				Grants: nil, Roles: full.Roles, Callers: full.Callers, Principals: full.Principals,
				Collections: full.Collections, Units: full.Units, Settings: full.Settings,
				Now: nil,
			},
		},
		{
			name: "roles",
			cfg: access.ReachConfig{
				Grants: full.Grants, Roles: nil, Callers: full.Callers, Principals: full.Principals,
				Collections: full.Collections, Units: full.Units, Settings: full.Settings,
				Now: nil,
			},
		},
		{
			name: "callers",
			cfg: access.ReachConfig{
				Grants: full.Grants, Roles: full.Roles, Callers: nil, Principals: full.Principals,
				Collections: full.Collections, Units: full.Units, Settings: full.Settings,
				Now: nil,
			},
		},
		{
			name: "principals",
			cfg: access.ReachConfig{
				Grants: full.Grants, Roles: full.Roles, Callers: full.Callers, Principals: nil,
				Collections: full.Collections, Units: full.Units, Settings: full.Settings,
				Now: nil,
			},
		},
	}

	for i := range cases {
		tc := &cases[i]

		if _, err := access.ReachOf(t.Context(), tc.cfg, "prn-member"); !errors.Is(err, access.ErrMissingDependency) {
			t.Errorf("reach of a config without %s = %v, want access.ErrMissingDependency", tc.name, err)
		}

		_, err := access.GroupTargetReachOf(t.Context(), tc.cfg, "grp-none")
		if !errors.Is(err, access.ErrMissingDependency) {
			t.Errorf("group reach of a config without %s = %v, want access.ErrMissingDependency", tc.name, err)
		}

		protected, err := access.Protected(t.Context(), tc.cfg, "grp-none")
		if !errors.Is(err, access.ErrMissingDependency) {
			t.Errorf("protected of a config without %s = %v, want access.ErrMissingDependency", tc.name, err)
		}

		flags, err := access.ProtectedGroups(t.Context(), tc.cfg, []string{"grp-none"})
		if !errors.Is(err, access.ErrMissingDependency) || flags != nil {
			t.Errorf("protected groups of a config without %s = %v, %v; want access.ErrMissingDependency",
				tc.name, flags, err)
		}

		if protected {
			t.Errorf("protected of a config without %s = true with an error, want false", tc.name)
		}
	}
}
