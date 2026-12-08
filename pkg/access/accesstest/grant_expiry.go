package accesstest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// expiryCall is one call of the access.GrantExpirer port.
type expiryCall struct {
	Entry audit.Entry
	Now   time.Time
	Limit int
	Fence namespace.Fence
}

// RunGrantExpiry executes the conformance suite of access.GrantExpirer.
func RunGrantExpiry(t *testing.T, newStore Factory) {
	t.Helper()

	cases := []struct {
		name string
		test func(t *testing.T, s access.Store)
	}{
		{name: "expired grant ends with expiry time and housekeeping subject", test: testExpireGrantEnds},
		{name: "future grant stays", test: testExpireGrantFutureStays},
		{name: "revoked grant keeps its first end", test: testExpireGrantRevokedKeepsEnd},
		{name: "grant of another namespace stays", test: testExpireGrantOtherNamespace},
		{name: "stale fence ends nothing", test: testExpireGrantStaleFence},
		{name: "limit bounds the count", test: testExpireGrantLimit},
		{name: "one audit entry holds the ended IDs", test: testExpireGrantAudit},
		{name: "created grant reads back with its expiry", test: testGrantExpiryRoundTrip},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// expireGrants calls the access.GrantExpirer port of s.
func expireGrants(t *testing.T, s access.Store, call expiryCall) ([]string, error) {
	t.Helper()

	xp, ok := s.(access.GrantExpirer)
	if !ok {
		t.Fatal("store does not implement access.GrantExpirer")
	}

	return xp.ExpireGrants(t.Context(), call.Fence, call.Now, call.Limit, call.Entry)
}

// auditEntries returns the audit entries of ns.
func auditEntries(t *testing.T, s access.Store, ns namespace.Name) []audit.Entry {
	t.Helper()

	l, ok := s.(audit.Store)
	if !ok {
		t.Fatal("store does not implement audit.Store")
	}

	listing, err := l.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List audit: %v", err)
	}

	return listing.Entries
}

// expiryOf returns a call of the suite on fence: the audit scope is "acme",
// the time is minute 10, and at most 10 grants end.
func expiryOf(fence namespace.Fence) expiryCall {
	e := entry()
	e.At = at(10)

	return expiryCall{Entry: scoped(e, "acme"), Now: at(10), Limit: 10, Fence: fence}
}

func testExpireGrantEnds(t *testing.T, s access.Store) {
	t.Helper()

	ctx := t.Context()
	ns := namespace.Name("acme")
	expiry := at(5)
	g := newGrant("grt-exp", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject(ns))
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	call := expiryOf(fenceOf(t, s, ns))
	call.Entry.Subject = "housekeeping:grant-expiry"
	ids, err := expireGrants(t, s, call)
	if err != nil {
		t.Fatalf("ExpireGrants: %v", err)
	}
	if !slices.Equal(ids, []string{g.ID}) {
		t.Fatalf("ended IDs = %v, want [%s]", ids, g.ID)
	}

	rows, _, err := reviewStore(t, s).ReviewGrants(ctx, access.ReviewQuery{
		Scope: access.ReviewScope{
			Object: identity.NamespaceObject(ns), Namespace: "", Containers: nil, Inside: nil, ContainerRoles: nil,
			TokenNamespace: "", TokenNamespaceRoles: nil, All: false,
		},
		Subject:   "",
		Principal: "",
		After:     access.ReviewKey{ID: "", MemberID: "", AtMs: 0, MemberAtMs: 0},
		AsOfMs:    at(30).UnixMilli(),
		FromMs:    0,
		ToMs:      at(30).UnixMilli(),
		Limit:     access.MaxLimit,
		History:   true,
		Expand:    false,
		Count:     true,
	})
	if err != nil {
		t.Fatalf("ReviewGrants: %v", err)
	}
	found := false
	for i := range rows {
		r := &rows[i]
		if r.Grant.ID != g.ID {
			continue
		}
		found = true
		if r.RevokedAt == nil || !r.RevokedAt.Equal(expiry) {
			t.Fatalf("revoked at = %v, want %v", r.RevokedAt, expiry)
		}
		if r.RevokedBy != "housekeeping:grant-expiry" {
			t.Fatalf("revoked by = %q, want housekeeping subject", r.RevokedBy)
		}
	}
	if !found {
		t.Fatalf("grant %s not found in history", g.ID)
	}
}

func testExpireGrantFutureStays(t *testing.T, s access.Store) {
	t.Helper()

	ctx := t.Context()
	ns := namespace.Name("acme")
	expiry := at(20)
	g := newGrant("grt-future", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject(ns))
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	ids, err := expireGrants(t, s, expiryOf(fenceOf(t, s, ns)))
	if err != nil {
		t.Fatalf("ExpireGrants: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("ended IDs = %v, want none", ids)
	}
	if _, err := s.GetGrant(ctx, g.ID); err != nil {
		t.Fatalf("GetGrant: %v", err)
	}
}

func testExpireGrantRevokedKeepsEnd(t *testing.T, s access.Store) {
	t.Helper()

	ctx := t.Context()
	ns := namespace.Name("acme")
	fence := fenceOf(t, s, ns)
	// The expiry is before the time of the call, so only the revoke keeps the
	// grant out of the sweep.
	expiry := at(8)
	g := newGrant("grt-rev", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject(ns))
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	rev := entry()
	rev.At = at(5)
	rev.Subject = "admin"
	if err := s.RevokeGrant(ctx, g.ID, fence, scoped(rev, ns), nil); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}

	ids, err := expireGrants(t, s, expiryOf(fence))
	if err != nil {
		t.Fatalf("ExpireGrants: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("ended IDs = %v, want none", ids)
	}

	rows, _, err := reviewStore(t, s).ReviewGrants(ctx, access.ReviewQuery{
		Scope: access.ReviewScope{
			Object: identity.NamespaceObject(ns), Namespace: "", Containers: nil, Inside: nil, ContainerRoles: nil,
			TokenNamespace: "", TokenNamespaceRoles: nil, All: false,
		},
		Subject:   "",
		Principal: "",
		After:     access.ReviewKey{ID: "", MemberID: "", AtMs: 0, MemberAtMs: 0},
		AsOfMs:    at(30).UnixMilli(),
		FromMs:    0,
		ToMs:      at(30).UnixMilli(),
		Limit:     access.MaxLimit,
		History:   true,
		Expand:    false,
		Count:     true,
	})
	if err != nil {
		t.Fatalf("ReviewGrants: %v", err)
	}
	for i := range rows {
		r := &rows[i]
		if r.Grant.ID != g.ID {
			continue
		}
		if r.RevokedAt == nil || !r.RevokedAt.Equal(at(5)) {
			t.Fatalf("revoked at = %v, want original %v", r.RevokedAt, at(5))
		}
		if r.RevokedBy != "admin" {
			t.Fatalf("revoked by = %q, want admin", r.RevokedBy)
		}
		return
	}
	t.Fatalf("grant %s not found", g.ID)
}

func testExpireGrantOtherNamespace(t *testing.T, s access.Store) {
	t.Helper()

	ctx := t.Context()
	acme := fenceOf(t, s, namespace.Name("acme"))
	fenceOf(t, s, namespace.Name("beta"))
	expiry := at(5)
	g := newGrant("grt-beta", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject("beta"))
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	ids, err := expireGrants(t, s, expiryOf(acme))
	if err != nil {
		t.Fatalf("ExpireGrants: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("ended IDs = %v, want none", ids)
	}
	if _, err := s.GetGrant(ctx, g.ID); err != nil {
		t.Fatalf("GetGrant: %v", err)
	}
}

func testExpireGrantStaleFence(t *testing.T, s access.Store) {
	t.Helper()

	ctx := t.Context()
	ns := namespace.Name("acme")
	fence := fenceOf(t, s, ns)
	expiry := at(5)
	g := newGrant("grt-stale", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject(ns))
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	stale := fence
	stale.FailoverVersion++

	_, err := expireGrants(t, s, expiryOf(stale))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("ExpireGrants stale fence err = %v, want ErrFenced", err)
	}
	if _, err := s.GetGrant(ctx, g.ID); err != nil {
		t.Fatalf("GetGrant after stale fence: %v", err)
	}
}

func testExpireGrantLimit(t *testing.T, s access.Store) {
	t.Helper()

	ns := namespace.Name("acme")
	expiry := at(5)
	for i := range 2 {
		g := newGrant("grt-lim-"+string(rune('a'+i)), principalSubject("prn-lim-"+string(rune('a'+i))),
			access.RoleViewer, identity.NamespaceObject(ns))
		g.ExpiresAt = &expiry
		mustCreateGrant(t, s, g)
	}

	call := expiryOf(fenceOf(t, s, ns))
	call.Limit = 1
	ids, err := expireGrants(t, s, call)
	if err != nil {
		t.Fatalf("ExpireGrants: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("ended IDs = %v, want 1 ID", ids)
	}
}

func testExpireGrantAudit(t *testing.T, s access.Store) {
	t.Helper()

	ns := namespace.Name("acme")
	expiry := at(5)
	g := newGrant("grt-aud", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject(ns))
	g.ExpiresAt = &expiry
	mustCreateGrant(t, s, g)

	call := expiryOf(fenceOf(t, s, ns))
	call.Entry.Subject = "housekeeping:grant-expiry"
	ids, err := expireGrants(t, s, call)
	if err != nil {
		t.Fatalf("ExpireGrants: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("ended IDs = %v, want 1", ids)
	}

	count := 0
	entries := auditEntries(t, s, ns)
	for i := range entries {
		if entries[i].Subject == "housekeeping:grant-expiry" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("audit entries from housekeeping = %d, want 1", count)
	}
}

func testGrantExpiryRoundTrip(t *testing.T, s access.Store) {
	t.Helper()

	ctx := t.Context()
	ns := namespace.Name("acme")
	_ = fenceOf(t, s, ns)

	noExpiry := newGrant("grt-noexp", principalSubject("prn-a"), access.RoleViewer, identity.NamespaceObject(ns))
	noExpiry.ExpiresAt = nil
	mustCreateGrant(t, s, noExpiry)
	got, err := s.GetGrant(ctx, noExpiry.ID)
	if err != nil {
		t.Fatalf("GetGrant no expiry: %v", err)
	}
	if got.ExpiresAt != nil {
		t.Fatalf("ExpiresAt = %v, want nil", got.ExpiresAt)
	}

	expiry := at(20)
	withExpiry := newGrant("grt-withexp", principalSubject("prn-a"), access.RoleAuditor, identity.NamespaceObject(ns))
	withExpiry.ExpiresAt = &expiry
	mustCreateGrant(t, s, withExpiry)
	got, err = s.GetGrant(ctx, withExpiry.ID)
	if err != nil {
		t.Fatalf("GetGrant with expiry: %v", err)
	}
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(expiry) {
		t.Fatalf("ExpiresAt = %v, want %v", got.ExpiresAt, expiry)
	}
}
