package accesstest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// expiredInstallationGrant stores a grant on the installation that has ended
// at minute 5, and returns it.
func expiredInstallationGrant(t *testing.T, s access.Store) access.Grant {
	t.Helper()

	expiry := at(5)
	g := newGrant("grt-inst-guard", principalSubject("prn-a"), access.RoleViewer, identity.ServerObject())
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	return g
}

// checkNothingEnded checks that the grant g still exists and that the scope
// @server holds no entry of the sweep.
func checkNothingEnded(t *testing.T, s access.Store, g access.Grant) {
	t.Helper()

	got, err := s.GetGrant(t.Context(), g.ID)
	if err != nil {
		t.Fatalf("GetGrant: %v", err)
	}

	if got.ID != g.ID {
		t.Fatalf("grant after the refused call = %q, want %q", got.ID, g.ID)
	}

	if n := len(housekeepingEntries(t, s, audit.ServerScope)); n != 0 {
		t.Fatalf("entries in @server after the refused call = %d, want 0", n)
	}
}

func testExpireGrantInstallationFenceRefused(t *testing.T, s access.Store) {
	t.Helper()

	g := expiredInstallationGrant(t, s)

	call := expiryOf(namespace.Fence{Namespace: "", FailoverVersion: 1})
	call.Entry = scoped(call.Entry, audit.ServerScope)
	call.Entry.Subject = "housekeeping:grant-expiry"

	ids, err := expireGrants(t, s, call)
	if !errors.Is(err, access.ErrInvalid) {
		t.Fatalf("ExpireGrants with a fence of version 1 for the installation: err = %v, want ErrInvalid", err)
	}

	if len(ids) != 0 {
		t.Fatalf("ended IDs = %v, want none", ids)
	}

	checkNothingEnded(t, s, g)
}

func testExpireGrantInstallationEntryRefused(t *testing.T, s access.Store) {
	t.Helper()

	g := expiredInstallationGrant(t, s)

	// The entry names the namespace acme, not the scope @server.
	call := expiryOf(namespace.Fence{Namespace: "", FailoverVersion: 0})
	call.Entry.Subject = "housekeeping:grant-expiry"

	ids, err := expireGrants(t, s, call)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("ExpireGrants with an entry of another scope: err = %v, want ErrInvalidEntry", err)
	}

	if len(ids) != 0 {
		t.Fatalf("ended IDs = %v, want none", ids)
	}

	checkNothingEnded(t, s, g)
}

// testExpireGrantInstallationEntryRefusedNoDue checks the entry guard of the
// installation call alone: no grant is due, so no per-grant entry write can
// repeat the check. The call must still refuse the entry of another scope.
func testExpireGrantInstallationEntryRefusedNoDue(t *testing.T, s access.Store) {
	t.Helper()

	// The entry names the namespace acme, not the scope @server.
	call := expiryOf(namespace.Fence{Namespace: "", FailoverVersion: 0})
	call.Entry.Subject = "housekeeping:grant-expiry"

	ids, err := expireGrants(t, s, call)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("ExpireGrants with an entry of another scope and no due grant: err = %v, want ErrInvalidEntry", err)
	}

	if len(ids) != 0 {
		t.Fatalf("ended IDs = %v, want none", ids)
	}

	if n := len(housekeepingEntries(t, s, audit.ServerScope)); n != 0 {
		t.Fatalf("entries in @server after the refused call = %d, want 0", n)
	}
}

// testActsAsDropsExpiredGrant checks that the read of the act-as rights of a
// group, as a store gives it to a membership write, does not count a grant
// that has ended, and counts a grant that has not.
func testActsAsDropsExpiredGrant(t *testing.T, s access.Store) {
	t.Helper()

	ps, isPrincipals := s.(principal.Store)
	if !isPrincipals {
		t.Skip("the store keeps no principals")
	}

	seedCaller(t, ps)

	ended := at(5)
	gone := newGrant("grt-acts-gone", opsGroup1(), access.RoleTokenManager, identity.PrincipalObject("prn-gone"))
	gone.ExpiresAt = &ended
	mustCreateGrant(t, s, gone)

	later := time.Date(2999, time.January, 1, 0, 0, 0, 0, time.UTC)
	live := newGrant("grt-acts-live", opsGroup1(), access.RoleTokenManager, identity.PrincipalObject("prn-live"))
	live.ExpiresAt = &later
	mustCreateGrant(t, s, live)

	var got []string

	more := func(ctx context.Context, r principal.GroupReads) ([]audit.Change, error) {
		var err error

		got, err = r.ActsAs(ctx, "grp-1")

		return nil, err
	}

	newcomer := principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), ID: "prn-new", Subject: "newcomer", DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
		DisabledAt: time.Time{},
	}
	if err := ps.CreatePrincipal(t.Context(), newcomer, entry()); err != nil {
		t.Fatalf("create principal: %v", err)
	}

	m := principal.Membership{
		AddedAt: at(2), SuspendedAt: time.Time{}, GroupID: "grp-1", PrincipalID: "prn-new",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	allow := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })

	if err := ps.AddMember(t.Context(), m, entry(), allow, more); err != nil {
		t.Fatalf("add member: %v", err)
	}

	want := identity.PrincipalObject("prn-live").String()
	if len(got) != 1 || got[0] != want {
		t.Fatalf("ActsAs = %v, want only [%s]: a grant that has ended gives no act-as right", got, want)
	}
}

// The audit entry must name the namespace of the fence.
func testExpireGrantWrongEntry(t *testing.T, s access.Store) {
	t.Helper()

	call := expiryOf(fenceOf(t, s, "acme"))
	fenceOf(t, s, "beta")
	call.Entry = scoped(call.Entry, "beta")
	call.Entry.Subject = "housekeeping:grant-expiry"
	expiry := at(5)
	g := newGrant("grt-wrong-entry", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject("acme"))
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	acme := len(auditEntries(t, s, "acme"))
	beta := len(auditEntries(t, s, "beta"))
	ids, err := expireGrants(t, s, call)
	if !errors.Is(err, audit.ErrInvalidEntry) || len(ids) != 0 {
		t.Fatalf("ExpireGrants returned %d IDs and %v, want none and ErrInvalidEntry", len(ids), err)
	}
	if _, err := s.GetGrant(t.Context(), g.ID); err != nil {
		t.Fatalf("GetGrant after refusal: %v", err)
	}
	if len(auditEntries(t, s, "acme")) != acme || len(auditEntries(t, s, "beta")) != beta {
		t.Fatal("a refused call wrote an audit entry")
	}
}
