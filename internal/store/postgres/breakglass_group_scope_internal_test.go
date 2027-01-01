package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// serverEntryInNamespace returns a server change entry scoped to ns.
func serverEntryInNamespace(at time.Time, ns namespace.Name, object string) audit.Entry {
	e := storetest.ServerChange(at, object)
	e.Namespace = ns
	return e
}

// seedGroupFloorAdministrator stores a plain administrator with the site
// administrator grant, so the last-site-administrator check of the later
// removal stays quiet.
func seedGroupFloorAdministrator(t *testing.T, s *Store, at time.Time) {
	t.Helper()

	// The account signs in through the provider corp. So it counts as the last
	// site administrator, and only the floor of the break-glass accounts refuses.
	s.SetSignInFacts(signinpath.NewFacts([]string{"corp"}, nil))

	ctx := t.Context()

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-ops", Subject: "corp:ops",
		DisplayName: "ops", Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	if err := s.CreatePrincipal(ctx, p, storetest.ServerChange(at, "principal:prn-ops")); err != nil {
		t.Fatalf("create plain administrator: %v", err)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-prn-ops",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-ops"},
	}
	err := s.CreateGrant(ctx, grant, namespace.Fence{Namespace: "", FailoverVersion: 0},
		storetest.ServerChange(at, "grant:grt-prn-ops"), nil)
	if err != nil {
		t.Fatalf("grant plain administrator: %v", err)
	}
}

// seedGroupFloorGroup stores the local group id.
func seedGroupFloorGroup(t *testing.T, s *Store, at time.Time, id string) {
	t.Helper()

	g := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: id, Name: id, Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := s.CreateGroup(t.Context(), g, storetest.ServerChange(at, "group:"+id)); err != nil {
		t.Fatalf("create group %q: %v", id, err)
	}
}

// seedGroupFloorNamespace stores the namespace name and returns it.
func seedGroupFloorNamespace(t *testing.T, s *Store, at time.Time, name namespace.Name) namespace.Namespace {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: name, PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %q: %v", name, err)
	}

	return ns
}

// seedGroupFloorSiteGrant stores the site-administrator grant on the
// installation for the group id.
func seedGroupFloorSiteGrant(t *testing.T, s *Store, at time.Time, grantID, groupID string) {
	t.Helper()

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: grantID,
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: groupID},
	}
	err := s.CreateGrant(t.Context(), grant, namespace.Fence{Namespace: "", FailoverVersion: 0},
		storetest.ServerChange(at, "grant:"+grantID), nil)
	if err != nil {
		t.Fatalf("create grant %q: %v", grantID, err)
	}
}

// seedGroupFloorNamespaceGrant stores the admin grant on ns for the group id,
// with an entry of the namespace.
func seedGroupFloorNamespaceGrant(t *testing.T, s *Store, ns namespace.Namespace, grantID, groupID string) {
	t.Helper()

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: ns.CreatedAt, Condition: nil, Object: identity.NamespaceObject(ns.Name), ID: grantID,
		Role: access.RoleAdmin, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: groupID},
	}
	entry := serverEntryInNamespace(ns.CreatedAt, ns.Name, "grant:"+grantID)
	err := s.CreateGrant(t.Context(), grant, ns.Fence(), entry, nil)
	if err != nil {
		t.Fatalf("create grant %q: %v", grantID, err)
	}
}

// addGroupFloorPasskey adds a passkey that is not suspended to the person id.
func addGroupFloorPasskey(t *testing.T, s *Store, at time.Time, id string) {
	t.Helper()

	passkey := mfa.Passkey{
		CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + id, PersonID: id, Name: "key-" + id,
		CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
	if _, err := s.AddPasskey(t.Context(), passkey, 0, storetest.ServerChange(at, "passkey:pky-"+id)); err != nil {
		t.Fatalf("add passkey of %q: %v", id, err)
	}
}

// insertGroupMemberRow inserts the active membership row of the person in the
// group directly.
func insertGroupMemberRow(t *testing.T, s *Store, at time.Time, groupID, principalID string) {
	t.Helper()

	query := `INSERT INTO group_members (group_id, principal_id, added_at_ms, source, source_id, state, suspended_at_ms, pinned)
		 VALUES ($1, $2, $3, 'local', '', 'active', 0, false)`
	_, err := s.pool.Exec(t.Context(), query, groupID, principalID, at.UnixMilli())
	if err != nil {
		t.Fatalf("insert group membership of %q: %v", principalID, err)
	}
}

// seedGroupFloorInstallMember stores the installation break-glass person id
// with a passkey and adds the person to the group as an active member.
func seedGroupFloorInstallMember(t *testing.T, s *Store, at time.Time, groupID, id string) {
	t.Helper()

	ctx := t.Context()

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: id,
		DisplayName: id, Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: true,
	}
	if err := s.CreatePrincipal(ctx, p, storetest.ServerChange(at, "principal:"+id)); err != nil {
		t.Fatalf("create break-glass principal %q: %v", id, err)
	}

	addGroupFloorPasskey(t, s, at, id)

	mem := principal.Membership{
		AddedAt: at, SuspendedAt: time.Time{}, GroupID: groupID, PrincipalID: id,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
		Pinned: false,
	}
	allow := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })
	err := s.AddMember(ctx, mem, storetest.ServerChange(at, "group:"+groupID+"#member:"+id), allow, nil)
	if err != nil {
		t.Fatalf("add member %q: %v", id, err)
	}
}

