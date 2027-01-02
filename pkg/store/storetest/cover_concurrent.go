package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// CoverConcurrentStore is what the cover concurrent suite wires: the
// principals, the roles and grants, the namespaces, the audit log and the
// access store. Both SQL stores meet it.
type CoverConcurrentStore interface {
	coverUnitStore
	principal.Store
	access.Store
	access.Callers
	access.Units
	audit.ServerStore
}

// coverUnitStore is the part of the store that the cases of the writers of
// collections and of the lifecycle of a unit use. It holds the namespaces,
// the collections, the stacks, the workspaces and the audit log.
type coverUnitStore interface {
	GateStore
	stack.DeletedStore
	stack.PlacedStore
	workspace.PlacedStore
	inventory.DeletedReader
}

// ServerLockHolder is a store that can hold, on a second connection, the lock
// that every writer of a reach input takes: on PostgreSQL the advisory lock of
// the scope @server, on SQLite the write lock of the database file.
type ServerLockHolder interface {
	// HoldServerLock takes the lock and returns the function that releases
	// it. The release runs at the cleanup of t too, and a second call does
	// nothing.
	HoldServerLock(t *testing.T) func()
}

// CoverConcurrentFactory returns a fresh, empty store for one subtest.
type CoverConcurrentFactory func(t *testing.T) CoverConcurrentStore

// lockWait is the deadline of a writer while a second connection holds the
// lock. A writer that does not wait for the lock ends long before it.
const lockWait = 250 * time.Millisecond

// RunCoverConcurrent runs the suite of concurrent cover checks over the
// stores. It tests that the cover check in the write transaction refuses a
// grant or member add when a concurrent revoke removes the cover, and that
// every writer of a reach input takes the advisory lock of the scope @server.
func RunCoverConcurrent(t *testing.T, newStore CoverConcurrentFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, c *coverConcurrent)
		name string
	}{
		{
			name: "disabled target gains an uncovered grant",
			test: testDisabledTargetGainsGrant,
		},
		{
			name: "disabled target gains an uncovered role through a group",
			test: testDisabledTargetGainsGroupReach,
		},
		{
			name: "a covered grant on a disabled target is stored",
			test: testDisabledTargetCovered,
		},
		{
			name: "a member add counts the reach of a disabled target",
			test: testMemberAddDisabledTarget,
		},
		{
			name: "the write of a member add alone counts the reach of a disabled target",
			test: testMemberWriteDisabledTarget,
		},
		{
			name: "the write alone counts a disabled principal in a chain",
			test: testWriteDisabledChain,
		},
		{
			name: "disabled granter loses authority",
			test: testDisabledGranter,
		},
		{
			name: "a concurrent revoke removes cover from a grant",
			test: testGrantCoverChangeBetweenChecksDirect,
		},
		{
			name: "a concurrent revoke removes cover from a group grant",
			test: testGrantCoverChangeBetweenChecksGroup,
		},
		{
			name: "a concurrent revoke removes cover from a member add",
			test: testMemberAddCoverChangeBetweenChecks,
		},
		{
			name: "a writer of a reach input waits for the lock of the scope @server",
			test: testReachInputWriterWaitsForServerLock,
		},
		{
			name: "the audit entry of DeleteCollection keeps its changes",
			test: testDeleteCollectionAuditEntryPreserved,
		},
		{
			name: "the audit entry of RestoreStack keeps its object ID and object",
			test: testRestoreStackAuditEntryPreserved,
		},
		{
			name: "the audit entry of RestoreWorkspace keeps its object ID and object",
			test: testRestoreWorkspaceAuditEntryPreserved,
		},
		{
			name: "the audit entry of a unit purge keeps its object ID and changes",
			test: testPurgeUnitAuditEntryPreserved,
		},
		{name: "the trust state of a group counts the members of an identity provider", test: testGroupTrustState},
		{name: "a grant and its trust decision commit together", test: testGrantWithTrust},
		{name: "a refused grant writes no trust decision", test: testGrantWithTrustRefused},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newCoverConcurrent(t, newStore(t)))
		})
	}
}

// coverConcurrent is one store with the services of the server over it.
type coverConcurrent struct {
	st         CoverConcurrentStore
	access     *access.Service
	principals *principal.Service
	ns         namespace.Namespace
}

func newCoverConcurrent(t *testing.T, st CoverConcurrentStore) *coverConcurrent {
	t.Helper()

	accessSvc, principalsSvc := coverServices(t, st)

	c := &coverConcurrent{st: st, access: accessSvc, principals: principalsSvc, ns: namespace.Namespace{
		ID:        namespace.NewID(),
		CreatedAt: now(), Name: "acme", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}}
	c.setupNamespace(t)

	return c
}

