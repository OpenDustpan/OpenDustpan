package storetest

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// revExpiryEntries returns the audit entries of the installation scope that
// name the temporary administrator id, oldest first. The entry of the creation
// of the record is the first of them.
func revExpiryEntries(t *testing.T, s RevocationStore, id string) []audit.Entry {
	t.Helper()

	page, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	var out []audit.Entry

	for i := range page.Entries {
		if page.Entries[i].Object == tempadmin.Ref(id) {
			out = append(out, page.Entries[i])
		}
	}

	// The page holds the newest entry first.
	slices.Reverse(out)

	return out
}

// testExpiryKeepsLastBreakGlass proves that the live expiry of a temporary
// administrator never takes the last enabled break-glass account of its scope.
// The account A is a temporary administrator and the only break-glass person
// of the scope of tc.target. It holds a grant, a token and a group
// membership. An enabled break-glass account of another scope (tc.bystander)
// does not count. The expiry ends the record, and it keeps A enabled with its
// grant, token and membership, and the audit log holds one entry with the
// outcome denied and the reason principal.no-working-break-glass. The test
// fails when the update of the expiry has no condition for the last account
// (A is then disabled), and when the steps after the update revoke what the
// kept account holds.
func testExpiryKeepsLastBreakGlass(t *testing.T, s RevocationStore, tc breakGlassScopeCase) {
	t.Helper()

	revNamespaceNamed(t, s, "team")
	revNamespaceNamed(t, s, "other")

	const a, bystander = "prn-expiry-a", "prn-expiry-bystander"

	revBreakGlassIn(t, s, a, tc.target)
	revBreakGlassIn(t, s, bystander, tc.bystander)
	revBreakGlassTempAdmin(t, s, a)

	obj, fence := identity.ServerObject(), revNoFence()
	if tc.target != "" {
		obj, fence = identity.NamespaceObject(tc.target), namespace.Fence{Namespace: tc.target, FailoverVersion: 1}
	}

	revMustGrantFor(t, s, revGrantSpec{id: "grt-" + a, holder: a, obj: obj}, fence)
	revMustToken(t, s, revToken("tok-"+a, a, accesstoken.KindPersonal), 200)

	// A principal of a namespace cannot be a member of a group.
	if tc.target == "" {
		revMustGroupWithMembers(t, s, "grp-expiry", a)
	}

	if err := s.ExpireTempAdmin(t.Context(), a, revEntry(tempadmin.Ref(a), revAt(10))); err != nil {
		t.Fatalf("expiry of the last break-glass account: %v", err)
	}

	record, err := s.GetTempAdmin(t.Context(), a)
	if err != nil || record.EndedAt.IsZero() {
		t.Fatalf("record of %s = %+v, %v, want an ended record", a, record, err)
	}

	if got := countEnabledBreakGlass(t, s, a); got != 1 {
		t.Fatalf("the last break-glass account is enabled %d times after its expiry, want 1", got)
	}

	revGrantLive(t, s, "grt-"+a)
	revTokenActive(t, s, "tok-"+a)

	if tc.target == "" {
		revWantActiveGroups(t, s, a, []string{"grp-expiry"})
	}

	entries := revExpiryEntries(t, s, a)
	if len(entries) != 2 {
		t.Fatalf("audit entries of %s = %d, want 2: the creation and the expiry that kept the account", a, len(entries))
	}

	kept := entries[1]
	if kept.Outcome != audit.OutcomeDenied || kept.Reason != maintenance.ReasonNoWorkingBreakGlass {
		t.Fatalf("entry of the expiry = outcome %q, reason %q; want denied, %q",
			kept.Outcome, kept.Reason, maintenance.ReasonNoWorkingBreakGlass)
	}
}

// testExpiryDisablesBreakGlassWithAnother proves the other side: a break-glass
// temporary administrator that is not the last one of its scope loses its
// access at the expiry, as before. The scope holds A, a temporary
// administrator, and B. The expiry of A disables A and takes its grant and
// token, and its entry has the outcome success. The test fails when the keep
// rule refuses an expiry that leaves another enabled account.
func testExpiryDisablesBreakGlassWithAnother(t *testing.T, s RevocationStore) {
	t.Helper()

	const a, b = "prn-expiry-a", "prn-expiry-b"

	revBreakGlass(t, s, a)
	revBreakGlass(t, s, b)
	revBreakGlassTempAdmin(t, s, a)
	revMustGrantFor(t, s, revGrantSpec{id: "grt-" + a, holder: a, obj: identity.ServerObject()}, revNoFence())
	revMustToken(t, s, revToken("tok-"+a, a, accesstoken.KindPersonal), 201)

	if err := s.ExpireTempAdmin(t.Context(), a, revEntry(tempadmin.Ref(a), revAt(10))); err != nil {
		t.Fatalf("expiry of a break-glass account with another enabled: %v", err)
	}

	if got := countEnabledBreakGlass(t, s, a, b); got != 1 {
		t.Fatalf("enabled break-glass accounts after the expiry = %d, want 1 (B)", got)
	}

	revPrincipalDisabled(t, s, a)
	revGrantRevoked(t, s, "grt-"+a)
	revTokenRevoked(t, s, "tok-"+a)
	revUpdatedAtIsDisabledAt(t, s, a)

	entries := revExpiryEntries(t, s, a)
	if len(entries) != 2 || entries[1].Outcome != audit.OutcomeSuccess || entries[1].Reason != "" {
		t.Fatalf("entries of %s = %+v, want the creation and an expiry with the outcome success and no reason",
			a, entries)
	}
}

// revUpdatedAtIsDisabledAt fails the test when the principal id has an update
// time other than its disable time. A disable changes the row, so both times
// must be the same, as for DisablePrincipal.
func revUpdatedAtIsDisabledAt(t *testing.T, s RevocationStore, id string) {
	t.Helper()

	got, err := s.GetPrincipal(t.Context(), id)
	if err != nil {
		t.Fatalf("get principal %q: %v", id, err)
	}

	if !got.UpdatedAt.Equal(got.DisabledAt) {
		t.Fatalf("principal %q has updated at %v and disabled at %v, want the same time",
			id, got.UpdatedAt, got.DisabledAt)
	}
}
