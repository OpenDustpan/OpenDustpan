package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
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
		{
			name: "a removal from a group with no admin-role grant never counts",
			test: testRemovalNoAdminGrantNeverCounts,
		},
		{name: "a removal below the floor that does not lower the count passes", test: testRemovalKeepsCountBelowFloor},
		{
			name: "a group with admin on a namespace changes no count of a namespace",
			test: testNamespaceGroupChangesNoNamespaceCount,
		},
		{
			name: "a deletion of a group with admin on a namespace changes no count of a namespace",
			test: testNamespaceGroupDeletionChangesNoNamespaceCount,
		},
		{name: "the last-site-administrator error comes before the floor error", test: testLastSiteAdministratorFirst},
		{
			name: "a deletion of a group that does not exist writes no refusal entry",
			test: testMissingGroupDeletionNoRefusal,
		},
		{
			name: "a removal of the last site administrator writes no refusal entry",
			test: testLastSiteAdministratorRemovalNoRefusal,
		},
		{name: "two parallel removals store one when they would leave one", test: testMemberRemovalParallelStoresOne},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// seedGroupMemberBreakGlass stores a break-glass person of the installation
// with no grant of its own: it works only through a group. Call
// addMemberPasskey to give it a live passkey.
func seedGroupMemberBreakGlass(t *testing.T, s BreakGlassWriteStore, id string) {
	t.Helper()

	ctx := t.Context()

	p := principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{},
		ID: id, Subject: id + "@example.com", DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}

	if err := s.CreatePrincipal(ctx, p, ServerChange(now(), "principal:"+id)); err != nil {
		t.Fatalf("create principal %q: %v", id, err)
	}
}

// addMemberPasskey gives the person id one live passkey.
func addMemberPasskey(t *testing.T, s BreakGlassWriteStore, id string) {
	t.Helper()

	ctx := t.Context()

	pk := mfa.Passkey{
		CreatedAt: now(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + id, PersonID: id, Name: "key-" + id,
		CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if _, err := s.AddPasskey(ctx, pk, 0, ServerChange(now(), "passkey:pky-"+id)); err != nil {
		t.Fatalf("add passkey of %q: %v", id, err)
	}
}

// seedGroupWithGrant stores the group groupID and gives it the grant grt-<id>
// of role on object (the installation when ns is empty). The group is
// groupWritesGroup.
func seedGroupWithGrant(t *testing.T, s BreakGlassWriteStore, ns namespace.Name, role string) {
	t.Helper()

	groupID := groupWritesGroup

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
		ExpiresAt: nil,
		CreatedAt: now(), Condition: nil, Object: object, ID: "grt-" + groupID, Role: role, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: groupID},
	}
	if err := s.CreateGrant(ctx, grant, fence, entry, nil); err != nil {
		t.Fatalf("create grant of group %q: %v", groupID, err)
	}
}

// addGroupMembers puts each person of ids in the group.
func addGroupMembers(t *testing.T, s BreakGlassWriteStore, ids ...string) {
	t.Helper()

	groupID := groupWritesGroup

	for _, id := range ids {
		m := principal.Membership{
			AddedAt: now(), SuspendedAt: time.Time{}, GroupID: groupID, PrincipalID: id,
			Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
			Pinned: false,
		}
		allow := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })

		change := ServerChange(now(), "group:"+groupID+"#member:"+id)

		if err := s.AddMember(t.Context(), m, change, allow, nil); err != nil {
			t.Fatalf("add member %q: %v", id, err)
		}
	}
}

// removeGroupMember ends the membership of the person id in the group.
func removeGroupMember(t *testing.T, s BreakGlassWriteStore, id string) error {
	t.Helper()

	groupID := groupWritesGroup

	return s.RemoveMember(t.Context(), groupID, id, ServerChange(now(), "group:"+groupID+"#member:"+id))
}