// coverServices returns the access and the principal services of the server
// over st.
func coverServices(t *testing.T, st CoverConcurrentStore) (*access.Service, *principal.Service) {
	t.Helper()

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	accessSvc, err := access.NewService(access.ServiceConfig{
		Store:      st,
		Directory:  st,
		Namespaces: st,
		Authorizer: authz,
		Reach: access.ReachConfig{
			Grants:      st,
			Roles:       st,
			Callers:     st,
			Principals:  st,
			Collections: nil,
			Units:       st,
			Settings:    access.FixedSettings(true),
			Now:         nil,
		},
		Now:             nil,
		NewID:           nil,
		BootstrapAdmins: []string{"admin"},
		Settings:        nil,
		LimitGroups:     nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	principalsSvc, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: st, Guard: accessSvc, GroupReach: accessSvc, Namespaces: st, Tokens: accessSvc,
		Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	return accessSvc, principalsSvc
}

// racingCoverStore commits race just before each grant write and member
// add: a write of another request that commits after the checks of the
// services read, and before the write of the store starts. race runs once.
type racingCoverStore struct {
	CoverConcurrentStore

	race func()
	done bool
}

func (r *racingCoverStore) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	r.runRace()

	return r.CoverConcurrentStore.CreateGrant(ctx, g, fence, e, check)
}

func (r *racingCoverStore) AddMember(
	ctx context.Context, m principal.Membership, e audit.Entry, check principal.MemberCheck, more principal.MemberAudit,
) error {
	r.runRace()

	return r.CoverConcurrentStore.AddMember(ctx, m, e, check, more)
}

func (r *racingCoverStore) runRace() {
	if r.done {
		return
	}

	r.done = true
	r.race()
}

// racing returns the services of the server over the store of c, with race
// committed after their checks and before the write of the store.
func (c *coverConcurrent) racing(t *testing.T, race func()) (*access.Service, *principal.Service) {
	t.Helper()

	return coverServices(t, &racingCoverStore{CoverConcurrentStore: c.st, race: race, done: false})
}

func (c *coverConcurrent) setupNamespace(t *testing.T) {
	t.Helper()
	if err := c.st.CreateNamespace(t.Context(), c.ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
}

func (c *coverConcurrent) bootstrap() identity.Principal {
	return identity.Principal{
		Subject:                "admin",
		DisplayName:            "",
		Admin:                  true,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Kind:                   identity.KindPerson,
		Credential:             "",
		JobID:                  "",
	}
}

func (c *coverConcurrent) principalOf(t *testing.T, subject string, kind principal.Kind) principal.Principal {
	t.Helper()
	p, err := c.principals.CreatePrincipal(t.Context(), ServerChange(now(), "principal:"+subject), principal.Input{
		Subject: subject, DisplayName: "", Kind: kind,
	})
	if err != nil {
		t.Fatalf("create principal %q: %v", subject, err)
	}
	return p
}

func (c *coverConcurrent) servicePrincipalOf(t *testing.T, subject string) principal.Principal {
	t.Helper()
	return c.principalOf(t, subject, principal.KindService)
}

func (c *coverConcurrent) personOf(t *testing.T, subject string) principal.Principal {
	t.Helper()
	return c.principalOf(t, subject, principal.KindPerson)
}

func (c *coverConcurrent) groupOf(t *testing.T, name string) principal.Group {
	t.Helper()
	g, err := c.principals.CreateGroup(t.Context(), ServerChange(now(), "group:"+name),
		principal.GroupInput{Name: name, Description: ""})
	if err != nil {
		t.Fatalf("create group %q: %v", name, err)
	}
	return g
}

func (c *coverConcurrent) mustGrant(
	t *testing.T,
	caller identity.Principal,
	subject principal.Principal,
	role string,
	object identity.Object,
) access.Grant {
	t.Helper()
	ctx := t.Context()
	g, err := c.access.Grant(ctx, ServerChange(now(), object.String()), caller, access.GrantInput{
		ExpiresAt: nil,
		Object:    object, Role: role, Subject: access.Subject{Kind: access.SubjectPrincipal, ID: subject.ID},
	})
	if err != nil {
		t.Fatalf("grant %s on %s to %s: %v", role, object.String(), subject.ID, err)
	}
	return g
}

func (c *coverConcurrent) mustGrantToGroup(
	t *testing.T,
	caller identity.Principal,
	group principal.Group,
	role string,
	object identity.Object,
) access.Grant {
	t.Helper()
	ctx := t.Context()
	g, err := c.access.Grant(ctx, ServerChange(now(), object.String()), caller, access.GrantInput{
		ExpiresAt: nil,
		Object:    object, Role: role, Subject: access.Subject{Kind: access.SubjectGroup, ID: group.ID},
	})
	if err != nil {
		t.Fatalf("grant %s on %s to group %s: %v", role, object.String(), group.ID, err)
	}
	return g
}

func (c *coverConcurrent) revokeGrant(t *testing.T, grant access.Grant) {
	t.Helper()
	ctx := t.Context()
	fence, e := GrantWrite(t, c.st, grant.Object, now(), "grant:revoked")
	if err := c.st.RevokeGrant(ctx, grant.ID, fence, e, nil); err != nil {
		t.Fatalf("revoke grant %s: %v", grant.ID, err)
	}
}

// upgradeRace returns the race of the cases: it revokes the viewer grant of
// the service principal svc and grants it the operator role on the server.
// After it, the account administrator no longer covers the reach of svc.
func (c *coverConcurrent) upgradeRace(t *testing.T, svc principal.Principal, viewer access.Grant) func() {
	t.Helper()

	return func() {
		c.revokeGrant(t, viewer)
		c.mustGrant(t, c.bootstrap(), svc, access.RoleInstallationOperator, identity.ServerObject())
	}
}

// isMember reports whether the principal is a member of the group.
func (c *coverConcurrent) isMember(t *testing.T, groupID, principalID string) bool {
	t.Helper()

	member, err := c.memberOf(t.Context(), groupID, principalID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}

	return member
}

// memberOf reports whether the principal is a member of the group.
func (c *coverConcurrent) memberOf(ctx context.Context, groupID, principalID string) (bool, error) {
	members, _, err := c.st.ListMembers(ctx, groupID, principal.Query{
		After: "", Low: "", High: "", Limit: principal.MaxLimit + 1, InstallationOnly: false,
	})
	if err != nil {
		return false, fmt.Errorf("list members: %w", err)
	}

	for i := range members {
		if members[i].PrincipalID == principalID {
			return true, nil
		}
	}

	return false, nil
}

// assertNoGrantOn fails t when subject holds a grant on obj.
func (c *coverConcurrent) assertNoGrantOn(t *testing.T, subject access.Subject, obj identity.Object) {
	t.Helper()

	got, err := c.st.GrantsOn(t.Context(), []access.Subject{subject}, []identity.Object{obj})
	if err != nil {
		t.Fatalf("grants on %q: %v", obj.String(), err)
	}

	if len(got) != 0 {
		t.Fatalf("grants of %s on %q = %+v, want none", subject.String(), obj.String(), got)
	}
}

func (c *coverConcurrent) signedIn(p principal.Principal) identity.Principal {
	return identity.Principal{
		Subject:                p.Subject,
		DisplayName:            p.DisplayName,
		Admin:                  false,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Kind:                   identity.KindPerson,
		Credential:             "",
		JobID:                  "",
	}
}

// testGrantCoverChangeBetweenChecksDirect tests that a revoke that commits
// after the checks of the service and before the write of a direct grant
// refuses the grant: the check in the write transaction reads the new reach.
// The store writes no entry for the refused grant: the check error aborts
// the write transaction, so the entry rolls back with it. The service writes
// none either. The HTTP route writes the denied and failure entries in its
// own write; TestEscalationRefusalIsAudited and
// TestGrantChangesWriteAuditEntries cover those entries.
func testGrantCoverChangeBetweenChecksDirect(t *testing.T, c *coverConcurrent) {
	t.Helper()

	acct := c.personOf(t, "acct@example.com")
	bob := c.personOf(t, "bob@example.com")
	svc := c.servicePrincipalOf(t, "svc-race")

	c.mustGrant(t, c.bootstrap(), acct, access.RoleAccountAdministrator, identity.ServerObject())
	viewer := c.mustGrant(t, c.bootstrap(), svc, access.RoleViewer, identity.ServerObject())

	racingAccess, _ := c.racing(t, c.upgradeRace(t, svc, viewer))

	subject := access.Subject{Kind: access.SubjectPrincipal, ID: bob.ID}
	object := identity.PrincipalObject(svc.ID)

	_, err := racingAccess.Grant(t.Context(), ServerChange(now(), object.String()), c.signedIn(acct), access.GrantInput{
		ExpiresAt: nil,
		Object:    object, Role: access.RoleTokenManager, Subject: subject,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant after a racing reach change: err = %v, want ErrEscalation", err)
	}

	c.assertNoGrantOn(t, subject, object)
}

// testGrantCoverChangeBetweenChecksGroup tests that a revoke that commits
// after the checks of the service and before the write of a group grant
// refuses the grant. The store writes no entry for the refused grant: the
// check error aborts the write transaction, so the entry rolls back with it.
// The service writes none either. The HTTP route writes the denied and
// failure entries in its own write; TestEscalationRefusalIsAudited and
// TestGrantChangesWriteAuditEntries cover those entries.
func testGrantCoverChangeBetweenChecksGroup(t *testing.T, c *coverConcurrent) {
	t.Helper()

	acct := c.personOf(t, "acct@example.com")
	svc := c.servicePrincipalOf(t, "svc-race")

	c.mustGrant(t, c.bootstrap(), acct, access.RoleAccountAdministrator, identity.ServerObject())
	viewer := c.mustGrant(t, c.bootstrap(), svc, access.RoleViewer, identity.ServerObject())

	group := c.groupOf(t, "holders")

	racingAccess, _ := c.racing(t, c.upgradeRace(t, svc, viewer))

	subject := access.Subject{Kind: access.SubjectGroup, ID: group.ID}
	object := identity.PrincipalObject(svc.ID)

	_, err := racingAccess.Grant(t.Context(), ServerChange(now(), object.String()), c.signedIn(acct), access.GrantInput{
		ExpiresAt: nil,
		Object:    object, Role: access.RoleTokenManager, Subject: subject,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("group grant after a racing reach change: err = %v, want ErrEscalation", err)
	}

	c.assertNoGrantOn(t, subject, object)
}

// testMemberAddCoverChangeBetweenChecks tests that a revoke that commits
// after the check of the service and before the write of a member add
// refuses the add and stores no membership. The store writes no entry for
// the refused add: the check error aborts the write transaction, so the
// entry rolls back with it. The service writes none either. The HTTP route
// writes one failure entry in its own write;
// TestMemberAddRefusedInWriteWritesFailureEntry covers that entry.
func testMemberAddCoverChangeBetweenChecks(t *testing.T, c *coverConcurrent) {
	t.Helper()

	acct := c.personOf(t, "acct@example.com")
	dave := c.personOf(t, "dave@example.com")
	svc := c.servicePrincipalOf(t, "svc-race")

	c.mustGrant(t, c.bootstrap(), acct, access.RoleAccountAdministrator, identity.ServerObject())
	viewer := c.mustGrant(t, c.bootstrap(), svc, access.RoleViewer, identity.ServerObject())

	ops := c.groupOf(t, "operators")
	c.mustGrantToGroup(t, c.bootstrap(), ops, access.RoleTokenManager, identity.PrincipalObject(svc.ID))

	_, racingPrincipals := c.racing(t, c.upgradeRace(t, svc, viewer))

	_, err := racingPrincipals.AddMember(
		t.Context(), ServerChange(now(), "group:"+ops.ID), c.signedIn(acct), ops.ID, dave.ID,
	)
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("member add after a racing reach change: err = %v, want ErrEscalation", err)
	}

	if c.isMember(t, ops.ID, dave.ID) {
		t.Fatal("the refused member add stored a membership")
	}
}

// lockedWriter is one writer of a reach input in the lock-wait case. write
// runs the writer. unchanged reports whether the store still holds the state
// from before the write, and answers an error when it cannot read it.
type lockedWriter struct {
	write     func(ctx context.Context) error
	unchanged func(ctx context.Context) (bool, error)
	name      string
}

// lockWaitState is what the writers of the lock-wait case act on. The setup
// stores it before the lock is held.
type lockWaitState struct {
	grant        access.Grant
	person       principal.Principal
	group        principal.Group
	nsPrincipal  principal.Principal
	blue         collection.Collection
	doomed       collection.Collection
	live         stack.Stack
	gone         stack.Stack
	goneSpace    workspace.Workspace
	fence        namespace.Fence
	allowMembers principal.MemberCheck
}

// setupLockWait stores the rows that the writers of the lock-wait case
// change: a person with a grant, a group, a principal of the namespace, two
// collections, a live stack, a deleted stack and a deleted workspace.
func (c *coverConcurrent) setupLockWait(t *testing.T) lockWaitState {
	t.Helper()

	ctx := t.Context()
	fence := c.ns.Fence()
	person := c.personOf(t, "lock@example.com")
	group := c.groupOf(t, "lockers")

	s := lockWaitState{
		grant:        c.mustGrant(t, c.bootstrap(), person, access.RoleViewer, identity.NamespaceObject(c.ns.Name)),
		person:       person,
		group:        group,
		nsPrincipal:  coverNamespacePrincipal("prn-lock-ns", "ci-lock", c.ns.Name),
		blue:         coverCollection("col-lock-blue", c.ns.Name, "blue"),
		doomed:       coverCollection("col-lock-doomed", c.ns.Name, "doomed"),
		live:         newStack(c.ns.Name, "web", "prod"),
		gone:         newStack(c.ns.Name, "web", "gone"),
		goneSpace:    newTestWorkspace(c.ns, mustWorkspaceName(t, "gone")),
		fence:        fence,
		allowMembers: func(_ context.Context, _ principal.GroupReads) error { return nil },
	}

	err := c.st.CreateNamespacePrincipal(ctx, s.nsPrincipal, fence, gateEntry(c.ns.Name, "principal:create"))
	if err != nil {
		t.Fatalf("create the principal of the namespace: %v", err)
	}

	cols := []collection.Collection{s.blue, s.doomed}
	for i := range cols {
		if err = c.st.CreateCollection(ctx, cols[i], fence, gateEntry(c.ns.Name, "collection:create")); err != nil {
			t.Fatalf("create collection %s: %v", cols[i].Ref.Name, err)
		}
	}

	stacks := []stack.Stack{s.live, s.gone}
	for i := range stacks {
		if err = c.st.CreateStack(ctx, stacks[i], fence); err != nil {
			t.Fatalf("create stack %s: %v", stacks[i].Ref, err)
		}
	}

	err = c.st.DeleteStack(ctx, s.gone.Ref, fence, stack.EmptyGuard(), inventory.Deletion{
		Entry: deleteEntry(c.ns.Name), PurgeAfter: purgeAt(),
	})
	if err != nil {
		t.Fatalf("delete stack: %v", err)
	}

	if err = c.st.CreateWorkspace(ctx, s.goneSpace, fence); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	err = workspacetest.ForceDelete(ctx, c.st, s.goneSpace.Ref, fence, inventory.Deletion{
		Entry: workspaceDeleteEntry(c.ns.Name), PurgeAfter: purgeAt(),
	})
	if err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	return s
}

// coverNamespacePrincipal returns a service principal of the namespace ns.
func coverNamespacePrincipal(id, subject string, ns namespace.Name) principal.Principal {
	return principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{},
		ID: id, Subject: subject, DisplayName: subject, Kind: principal.KindService,
		Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: false,
	})
}

// coverCollection returns the collection name of ns with the stable ID id.
func coverCollection(id string, ns namespace.Name, name collection.Name) collection.Collection {
	return collection.Collection{CreatedAt: now(), ID: id, Ref: collection.Ref{Namespace: ns, Name: name}}
}

// lockWriters returns the writers of grants, roles, memberships, principals,
// groups, collections and placements, each with the check that it changed
// nothing.
func (c *coverConcurrent) lockWriters(s *lockWaitState) []lockedWriter {
	return append(c.accessLockWriters(s), c.unitLockWriters(s)...)
}

// accessLockWriters returns the writers of grants, roles, memberships,
// principals and groups.
func (c *coverConcurrent) accessLockWriters(s *lockWaitState) []lockedWriter {
	ns := c.ns.Name
	newGrant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: now(), Condition: nil, Object: identity.NamespaceObject(ns), ID: "grt-lock-new",
		Role: access.RoleViewer, CreatedBy: "admin", Subject: access.Subject{Kind: access.SubjectGroup, ID: s.group.ID},
	}
	role := access.Role{
		CreatedAt: now(), UpdatedAt: now(), ID: "rol-lock", Name: "locker", Description: "",
		Actions: []identity.Action{identity.ActionUnitRead}, BuiltIn: false,
	}
	newPrincipal := coverNamespacePrincipal("prn-lock-new", "ci-lock-new", "")
	newPrincipal.Kind = principal.KindPerson
	newGroup := principal.Group{
		CreatedAt: now(), UpdatedAt: now(), ID: "grp-lock-new", Name: "lock-new", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	nsNew := coverNamespacePrincipal("prn-lock-ns-new", "ci-lock-new", ns)
	renamed := s.nsPrincipal
	renamed.DisplayName = "renamed"

	return []lockedWriter{
		{
			name: "CreateGrant",
			write: func(ctx context.Context) error {
				return c.st.CreateGrant(ctx, newGrant, s.fence, gateEntry(ns, "grant:create"), nil)
			},
			unchanged: missing(c.grantRead(newGrant.ID)),
		},
		{
			name: "RevokeGrant",
			write: func(ctx context.Context) error {
				return c.st.RevokeGrant(ctx, s.grant.ID, s.fence, gateEntry(ns, "grant:revoke"), nil)
			},
			unchanged: present(c.grantRead(s.grant.ID)),
		},
		{
			name: "CreateRole",
			write: func(ctx context.Context) error {
				return c.st.CreateRole(ctx, role, ServerChange(now(), "role:"+role.ID))
			},
			unchanged: missing(func(ctx context.Context) error {
				_, err := c.st.GetRole(ctx, role.ID)

				return err
			}),
		},
		{
			name: "AddMember",
			write: func(ctx context.Context) error {
				m := principal.Membership{
					AddedAt: now(), SuspendedAt: time.Time{}, GroupID: s.group.ID, PrincipalID: s.person.ID,
					Source: "", SourceID: "", State: "", Pinned: false,
				}

				return c.st.AddMember(ctx, m, ServerChange(now(), "group:"+s.group.ID), s.allowMembers, nil)
			},
			unchanged: func(ctx context.Context) (bool, error) {
				member, err := c.memberOf(ctx, s.group.ID, s.person.ID)

				return !member, err
			},
		},
		{
			name: "CreatePrincipal",
			write: func(ctx context.Context) error {
				return c.st.CreatePrincipal(ctx, newPrincipal, ServerChange(now(), "principal:"+newPrincipal.ID))
			},
			unchanged: missing(c.principalRead(newPrincipal.ID)),
		},
		{
			name: "CreateGroup",
			write: func(ctx context.Context) error {
				return c.st.CreateGroup(ctx, newGroup, ServerChange(now(), "group:"+newGroup.ID))
			},
			unchanged: missing(func(ctx context.Context) error {
				_, err := c.st.GetGroup(ctx, newGroup.ID)

				return err
			}),
		},
		{
			name: "CreateNamespacePrincipal",
			write: func(ctx context.Context) error {
				return c.st.CreateNamespacePrincipal(ctx, nsNew, s.fence, gateEntry(ns, "principal:create"))
			},
			unchanged: missing(c.principalRead(nsNew.ID)),
		},
		{
			name: "UpdateNamespacePrincipal",
			write: func(ctx context.Context) error {
				return c.st.UpdateNamespacePrincipal(ctx, renamed, s.fence, gateEntry(ns, "principal:update"))
			},
			unchanged: func(ctx context.Context) (bool, error) {
				got, err := c.st.GetPrincipal(ctx, s.nsPrincipal.ID)
				if err != nil {
					return false, fmt.Errorf("get the principal of the namespace: %w", err)
				}

				return got.DisplayName == s.nsPrincipal.DisplayName, nil
			},
		},
		{
			name: "DeleteNamespacePrincipal",
			write: func(ctx context.Context) error {
				return c.st.DeleteNamespacePrincipal(ctx, s.nsPrincipal.ID, s.fence, gateEntry(ns, "principal:delete"))
			},
			unchanged: present(c.principalRead(s.nsPrincipal.ID)),
		},
	}
}

// unitLockWriters returns the writers of collections, placements and the
// lifecycle of units.
func (c *coverConcurrent) unitLockWriters(s *lockWaitState) []lockedWriter {
	ns := c.ns.Name
	created := coverCollection("col-lock-new", ns, "fresh")
	move := collection.Move{
		Unit: collection.UnitRef{Namespace: ns, Tool: "pulumi", Name: "web/prod"},
		From: "", To: s.blue.Ref, ToID: s.blue.ID, EndsLock: false,
	}
	placedStack := newStack(ns, "web", "placed")
	placedSpace := newTestWorkspace(c.ns, "placed")

	return []lockedWriter{
		{
			name: "CreateCollection",
			write: func(ctx context.Context) error {
				return c.st.CreateCollection(ctx, created, s.fence, gateEntry(ns, "collection:create"))
			},
			unchanged: missing(c.collectionRead(created.Ref)),
		},
		{
			name: "DeleteCollection",
			write: func(ctx context.Context) error {
				return c.st.DeleteCollection(ctx, s.doomed.Ref, s.fence, gateEntry(ns, "collection:delete"))
			},
			unchanged: present(c.collectionRead(s.doomed.Ref)),
		},
		{
			name: "SetUnitCollection",
			write: func(ctx context.Context) error {
				return c.st.SetUnitCollection(ctx, move, s.fence, gateEntry(ns, "unit:move"))
			},
			unchanged: func(ctx context.Context) (bool, error) {
				_, err := c.st.UnitCollection(ctx, move.Unit, "")
				if errors.Is(err, collection.ErrNoCollection) {
					return true, nil
				}

				return false, err
			},
		},
		{
			name: "CreateStackPlaced",
			write: func(ctx context.Context) error {
				p := stack.Placement{
					Collection: s.blue.Ref, CollectionID: s.blue.ID, Entry: renameEntry(ns, placedStack.Ref),
				}

				return c.st.CreateStackPlaced(ctx, placedStack, p, s.fence)
			},
			unchanged: missing(c.stackRead(placedStack.Ref)),
		},
		{
			name: "CreateWorkspacePlaced",
			write: func(ctx context.Context) error {
				p := workspace.Placement{
					Collection: s.blue.Ref, CollectionID: s.blue.ID, Entry: gateEntry(ns, "unit:create"),
				}

				return c.st.CreateWorkspacePlaced(ctx, placedSpace, p, s.fence)
			},
			unchanged: missing(c.workspaceRead(placedSpace.Ref)),
		},
		{
			name: "RestoreStack",
			write: func(ctx context.Context) error {
				_, err := c.st.RestoreStack(ctx, s.gone.ID, "", s.fence, lifecycleEntry(ns, "unit:restore"))

				return err
			},
			unchanged: missing(c.stackRead(s.gone.Ref)),
		},
		{
			name: "PurgeStack",
			write: func(ctx context.Context) error {
				return c.st.PurgeStack(ctx, s.gone.ID, s.fence, time.Time{}, lifecycleEntry(ns, "unit:purge"))
			},
			unchanged: present(c.deletedRead("pulumi", s.gone.ID.String())),
		},
		{
			name: "RestoreWorkspace",
			write: func(ctx context.Context) error {
				_, err := c.st.RestoreWorkspace(ctx, s.goneSpace.ID, "", s.fence, lifecycleEntry(ns, "unit:restore"))

				return err
			},
			unchanged: missing(c.workspaceRead(s.goneSpace.Ref)),
		},
		{
			name: "PurgeWorkspace",
			write: func(ctx context.Context) error {
				return c.st.PurgeWorkspace(ctx, s.goneSpace.ID, s.fence, time.Time{}, lifecycleEntry(ns, "unit:purge"))
			},
			unchanged: present(c.deletedRead("opentofu", s.goneSpace.ID.String())),
		},
	}
}

func (c *coverConcurrent) grantRead(id string) func(ctx context.Context) error {
	return func(ctx context.Context) error { _, err := c.st.GetGrant(ctx, id); return err }
}

func (c *coverConcurrent) principalRead(id string) func(ctx context.Context) error {
	return func(ctx context.Context) error { _, err := c.st.GetPrincipal(ctx, id); return err }
}

func (c *coverConcurrent) collectionRead(ref collection.Ref) func(ctx context.Context) error {
	return func(ctx context.Context) error { _, err := c.st.GetCollection(ctx, ref); return err }
}

func (c *coverConcurrent) stackRead(ref stack.Ref) func(ctx context.Context) error {
	return func(ctx context.Context) error { _, err := c.st.GetStack(ctx, ref); return err }
}

func (c *coverConcurrent) workspaceRead(ref workspace.Ref) func(ctx context.Context) error {
	return func(ctx context.Context) error { _, err := c.st.GetWorkspace(ctx, ref); return err }
}

func (c *coverConcurrent) deletedRead(tool, id string) func(ctx context.Context) error {
	return func(ctx context.Context) error { _, err := c.st.GetDeletedUnit(ctx, c.ns.Name, tool, id); return err }
}

// present returns a check that read finds its row. An error other than a
// not-found error is an error of the check.
func present(read func(ctx context.Context) error) func(ctx context.Context) (bool, error) {
	isMissing := missing(read)

	return func(ctx context.Context) (bool, error) {
		gone, err := isMissing(ctx)

		return !gone && err == nil, err
	}
}

// missing returns a check that read answers a not-found error. Another error
// is an error of the check.
func missing(read func(ctx context.Context) error) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		err := read(ctx)
		if err == nil {
			return false, nil
		}

		for _, notFound := range []error{
			access.ErrNotFound, principal.ErrNotFound, collection.ErrNotFound,
			stack.ErrNotFound, workspace.ErrNotFound, inventory.ErrNotFound,
		} {
			if errors.Is(err, notFound) {
				return true, nil
			}
		}

		return false, fmt.Errorf("read after the write: %w", err)
	}
}

