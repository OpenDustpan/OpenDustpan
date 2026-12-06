package storetest

import (
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// groupWritesGroup is the ID of the group that the cases of the group writes
// use.
const groupWritesGroup = "grp-admins"

// RunBreakGlassGroupWrites executes the cases of the working break-glass floor
// for the two writes that end a group membership: the removal of a member and
// the deletion of a group. A write is refused with
// principal.ErrNoWorkingBreakGlass when it lowers the working count of a scope
// and the count after it is below principal.FloorWorkingPaths. A write that
// does not lower the count is never refused.
func RunBreakGlassGroupWrites(t *testing.T, newStore BreakGlassWriteFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s BreakGlassWriteStore)
		name string
	}{
		{name: "a removal that leaves one working account is refused", test: testMemberRemovalLeavesOneRefused},
		{name: "a removal that leaves two working accounts passes", test: testMemberRemovalLeavesTwoPasses},
		{name: "a deletion that leaves one working account is refused", test: testGroupDeletionRefused},
		{name: "a deletion that leaves two working accounts passes", test: testGroupDeletionPasses},
		{name: "a removal from a group with no admin-role grant never counts", test: testRemovalNoAdminGrantNeverCounts},
		{name: "a removal below the floor that does not lower the count passes", test: testRemovalKeepsCountBelowFloor},
		{name: "a group with admin on a namespace changes no count of a namespace", test: testNamespaceGroupChangesNoNamespaceCount},
		{name: "a revoke in a namespace does not count another namespace", test: testNamespaceRevokeIgnoresOtherNamespace},
		{name: "the last-site-administrator error comes before the floor error", test: testLastSiteAdministratorFirst},
		{name: "two parallel removals store one when they would leave one", test: testMemberRemovalParallelStoresOne},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// seedGroupMemberBreakGlass stores a break-glass person of the namespace ns
// with one live passkey and no grant of its own: it works only through a group.
func seedGroupMemberBreakGlass(t *testing.T, s BreakGlassWriteStore, ns namespace.Name, id string, passkey bool) {
	t.Helper()

	ctx := t.Context()

	p := principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{},
		ID: id, Subject: id + "@example.com", DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: true,
	}

	if ns == "" {
		if err := s.CreatePrincipal(ctx, p, ServerChange(now(), "principal:"+id)); err != nil {
			t.Fatalf("create principal %q: %v", id, err)
		}
	} else {
		ensureNamespace(t, s, ns)

		fence := namespace.Fence{Namespace: ns, FailoverVersion: 1}
		if err := s.CreateNamespacePrincipal(ctx, p, fence, revEntryIn(ns, principal.Ref(id), now())); err != nil {
			t.Fatalf("create principal %q of %q: %v", id, ns, err)
		}
	}

	if !passkey {
		return
	}

	pk := mfa.Passkey{
		CreatedAt: now(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + id, PersonID: id, Name: "key-" + id,
		CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if err := s.AddPasskey(ctx, pk, ServerChange(now(), "passkey:pky-"+id)); err != nil {
		t.Fatalf("add passkey of %q: %v", id, err)
	}
}

// seedGroupWithGrant stores the group groupID and gives it the grant grt-<id>
// of role on object (the installation when ns is empty).
func seedGroupWithGrant(t *testing.T, s BreakGlassWriteStore, groupID string, ns namespace.Name, role string) {
	t.Helper()

	ctx := t.Context()

	g := principal.Group{
		CreatedAt: now(), UpdatedAt: now(), ID: groupID, Name: groupID, Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := s.CreateGroup(ctx, g, ServerChange(now(), "group:"+groupID)); err != nil {
		t.Fatalf("create group %q: %v", groupID, err)
	}

	object, fence := identity.ServerObject(), namespace.Fence{Namespace: "", FailoverVersion: 0}
	entry := ServerChange(now(), "grant:grt-"+groupID)

	if ns != "" {
		ensureNamespace(t, s, ns)

		object, fence = identity.NamespaceObject(ns), namespace.Fence{Namespace: ns, FailoverVersion: 1}
		entry = inNamespace(ns, entry)
	}

	grant := access.Grant{
		CreatedAt: now(), Condition: nil, Object: object, ID: "grt-" + groupID, Role: role, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: groupID},
	}
	if err := s.CreateGrant(ctx, grant, fence, entry, nil); err != nil {
		t.Fatalf("create grant of group %q: %v", groupID, err)
	}
}

// addGroupMembers puts each person of ids in the group.
func addGroupMembers(t *testing.T, s BreakGlassWriteStore, groupID string, ids ...string) {
	t.Helper()

	for _, id := range ids {
		m := principal.Membership{
			AddedAt: now(), SuspendedAt: time.Time{}, GroupID: groupID, PrincipalID: id,
			Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
			Pinned: false,
		}
		if err := s.AddMember(t.Context(), m, ServerChange(now(), "group:"+groupID+"#member:"+id), nil); err != nil {
			t.Fatalf("add member %q: %v", id, err)
		}
	}
}

// removeGroupMember ends the membership of the person id in the group.
func removeGroupMember(t *testing.T, s BreakGlassWriteStore, groupID, id string) error {
	t.Helper()

	return s.RemoveMember(t.Context(), groupID, id, ServerChange(now(), "group:"+groupID+"#member:"+id))
}

// memberTotal returns the number of current members of the group.
func memberTotal(t *testing.T, s BreakGlassWriteStore, groupID string) int64 {
	t.Helper()

	_, total, err := s.ListMembers(t.Context(), groupID, principal.Query{After: "", Low: "", High: "", Limit: 1,
		InstallationOnly: false})
	if err != nil {
		t.Fatalf("list members of %q: %v", groupID, err)
	}

	return total
}

// seedGroupOfTwo stores two working accounts that work only through the group
// groupWritesGroup, which holds the site-administrator grant. A plain
// administrator with a direct grant keeps the last-site-administrator rule
// quiet, so only the break-glass floor can refuse the write.
func seedGroupOfTwo(t *testing.T, s BreakGlassWriteStore, ids ...string) {
	t.Helper()

	seedPlainAdministrator(t, s, "prn-ops")
	seedGroupWithGrant(t, s, groupWritesGroup, "", access.RoleSiteAdministrator)

	for _, id := range ids {
		seedGroupMemberBreakGlass(t, s, "", id, true)
	}

	addGroupMembers(t, s, groupWritesGroup, ids...)
}

func testMemberRemovalLeavesOneRefused(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupOfTwo(t, s, "prn-bg-1", "prn-bg-2")

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts before the removal = %d, want 2", got)
	}

	wantNoWorkingBreakGlass(t, "removal leaves one", removeGroupMember(t, s, groupWritesGroup, "prn-bg-1"))

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after a refused removal = %d, want 2", got)
	}

	if got := memberTotal(t, s, groupWritesGroup); got != 2 {
		t.Fatalf("members after a refused removal = %d, want 2", got)
	}
}