// memberTotal returns the number of current members of the group
// groupWritesGroup.
func memberTotal(t *testing.T, s BreakGlassWriteStore) int64 {
	t.Helper()

	groupID := groupWritesGroup

	_, total, err := s.ListMembers(t.Context(), groupID, principal.Query{
		After: "", Low: "", High: "", Limit: 1,
		InstallationOnly: false,
	})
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
	seedGroupWithGrant(t, s, "", access.RoleSiteAdministrator)

	for _, id := range ids {
		seedGroupMemberBreakGlass(t, s, id)
		addMemberPasskey(t, s, id)
	}

	addGroupMembers(t, s, ids...)
}

func testMemberRemovalLeavesOneRefused(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupOfTwo(t, s, "prn-bg-1", "prn-bg-2")

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts before the removal = %d, want 2", got)
	}

	wantNoWorkingBreakGlass(t, "removal leaves one", removeGroupMember(t, s, "prn-bg-1"))
	wantOneGroupRefusal(t, s, "group:"+groupWritesGroup+"#member:prn-bg-1")

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after a refused removal = %d, want 2", got)
	}

	if got := memberTotal(t, s); got != 2 {
		t.Fatalf("members after a refused removal = %d, want 2", got)
	}
}

func testMemberRemovalLeavesTwoPasses(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupOfTwo(t, s, "prn-bg-1", "prn-bg-2", "prn-bg-3")

	if err := removeGroupMember(t, s, "prn-bg-1"); err != nil {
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
	wantOneGroupRefusal(t, s, "group:"+groupWritesGroup)

	if _, getErr := s.GetGroup(t.Context(), groupWritesGroup); getErr != nil {
		t.Fatalf("get group after a refused deletion = %v, want the group to stay", getErr)
	}

	if got := memberTotal(t, s); got != 2 {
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

	// One account works directly, below the floor. The group holds the viewer
	// role only, so a removal from it runs no count. A guard that counts
	// anyway would see no fall and let the removal pass, and a guard that
	// refuses at or below the floor would refuse the removal and fail the
	// case.
	seedWorkingBreakGlass(t, s, "prn-bg-1")
	seedPlainAdministrator(t, s, "prn-ops")
	seedGroupWithGrant(t, s, "", access.RoleViewer)
	addGroupMembers(t, s, "prn-bg-1")

	if err := removeGroupMember(t, s, "prn-bg-1"); err != nil {
		t.Fatalf("removal from a group with no admin-role grant = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 1 {
		t.Fatalf("working accounts after the removal = %d, want 1", got)
	}
}

func testRemovalKeepsCountBelowFloor(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	// One account works through the group. The second member has no passkey,
	// so it does not work. The count is one, below the floor, and the removal
	// of the member that does not work does not lower it.
	seedPlainAdministrator(t, s, "prn-ops")
	seedGroupWithGrant(t, s, "", access.RoleSiteAdministrator)
	seedGroupMemberBreakGlass(t, s, "prn-bg-1")
	addMemberPasskey(t, s, "prn-bg-1")
	seedGroupMemberBreakGlass(t, s, "prn-bg-2")
	addGroupMembers(t, s, "prn-bg-1", "prn-bg-2")

	if err := removeGroupMember(t, s, "prn-bg-2"); err != nil {
		t.Fatalf("removal that keeps the count = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 1 {
		t.Fatalf("working accounts after the removal = %d, want 1", got)
	}
}

// testNamespaceGroupChangesNoNamespaceCount proves that the guard of a group
// with the role admin on a namespace reads the scope of that grant, and that
// a refusal there changes no count of a namespace. A principal of a namespace
// cannot be a member of a group, so the members of the group are installation
// accounts and no namespace count can fall. The group holds the
// site-administrator grant on the installation and the role admin on team-a.
// Two accounts work through the installation grant, so the removal is
// refused, and the counts of team-a (two) and team-b (one, below the floor)
// stay. A guard that reads a namespace instead of the installation sees no
// fall, lets the removal pass, and fails the case.
func testNamespaceGroupChangesNoNamespaceCount(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedPlainAdministrator(t, s, "prn-ops-2")
	seedGroupWithGrant(t, s, "", access.RoleSiteAdministrator)
	grantGroupOnNamespace(t, s, "team-a", access.RoleAdmin)
	seedGroupMemberBreakGlass(t, s, "prn-bg-1")
	addMemberPasskey(t, s, "prn-bg-1")
	seedGroupMemberBreakGlass(t, s, "prn-bg-2")
	addMemberPasskey(t, s, "prn-bg-2")
	addGroupMembers(t, s, "prn-bg-1", "prn-bg-2")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-2")
	seedNamespaceBreakGlass(t, s, "team-b", "prn-b-1")

	wantNoWorkingBreakGlass(t, "removal from a group with admin on team-a", removeGroupMember(t, s, "prn-bg-1"))

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the refused removal = %d, want 2", got)
	}

	if got := memberTotal(t, s); got != 2 {
		t.Fatalf("members after the refused removal = %d, want 2", got)
	}

	for ns, want := range map[namespace.Name]int64{"team-a": 2, "team-b": 1} {
		if got := namespaceCount(t, s, ns); got != want {
			t.Fatalf("working accounts of %s after the removal = %d, want %d", ns, got, want)
		}
	}
}

// grantGroupOnNamespace gives the group groupWritesGroup the grant
// grt-<group>-<ns> of role on the namespace ns. The group must exist.
func grantGroupOnNamespace(t *testing.T, s BreakGlassWriteStore, ns namespace.Name, role string) {
	t.Helper()

	ensureNamespace(t, s, ns)

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: now(), Condition: nil, Object: identity.NamespaceObject(ns),
		ID: "grt-" + groupWritesGroup + "-" + string(ns), Role: role, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: groupWritesGroup},
	}

	err := s.CreateGrant(t.Context(), grant, namespace.Fence{Namespace: ns, FailoverVersion: 1},
		inNamespace(ns, ServerChange(now(), "grant:"+grant.ID)), nil)
	if err != nil {
		t.Fatalf("grant the group on %q: %v", ns, err)
	}
}

// testNamespaceGroupDeletionChangesNoNamespaceCount is the deletion of a
// group that holds the role admin on a namespace. A principal of a namespace
// cannot be a member of a group, so the deletion cannot lower a namespace
// count: the deletion passes, and the counts of team-a (two, at the floor)
// and team-b (one, below the floor) stay. A guard that refuses a scope at or
// below the floor without a fall would refuse the deletion and fail the case.
func testNamespaceGroupDeletionChangesNoNamespaceCount(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedPlainAdministrator(t, s, "prn-ops-3")
	seedGroupWithGrant(t, s, "team-a", access.RoleAdmin)
	seedGroupMemberBreakGlass(t, s, "prn-bg-1")
	addMemberPasskey(t, s, "prn-bg-1")
	addGroupMembers(t, s, "prn-bg-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-2")
	seedNamespaceBreakGlass(t, s, "team-b", "prn-b-1")

	if err := s.DeleteGroup(t.Context(), groupWritesGroup, ServerChange(now(), "group:"+groupWritesGroup)); err != nil {
		t.Fatalf("deletion of a group with admin on team-a = %v, want nil", err)
	}

	if _, err := s.GetGroup(t.Context(), groupWritesGroup); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("get the deleted group = %v, want %v", err, principal.ErrNotFound)
	}

	wantGrantCurrent(t, s, groupWritesGroup, false)

	for ns, want := range map[namespace.Name]int64{"team-a": 2, "team-b": 1} {
		if got := namespaceCount(t, s, ns); got != want {
			t.Fatalf("working accounts of %s after the deletion = %d, want %d", ns, got, want)
		}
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

			results[i] = removeGroupMember(t, s, ids[i])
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

	seedGroupWithGrant(t, s, "", access.RoleSiteAdministrator)
	seedGroupMemberBreakGlass(t, s, "prn-bg-1")
	addMemberPasskey(t, s, "prn-bg-1")
	addGroupMembers(t, s, "prn-bg-1")

	err := removeGroupMember(t, s, "prn-bg-1")
	if !errors.Is(err, access.ErrLastSiteAdministrator) || errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("removal of the last site administrator = %v, want only access.ErrLastSiteAdministrator", err)
	}

	err = s.DeleteGroup(t.Context(), groupWritesGroup, ServerChange(now(), "group:"+groupWritesGroup))
	if !errors.Is(err, access.ErrLastSiteAdministrator) || errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("deletion of the last site administrator group = %v, want only access.ErrLastSiteAdministrator", err)
	}
}