// testReachInputWriterWaitsForServerLock holds the lock of the scope @server
// on a second connection and runs each writer of a reach input with a short
// deadline: each one waits for the lock, ends with the error of its deadline
// and changes nothing. A writer that does not take the lock ends without an
// error and fails the case.
func testReachInputWriterWaitsForServerLock(t *testing.T, c *coverConcurrent) {
	t.Helper()

	holder, ok := c.st.(ServerLockHolder)
	if !ok {
		t.Fatal("the store cannot hold the lock of the scope @server on a second connection")
	}

	s := c.setupLockWait(t)

	for _, w := range c.lockWriters(&s) {
		release := holder.HoldServerLock(t)

		ctx, cancel := context.WithTimeout(t.Context(), lockWait)
		err := w.write(ctx)

		cancel()
		release()

		// SQLite ends a wait for its write lock with namespace.ErrUnavailable
		// when the deadline ends it; PostgreSQL ends it with the error of the
		// deadline.
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, namespace.ErrUnavailable) {
			t.Fatalf("%s while the lock is held: err = %v, want the error of the deadline", w.name, err)
		}

		unchanged, readErr := w.unchanged(t.Context())
		if readErr != nil {
			t.Fatalf("%s while the lock is held: %v", w.name, readErr)
		}

		if !unchanged {
			t.Fatalf("%s while the lock is held changed the store", w.name)
		}
	}
}