// seedGroupFloorNamespaceMember stores the namespace break-glass person id
// with a passkey and inserts the active membership row of the group.
// AddMember rejects namespace principals as group members, so the insert is
// direct.
func seedGroupFloorNamespaceMember(t *testing.T, s *Store, ns namespace.Namespace, groupID, id string) {
	t.Helper()

	at := ns.CreatedAt

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: id,
		DisplayName: id, Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: ns.Name, GroupCount: 0, BreakGlass: true,
	}
	err := s.CreateNamespacePrincipal(t.Context(), p, ns.Fence(), serverEntryInNamespace(at, ns.Name, "principal:"+id))
	if err != nil {
		t.Fatalf("create break-glass principal %q: %v", id, err)
	}

	addGroupFloorPasskey(t, s, at, id)

	insertGroupMemberRow(t, s, at, groupID, id)
}

// TestGuardBreakGlassGroupCountsNamespaceScope is case (a): a namespace
// break-glass person is an active member of a group that holds the admin
// grant on their namespace. Removing the member must be refused with
// ErrNoWorkingBreakGlass. Skips without a PostgreSQL database.
//
// Catches the mutation where breakGlassGroupScopes counts only the
// installation scope (scope == ""): with the mutation, the team-a scope is
// not recorded, so no floor check runs and the removal wrongly passes.
func TestGuardBreakGlassGroupCountsNamespaceScope(t *testing.T) {
	t.Parallel()

	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL group scope check", agentChecksURL)
	}

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	s, err := Open(t.Context(), pgtest.MigratedURL(t, base))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)

	seedGroupFloorAdministrator(t, s, at)

	ns := seedGroupFloorNamespace(t, s, at, "team-a")

	groupID := "grp-team-a"
	seedGroupFloorGroup(t, s, at, groupID)
	seedGroupFloorNamespaceGrant(t, s, ns, "grt-"+groupID, groupID)

	seedGroupFloorNamespaceMember(t, s, ns, groupID, "prn-bg-team-a")

	// The removal must be refused: team-a goes from one working account to
	// zero, below FloorWorkingPaths.
	err = s.RemoveMember(t.Context(), groupID, "prn-bg-team-a",
		storetest.ServerChange(at, "group:"+groupID+"#member:prn-bg-team-a"))
	if !errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("remove namespace break-glass member = %v, want %v", err, principal.ErrNoWorkingBreakGlass)
	}
}

// TestGuardBreakGlassGroupEnforcesEveryScopeAfter is case (b): a group holds
// admin grants in two scopes (installation and a namespace). A break-glass
// member of each scope works through the group. Removing the namespace member
// must be refused because it lowers the namespace count below the floor.
// Skips without a PostgreSQL database.
//
// Catches the mutation where enforceAfterGroupWrite checks only guards[:1]:
// with the mutation, only the first scope's after-check runs, so the second
// scope's floor violation is missed and the removal wrongly passes.
func TestGuardBreakGlassGroupEnforcesEveryScopeAfter(t *testing.T) {
	t.Parallel()

	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL group scope check", agentChecksURL)
	}

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	s, err := Open(t.Context(), pgtest.MigratedURL(t, base))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)

	seedGroupFloorAdministrator(t, s, at)

	groupID := "grp-multi"
	seedGroupFloorGroup(t, s, at, groupID)

	seedGroupFloorSiteGrant(t, s, at, "grt-install", groupID)

	ns := seedGroupFloorNamespace(t, s, at, "team-a")
	seedGroupFloorNamespaceGrant(t, s, ns, "grt-ns", groupID)

	seedGroupFloorInstallMember(t, s, at, groupID, "prn-bg-install-1")
	seedGroupFloorInstallMember(t, s, at, groupID, "prn-bg-install-2")
	seedGroupFloorNamespaceMember(t, s, ns, groupID, "prn-bg-team-a")

	// Removing the namespace member must be refused: team-a goes from one
	// working account to zero, below FloorWorkingPaths.
	err = s.RemoveMember(t.Context(), groupID, "prn-bg-team-a",
		storetest.ServerChange(at, "group:"+groupID+"#member:prn-bg-team-a"))
	if !errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("remove namespace break-glass member = %v, want %v", err, principal.ErrNoWorkingBreakGlass)
	}
}