// testMissingGroupDeletionNoRefusal proves that a guarded group write that
// fails with an error other than the floor refusal returns that error and
// writes no denied entry of the floor: the deletion of a group that does not
// exist answers principal.ErrNotFound, and no entry and no row change.
func testMissingGroupDeletionNoRefusal(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupOfTwo(t, s, "prn-bg-1", "prn-bg-2")

	before := serverEntryCount(t, s)

	err := s.DeleteGroup(t.Context(), "grp-missing", ServerChange(now(), "group:grp-missing"))
	if !errors.Is(err, principal.ErrNotFound) || errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("deletion of a missing group = %v, want only principal.ErrNotFound", err)
	}

	wantNoFloorRefusal(t, s, before)

	if got := memberTotal(t, s); got != 2 {
		t.Fatalf("members after the failed deletion = %d, want 2", got)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the failed deletion = %d, want 2", got)
	}
}

// testLastSiteAdministratorRemovalNoRefusal proves that the removal of the
// last site administrator returns access.ErrLastSiteAdministrator and writes
// no denied entry of the floor, and that the member stays.
func testLastSiteAdministratorRemovalNoRefusal(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedGroupWithGrant(t, s, "", access.RoleSiteAdministrator)
	seedGroupMemberBreakGlass(t, s, "prn-bg-1")
	addMemberPasskey(t, s, "prn-bg-1")
	addGroupMembers(t, s, "prn-bg-1")

	before := serverEntryCount(t, s)

	err := removeGroupMember(t, s, "prn-bg-1")
	if !errors.Is(err, access.ErrLastSiteAdministrator) || errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("removal of the last site administrator = %v, want only access.ErrLastSiteAdministrator", err)
	}

	wantNoFloorRefusal(t, s, before)

	if got := memberTotal(t, s); got != 1 {
		t.Fatalf("members after the failed removal = %d, want 1", got)
	}
}