func testMemberRemovalLeavesTwoPasses(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupOfTwo(t, s, "prn-bg-1", "prn-bg-2", "prn-bg-3")

	if err := removeGroupMember(t, s, groupWritesGroup, "prn-bg-1"); err != nil {
		t.Fatalf("removal with two accounts left = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the removal = %d, want 2", got)
	}
}

func testGroupDeletionRefused(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupOfTwo(t, s, "prn-bg-1", "prn-bg-2")

	err := s.DeleteGroup(t.Context(), groupWritesGroup, ServerChange(now(), "group:"+groupWritesGroup))
	wantNoWorkingBreakGlass(t, "deletion leaves none", err)

	if _, getErr := s.GetGroup(t.Context(), groupWritesGroup); getErr != nil {
		t.Fatalf("get group after a refused deletion = %v, want the group to stay", getErr)
	}

	if got := memberTotal(t, s, groupWritesGroup); got != 2 {
		t.Fatalf("members after a refused deletion = %d, want 2", got)
	}

	wantGrantCurrent(t, s, groupWritesGroup, true)

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after a refused deletion = %d, want 2", got)
	}
}

func testGroupDeletionPasses(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	// Two accounts work through the group and two more work directly, so the
	// deletion leaves two.
	seedGroupOfTwo(t, s, "prn-bg-1", "prn-bg-2")
	seedWorkingBreakGlass(t, s, "prn-bg-3")
	seedWorkingBreakGlass(t, s, "prn-bg-4")

	if err := s.DeleteGroup(t.Context(), groupWritesGroup, ServerChange(now(), "group:"+groupWritesGroup)); err != nil {
		t.Fatalf("deletion that leaves two = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the deletion = %d, want 2", got)
	}
}

func testRemovalNoAdminGrantNeverCounts(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	// Two accounts work directly. The group holds the viewer role only, so a
	// removal from it cannot lower the count.
	seedWorkingBreakGlass(t, s, "prn-bg-1")
	seedWorkingBreakGlass(t, s, "prn-bg-2")
	seedPlainAdministrator(t, s, "prn-ops")
	seedGroupWithGrant(t, s, groupWritesGroup, "", access.RoleViewer)
	addGroupMembers(t, s, groupWritesGroup, "prn-bg-1", "prn-bg-2")

	if err := removeGroupMember(t, s, groupWritesGroup, "prn-bg-1"); err != nil {
		t.Fatalf("removal from a group with no admin-role grant = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the removal = %d, want 2", got)
	}
}