// seedGroupFloorNamespaceWorker stores the namespace break-glass person id
// with a passkey and the admin grant on their namespace, with no membership.
func seedGroupFloorNamespaceWorker(t *testing.T, s *Store, ns namespace.Namespace, id string) {
	t.Helper()

	at := ns.CreatedAt

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: id,
		DisplayName: id, Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: ns.Name, GroupCount: 0, BreakGlass: true,
	}
	err := s.CreateNamespacePrincipal(t.Context(), p, ns.Fence(), serverEntryInNamespace(at, ns.Name, "principal:"+id))
	if err != nil {
		t.Fatalf("create break-glass principal %q: %v", id, err)
	}

	addGroupFloorPasskey(t, s, at, id)

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.NamespaceObject(ns.Name), ID: "grt-" + id,
		Role: access.RoleAdmin, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}
	entry := serverEntryInNamespace(at, ns.Name, "grant:grt-"+id)
	if err := s.CreateGrant(t.Context(), grant, ns.Fence(), entry, nil); err != nil {
		t.Fatalf("create grant of %q: %v", id, err)
	}
}

// namespaceWorkingCount returns the count of working break-glass accounts of
// the namespace ns at the time at.
func namespaceWorkingCount(t *testing.T, s *Store, at time.Time, ns namespace.Name) int64 {
	t.Helper()

	n, err := s.CountWorkingBreakGlassInNamespace(t.Context(), ns, at)
	if err != nil {
		t.Fatalf("count the working accounts of %q: %v", ns, err)
	}

	return n
}

// TestGuardBreakGlassGroupDeleteRefusesNamespaceScope is the deletion case of
// the namespace scope: a group holds the role admin on team-a and gives one
// of the two working team-a accounts that role through its membership. The
// membership of the namespace person is a direct group_members row, because
// AddMember refuses a principal of a namespace. Deleting the group lowers the
// count of team-a from two to one, below FloorWorkingPaths, so the store
// refuses the deletion, and the group, its memberships and its grants stay.
// Skips without a PostgreSQL database.
//
// Catches the mutation where breakGlassGroupScopes keeps only the
// installation scope (counts && scope == ""): with the mutation, the team-a
// scope is not recorded, so no floor check runs and the deletion wrongly
// commits.
func TestGuardBreakGlassGroupDeleteRefusesNamespaceScope(t *testing.T) {
	t.Parallel()

	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL group scope check", agentChecksURL)
	}

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	s, err := Open(t.Context(), pgtest.MigratedURL(t, base))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)

	seedGroupFloorAdministrator(t, s, at)

	ns := seedGroupFloorNamespace(t, s, at, "team-a")

	groupID := "grp-team-a"
	seedGroupFloorGroup(t, s, at, groupID)
	seedGroupFloorNamespaceGrant(t, s, ns, "grt-"+groupID, groupID)

	seedGroupFloorNamespaceMember(t, s, ns, groupID, "prn-bg-team-a")
	seedGroupFloorNamespaceWorker(t, s, ns, "prn-bg-team-a-direct")

	if got := namespaceWorkingCount(t, s, at, ns.Name); got != 2 {
		t.Fatalf("working accounts of team-a before the deletion = %d, want 2", got)
	}

	err = s.DeleteGroup(t.Context(), groupID, storetest.ServerChange(at, "group:"+groupID))
	if !errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("delete the team-a admin group = %v, want %v", err, principal.ErrNoWorkingBreakGlass)
	}

	if _, getErr := s.GetGroup(t.Context(), groupID); getErr != nil {
		t.Fatalf("get group after the refused deletion = %v, want the group to stay", getErr)
	}

	_, total, listErr := s.ListMembers(t.Context(), groupID, principal.Query{
		After: "", Low: "", High: "", Limit: 1, InstallationOnly: false,
	})
	if listErr != nil || total != 1 {
		t.Fatalf("members after the refused deletion = %d, %v; want 1 and no error", total, listErr)
	}

	if _, grantErr := s.GetGrant(t.Context(), "grt-"+groupID); grantErr != nil {
		t.Fatalf("get grant after the refused deletion = %v, want the grant to stay", grantErr)
	}

	if got := namespaceWorkingCount(t, s, at, ns.Name); got != 2 {
		t.Fatalf("working accounts of team-a after the refused deletion = %d, want 2", got)
	}
}