// serverEntryCount returns the number of entries of the installation audit
// log.
func serverEntryCount(t *testing.T, s BreakGlassWriteStore) int {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of the installation: %v", err)
	}

	return len(listing.Entries)
}

// wantNoFloorRefusal fails the test when the installation audit log holds a
// denied entry with the reason of the floor, or when its number of entries is
// not before.
func wantNoFloorRefusal(t *testing.T, s BreakGlassWriteStore, before int) {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of the installation: %v", err)
	}

	for i := range listing.Entries {
		if e := &listing.Entries[i]; e.Reason == principal.ReasonNoWorkingBreakGlass {
			t.Fatalf("entry %+v holds the reason of the floor, want none", *e)
		}
	}

	if got := len(listing.Entries); got != before {
		t.Fatalf("entries of the installation after the failed write = %d, want %d", got, before)
	}
}

// wantOneGroupRefusal fails the test unless the installation audit log holds
// exactly one denied entry of the group write on object, with the reason of
// the floor. The write itself stays out of the transaction of the refusal.
func wantOneGroupRefusal(t *testing.T, s BreakGlassWriteStore, object string) {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of the installation: %v", err)
	}

	var refusals []audit.Entry

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Object == object &&
			e.Action == "server:manage-principals" {
			refusals = append(refusals, *e)
		}
	}

	if len(refusals) != 1 {
		t.Fatalf("denied entries of the group write on %s = %+v, want one", object, refusals)
	}

	if refusals[0].Kind != audit.KindChange || refusals[0].Namespace != audit.ServerScope ||
		refusals[0].Reason != principal.ReasonNoWorkingBreakGlass {
		t.Fatalf("refusal entry = %+v, want a change of the scope @server with the reason %q",
			refusals[0], principal.ReasonNoWorkingBreakGlass)
	}
}