func testRemovalKeepsCountBelowFloor(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	// One account works through the group. The second member has no passkey,
	// so it does not work. The count is one, below the floor, and the removal
	// of the member that does not work does not lower it.
	seedPlainAdministrator(t, s, "prn-ops")
	seedGroupWithGrant(t, s, groupWritesGroup, "", access.RoleSiteAdministrator)
	seedGroupMemberBreakGlass(t, s, "", "prn-bg-1", true)
	seedGroupMemberBreakGlass(t, s, "", "prn-bg-2", false)
	addGroupMembers(t, s, groupWritesGroup, "prn-bg-1", "prn-bg-2")

	if err := removeGroupMember(t, s, groupWritesGroup, "prn-bg-2"); err != nil {
		t.Fatalf("removal that keeps the count = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 1 {
		t.Fatalf("working accounts after the removal = %d, want 1", got)
	}
}

// testNamespaceGroupChangesNoNamespaceCount proves that a group with the role
// admin on a namespace changes no count of a namespace. A principal of a
// namespace cannot be a member of a group, so the members of the group are
// installation accounts and do not work in the namespace. Team-a holds two
// working accounts and team-b holds one, below the floor. The removal passes,
// and no count of a namespace changes.
func testNamespaceGroupChangesNoNamespaceCount(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedPlainAdministrator(t, s, "prn-ops")
	seedGroupWithGrant(t, s, groupWritesGroup, "team-a", access.RoleAdmin)
	seedGroupMemberBreakGlass(t, s, "", "prn-bg-1", true)
	addGroupMembers(t, s, groupWritesGroup, "prn-bg-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-2")
	seedNamespaceBreakGlass(t, s, "team-b", "prn-b-1")

	if err := removeGroupMember(t, s, groupWritesGroup, "prn-bg-1"); err != nil {
		t.Fatalf("removal from a group with admin on team-a = %v, want nil", err)
	}

	for ns, want := range map[namespace.Name]int64{"team-a": 2, "team-b": 1} {
		if got := namespaceCount(t, s, ns); got != want {
			t.Fatalf("working accounts of %s after the removal = %d, want %d", ns, got, want)
		}
	}
}

// testNamespaceRevokeIgnoresOtherNamespace proves that the guard of a revoke
// does not count another namespace: team-a holds three working accounts and
// team-b holds one. The revoke in team-a leaves two and passes. A guard that
// counted the sum of both namespaces, or the wrong one, would refuse it.
func testNamespaceRevokeIgnoresOtherNamespace(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-2")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-3")
	seedNamespaceBreakGlass(t, s, "team-b", "prn-b-1")

	if err := revokeNamespaceGrant(t, s, "team-a", "prn-a-1"); err != nil {
		t.Fatalf("revoke in team-a that leaves two = %v, want nil", err)
	}

	if got := namespaceCount(t, s, "team-a"); got != 2 {
		t.Fatalf("working accounts of team-a = %d, want 2", got)
	}

	if got := namespaceCount(t, s, "team-b"); got != 1 {
		t.Fatalf("working accounts of team-b = %d, want 1", got)
	}
}

func testMemberRemovalParallelStoresOne(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	ids := []string{"prn-bg-1", "prn-bg-2", "prn-bg-3"}
	seedGroupOfTwo(t, s, ids...)

	results := make([]error, 2)

	var wg sync.WaitGroup

	start := make(chan struct{})

	for i := range results {
		wg.Go(func() {
			<-start

			results[i] = removeGroupMember(t, s, groupWritesGroup, ids[i])
		})
	}

	close(start)
	wg.Wait()

	refused := 0

	for _, err := range results {
		switch {
		case err == nil:
		case errors.Is(err, principal.ErrNoWorkingBreakGlass):
			refused++
		default:
			t.Fatalf("parallel removal = %v, want nil or principal.ErrNoWorkingBreakGlass", err)
		}
	}

	if refused != 1 {
		t.Fatalf("parallel removals of two of three accounts: %d refused (%v), want exactly one", refused, results)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the parallel removals = %d, want 2", got)
	}
}

// testLastSiteAdministratorFirst proves the order of the two rules when both
// refuse. The group holds the only site-administrator path, through one
// working account, so each write ends the last site administrator and lowers
// the working count below the floor. The write answers
// access.ErrLastSiteAdministrator, not the floor error.
func testLastSiteAdministratorFirst(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupWithGrant(t, s, groupWritesGroup, "", access.RoleSiteAdministrator)
	seedGroupMemberBreakGlass(t, s, "", "prn-bg-1", true)
	addGroupMembers(t, s, groupWritesGroup, "prn-bg-1")

	err := removeGroupMember(t, s, groupWritesGroup, "prn-bg-1")
	if !errors.Is(err, access.ErrLastSiteAdministrator) || errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("removal of the last site administrator = %v, want only access.ErrLastSiteAdministrator", err)
	}

	err = s.DeleteGroup(t.Context(), groupWritesGroup, ServerChange(now(), "group:"+groupWritesGroup))
	if !errors.Is(err, access.ErrLastSiteAdministrator) || errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("deletion of the last site administrator group = %v, want only access.ErrLastSiteAdministrator", err)
	}
}