// newestEntry returns the newest audit entry of the namespace of c with the
// action action.
func (c *coverConcurrent) newestEntry(t *testing.T, action string) audit.Entry {
	t.Helper()

	listing, err := c.st.List(t.Context(), c.ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	i := slices.IndexFunc(listing.Entries, func(e audit.Entry) bool { return e.Action == action })
	if i < 0 {
		t.Fatalf("no audit entry with the action %s", action)
	}

	return listing.Entries[i]
}

// changeKeys returns the keys of the changes of e.
func changeKeys(e audit.Entry) []string {
	keys := make([]string, len(e.Changes))
	for i := range e.Changes {
		keys[i] = e.Changes[i].Key
	}

	return keys
}

// putReadPathSet stores the path set network, which the gate of putGateAt
// reads.
func (c *coverConcurrent) putReadPathSet(t *testing.T) {
	t.Helper()

	set := gate.PathSet{Scope: gate.NamespaceScope(c.ns.Name), ID: "network", Version: 0, Globs: []string{"modules/**"}}
	_, err := c.st.PathSets().Put(t.Context(), set, 0, c.ns.Fence(), gateEntry(c.ns.Name, "namespace:manage-gates"))
	if err != nil {
		t.Fatalf("put path set: %v", err)
	}
}

// testDeleteCollectionAuditEntryPreserved deletes a collection that holds a
// gate: the stored entry of the delete lists the removed gate, a change that
// the store adds to the entry inside the transaction.
func testDeleteCollectionAuditEntryPreserved(t *testing.T, c *coverConcurrent) {
	t.Helper()

	fence := c.ns.Fence()
	col := coverCollection("col-audit", c.ns.Name, "prod")

	if err := c.st.CreateCollection(t.Context(), col, fence, gateEntry(c.ns.Name, "collection:create")); err != nil {
		t.Fatalf("create collection: %v", err)
	}

	c.putReadPathSet(t)
	putGateAt(t, c.st, gate.CollectionScope(c.ns.Name, col.Ref.Name), fence)

	err := c.st.DeleteCollection(t.Context(), col.Ref, fence, gateEntry(c.ns.Name, "collection:delete"))
	if err != nil {
		t.Fatalf("delete collection: %v", err)
	}

	got := changeKeys(c.newestEntry(t, "collection:delete"))
	if len(got) != 1 || got[0] != "removed:gate:cost-cap" {
		t.Fatalf("changes of the delete entry = %v, want [removed:gate:cost-cap]", got)
	}
}

// testRestoreStackAuditEntryPreserved restores a deleted stack under a new
// name: the stored entry holds the stable ID and the new name, which the
// store sets inside the transaction.
func testRestoreStackAuditEntryPreserved(t *testing.T, c *coverConcurrent) {
	t.Helper()

	ctx := t.Context()
	fence := c.ns.Fence()
	st := newStack(c.ns.Name, "web", "prod")

	if err := c.st.CreateStack(ctx, st, fence); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	err := c.st.DeleteStack(ctx, st.Ref, fence, stack.EmptyGuard(), inventory.Deletion{
		Entry: deleteEntry(c.ns.Name), PurgeAfter: purgeAt(),
	})
	if err != nil {
		t.Fatalf("delete stack: %v", err)
	}

	_, err = c.st.RestoreStack(ctx, st.ID, "restored", fence, lifecycleEntry(c.ns.Name, "unit:restore"))
	if err != nil {
		t.Fatalf("restore stack: %v", err)
	}

	e := c.newestEntry(t, "unit:restore")
	if e.ObjectID != st.ID.String() || e.Object != "pulumi:acme/web/restored" {
		t.Fatalf("restore entry = %s %s, want pulumi:acme/web/restored %s", e.Object, e.ObjectID, st.ID)
	}
}

// testRestoreWorkspaceAuditEntryPreserved restores a deleted workspace
// under a new name: the stored entry holds the stable ID and the new name.
func testRestoreWorkspaceAuditEntryPreserved(t *testing.T, c *coverConcurrent) {
	t.Helper()

	ctx := t.Context()
	fence := c.ns.Fence()
	w := newTestWorkspace(c.ns, mustWorkspaceName(t, "network"))

	if err := c.st.CreateWorkspace(ctx, w, fence); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	err := workspacetest.ForceDelete(ctx, c.st, w.Ref, fence, inventory.Deletion{
		Entry: workspaceDeleteEntry(c.ns.Name), PurgeAfter: purgeAt(),
	})
	if err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	_, err = c.st.RestoreWorkspace(ctx, w.ID, "restored", fence, lifecycleEntry(c.ns.Name, "unit:restore"))
	if err != nil {
		t.Fatalf("restore workspace: %v", err)
	}

	e := c.newestEntry(t, "unit:restore")
	if e.ObjectID != w.ID.String() || e.Object != "opentofu:acme/restored" {
		t.Fatalf("restore entry = %s %s, want opentofu:acme/restored %s", e.Object, e.ObjectID, w.ID)
	}
}

// testPurgeUnitAuditEntryPreserved purges a deleted workspace that holds a
// gate: the stored entry of the purge holds the stable ID of the unit and
// the removed gate, which the store sets inside the transaction.
func testPurgeUnitAuditEntryPreserved(t *testing.T, c *coverConcurrent) {
	t.Helper()

	ctx := t.Context()
	fence := c.ns.Fence()
	w := newTestWorkspace(c.ns, mustWorkspaceName(t, "net"))

	if err := c.st.CreateWorkspace(ctx, w, fence); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	unit, err := gate.UnitScope(c.ns.Name, "opentofu", "net")
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}

	c.putReadPathSet(t)
	putGateAt(t, c.st, unit, fence)

	err = workspacetest.ForceDelete(ctx, c.st, w.Ref, fence, inventory.Deletion{
		Entry: workspaceDeleteEntry(c.ns.Name), PurgeAfter: purgeAt(),
	})
	if err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	if err = c.st.PurgeWorkspace(ctx, w.ID, fence, time.Time{}, lifecycleEntry(c.ns.Name, "unit:purge")); err != nil {
		t.Fatalf("purge workspace: %v", err)
	}

	e := c.newestEntry(t, "unit:purge")
	got := changeKeys(e)

	if e.ObjectID != w.ID.String() || len(got) != 1 || got[0] != "removed:gate:cost-cap" {
		t.Fatalf("purge entry = ID %s, changes %v; want ID %s, changes [removed:gate:cost-cap]", e.ObjectID, got, w.ID)
	}
}

func testDisabledTargetGainsGrant(t *testing.T, c *coverConcurrent) {
	t.Helper()
	checkDisabledGrantRace(t, c, func(_, svc principal.Principal) {
		c.mustGrant(t, c.bootstrap(), svc, access.RoleInstallationOperator, identity.ServerObject())
	})
}

func testDisabledTargetGainsGroupReach(t *testing.T, c *coverConcurrent) {
	t.Helper()
	ops := c.groupOf(t, "ops")
	c.mustGrantToGroup(t, c.bootstrap(), ops, access.RoleInstallationOperator, identity.ServerObject())
	checkDisabledGrantRace(t, c, func(_, svc principal.Principal) {
		c.mustAddMember(t, ops, svc)
	})
}

func (c *coverConcurrent) mustAddMember(t *testing.T, g principal.Group, p principal.Principal) {
	t.Helper()
	_, err := c.principals.AddMember(t.Context(), ServerChange(now(), "group:"+g.ID), c.bootstrap(), g.ID, p.ID)
	if err != nil {
		t.Fatalf("add %s to %s: %v", p.ID, g.ID, err)
	}
}

// testDisabledTargetCovered proves that a disabled target does not refuse a
// grant that the granter covers, also through a group of the target.
func testDisabledTargetCovered(t *testing.T, c *coverConcurrent) {
	t.Helper()
	acct := c.personOf(t, "acct@example.com")
	bob := c.personOf(t, "bob@example.com")
	svc := c.servicePrincipalOf(t, "svc-disabled")
	viewers := c.groupOf(t, "viewers")
	c.mustGrant(t, c.bootstrap(), acct, access.RoleAccountAdministrator, identity.ServerObject())
	c.mustGrantToGroup(t, c.bootstrap(), viewers, access.RoleViewer, identity.ServerObject())
	c.mustAddMember(t, viewers, svc)
	disableForGrant(t, c, svc)
	c.mustGrant(t, c.signedIn(acct), bob, access.RoleTokenManager, identity.PrincipalObject(svc.ID))
}

func testMemberAddDisabledTarget(t *testing.T, c *coverConcurrent) {
	t.Helper()
	acct := c.personOf(t, "acct@example.com")
	dave := c.personOf(t, "dave@example.com")
	svc := c.servicePrincipalOf(t, "svc-disabled")
	c.mustGrant(t, c.bootstrap(), acct, access.RoleAccountAdministrator, identity.ServerObject())
	viewer := c.mustGrant(t, c.bootstrap(), svc, access.RoleViewer, identity.ServerObject())
	holders := c.groupOf(t, "holders")
	c.mustGrantToGroup(t, c.bootstrap(), holders, access.RoleTokenManager, identity.PrincipalObject(svc.ID))
	disableForGrant(t, c, svc)

	_, racing := c.racing(t, c.upgradeRace(t, svc, viewer))
	_, err := racing.AddMember(
		t.Context(), ServerChange(now(), "group:"+holders.ID), c.signedIn(acct), holders.ID, dave.ID,
	)
	if !errors.Is(err, access.ErrEscalation) || c.isMember(t, holders.ID, dave.ID) {
		t.Fatalf("member add with a disabled target: err = %v, want ErrEscalation and no membership", err)
	}
}

// testMemberWriteDisabledTarget runs the check of the write alone, without the
// check of the service before it.
func testMemberWriteDisabledTarget(t *testing.T, c *coverConcurrent) {
	t.Helper()
	dave := c.personOf(t, "dave@example.com")
	svc := c.servicePrincipalOf(t, "svc-disabled")
	c.mustGrant(t, c.bootstrap(), svc, access.RoleInstallationOperator, identity.ServerObject())
	holders := c.groupOf(t, "holders")
	c.mustGrantToGroup(t, c.bootstrap(), holders, access.RoleTokenManager, identity.PrincipalObject(svc.ID))
	disableForGrant(t, c, svc)

	m := principal.Membership{
		AddedAt: now(), SuspendedAt: time.Time{}, GroupID: holders.ID, PrincipalID: dave.ID,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	check := c.access.GroupReachCheck(t.Context(), c.signedIn(dave), holders.ID)
	err := c.st.AddMember(t.Context(), m, ServerChange(now(), "group:"+holders.ID), check, nil)
	if !errors.Is(err, access.ErrEscalation) || c.isMember(t, holders.ID, dave.ID) {
		t.Fatalf("add with a disabled target: err = %v, want ErrEscalation and no membership", err)
	}
}

// testWriteDisabledChain runs the checks of the writes alone. The target "svc-a"
// acts as "svc-b", which is disabled and is an operator. Neither a grant on
// svc-a nor a member add to a group that acts as svc-a passes. A caller that
// acts as svc-a gains nothing through svc-b.
func testWriteDisabledChain(t *testing.T, c *coverConcurrent) {
	t.Helper()
	acct := c.personOf(t, "acct@example.com")
	bob := c.personOf(t, "bob@example.com")
	a := c.servicePrincipalOf(t, "svc-a")
	b := c.servicePrincipalOf(t, "svc-b")
	c.mustGrant(t, c.bootstrap(), acct, access.RoleAccountAdministrator, identity.ServerObject())
	c.mustGrant(t, c.bootstrap(), acct, access.RoleTokenManager, identity.PrincipalObject(a.ID))
	c.mustGrant(t, c.bootstrap(), a, access.RoleTokenManager, identity.PrincipalObject(b.ID))
	holders := c.groupOf(t, "holders")
	c.mustGrantToGroup(t, c.bootstrap(), holders, access.RoleTokenManager, identity.PrincipalObject(a.ID))

	// The service check passes before the race. Only the transaction sees that
	// svc-b is an operator and is disabled.
	racing, _ := c.racing(t, func() {
		c.mustGrant(t, c.bootstrap(), b, access.RoleInstallationOperator, identity.ServerObject())
		disableForGrant(t, c, b)
	})
	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.PrincipalObject(a.ID), Role: access.RoleTokenManager,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: bob.ID},
	}
	_, err := racing.Grant(t.Context(), ServerChange(time.Unix(6, 0), in.Object.String()), c.signedIn(acct), in)
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant with a disabled principal in the chain: err = %v, want ErrEscalation", err)
	}
	c.assertNoGrantOn(t, in.Subject, in.Object)

	m := principal.Membership{
		AddedAt: now(), SuspendedAt: time.Time{}, GroupID: holders.ID, PrincipalID: bob.ID,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	check := c.access.GroupReachCheck(t.Context(), c.signedIn(acct), holders.ID)
	err = c.st.AddMember(t.Context(), m, ServerChange(now(), "group:"+holders.ID), check, nil)
	if !errors.Is(err, access.ErrEscalation) || c.isMember(t, holders.ID, bob.ID) {
		t.Fatalf("member add with a disabled principal in the chain: err = %v, want ErrEscalation", err)
	}
}

func testDisabledGranter(t *testing.T, c *coverConcurrent) {
	t.Helper()
	checkDisabledGrantRace(t, c, func(acct, _ principal.Principal) {
		disableForGrant(t, c, acct)
	})
}

func disableForGrant(t *testing.T, c *coverConcurrent, p principal.Principal) {
	t.Helper()
	if err := c.st.DisablePrincipal(t.Context(), p.ID, ServerChange(time.Unix(5, 0), principal.Ref(p.ID))); err != nil {
		t.Fatal(err)
	}
}

// Only the transaction sees the change. Count audit entries after the racing
// write so that an extra entry for the refused grant cannot hide in it.
func checkDisabledGrantRace(t *testing.T, c *coverConcurrent, change func(principal.Principal, principal.Principal)) {
	t.Helper()
	acct := c.personOf(t, "acct@example.com")
	bob := c.personOf(t, "bob@example.com")
	svc := c.servicePrincipalOf(t, "svc-disabled")
	c.mustGrant(t, c.bootstrap(), acct, access.RoleAccountAdministrator, identity.ServerObject())
	c.mustGrant(t, c.bootstrap(), svc, access.RoleViewer, identity.ServerObject())
	disableForGrant(t, c, svc)

	count := func() int {
		t.Helper()
		page, err := c.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Entries)
	}
	before := -1
	racing, _ := c.racing(t, func() {
		change(acct, svc)
		before = count()
	})
	in := access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject(svc.ID),
		Role:      access.RoleTokenManager,
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: bob.ID},
	}
	g, err := racing.Grant(t.Context(), ServerChange(time.Unix(6, 0), in.Object.String()), c.signedIn(acct), in)
	if before < 0 || !errors.Is(err, access.ErrEscalation) || g.ID != "" || count() != before {
		t.Fatalf(
			"grant ID %q, error %v, server entries %d to %d, want transaction refusal without a write",
			g.ID,
			err,
			before,
			count(),
		)
	}
	c.assertNoGrantOn(t, in.Subject, in.Object)
}
