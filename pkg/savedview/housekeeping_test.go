package savedview_test

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/identity/identitytest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const cleanupSubject = "housekeeping:saved-view-cleanup"

// seedThreeNamespaces makes one view of ownerAna in each test namespace.
func seedThreeNamespaces(t *testing.T, store *memStore) {
	t.Helper()

	svc := newService(t, store)
	ana := callerOf(ownerAna, person("ana"))

	for _, ns := range []namespace.Name{"acme", "beta", "gamma"} {
		if _, err := svc.Create(t.Context(), ana, ns, "x", noQuery()); err != nil {
			t.Fatalf("create: %v", err)
		}
	}
}

// TestCleanupIsAttributed checks that each entry of the cleanup, with the
// outcome success and with the outcome denied, names the principal of the
// purpose and never the server.
func TestCleanupIsAttributed(t *testing.T) {
	t.Parallel()

	allowAcme := identitytest.NewPolicyAuthorizer(cleanupSubject, map[identity.Action][]string{
		identity.ActionViewDelete: {identity.NamespaceObject("acme").String()},
	})

	store := newMemStore()
	seedThreeNamespaces(t, store)

	store.fences, store.audits = nil, nil

	svc := newServiceWith(t, store, allowAcme)

	if _, err := svc.RemoveOwner(t.Context(), ownerAna); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("RemoveOwner = %v, want a denial for beta and gamma", err)
	}

	if len(store.audits) != 1 || len(store.denied) != 2 {
		t.Fatalf("entries = %d success and %d denied, want 1 and 2", len(store.audits), len(store.denied))
	}

	entries := slices.Concat(store.audits, store.denied)

	for i := range entries {
		e := &entries[i]
		if e.Subject != cleanupSubject || e.Subject == "@server" || e.PrincipalKind != audit.PrincipalKindService ||
			e.Action != "view:delete" || e.Validate() != nil {
			t.Errorf("entry %d = %+v, want the subject %s as a service", i, *e, cleanupSubject)
		}
	}
}

// TestRevokeStopsTheCleanup is the hostile table of the service layer: the
// authorizer refuses the cleanup, and the cleanup changes nothing and writes
// one denied entry for each namespace.
func TestRevokeStopsTheCleanup(t *testing.T) {
	t.Parallel()

	other, ok := principal.HousekeepingPurposeNamed("history-retention")
	if !ok {
		t.Fatal("no purpose history-retention")
	}

	tests := []struct {
		name  string
		authz identity.Authorizer
	}{
		{"no grant at all", identitytest.NewPolicyAuthorizer(cleanupSubject, nil)},
		{"the action of another purpose", identitytest.NewPolicyAuthorizer(cleanupSubject,
			map[identity.Action][]string{identity.ActionUnitRedact: {identity.ServerObject().String()}})},
		{"the grant of another principal", identitytest.NewPolicyAuthorizer(other.Subject(),
			map[identity.Action][]string{identity.ActionViewDelete: {identity.ServerObject().String()}})},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkRefusedCleanup(t, tc.authz)
		})
	}
}

// checkRefusedCleanup runs the cleanup with authz, which refuses it, and checks
// that it changed nothing and wrote one denied entry for each namespace.
func checkRefusedCleanup(t *testing.T, authz identity.Authorizer) {
	t.Helper()

	store := newMemStore()
	seedThreeNamespaces(t, store)

	store.fences, store.audits = nil, nil

	removed, err := newServiceWith(t, store, authz).RemoveOwner(t.Context(), ownerAna)
	if !errors.Is(err, identity.ErrDenied) || removed != 0 {
		t.Fatalf("RemoveOwner = %d, %v; want 0 and a denial", removed, err)
	}

	if len(store.views) != 3 || len(store.audits) != 0 || len(store.fences) != 0 {
		t.Fatalf("views %d, entries %d, fences %d; want 3, 0, 0: the denial must change nothing",
			len(store.views), len(store.audits), len(store.fences))
	}

	if len(store.denied) != 3 {
		t.Fatalf("denied entries = %d, want 3", len(store.denied))
	}

	for i := range store.denied {
		e := &store.denied[i]
		if e.Outcome != audit.OutcomeDenied || e.Subject != cleanupSubject || e.Action != "view:delete" ||
			e.Validate() != nil {
			t.Errorf("denied entry %d = %+v", i, *e)
		}
	}
}

// TestCleanupDeniesWhenTheAuthorizerFails checks that an authorizer error that
// is not a denial also stops the cleanup.
func TestCleanupDeniesWhenTheAuthorizerFails(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	seedThreeNamespaces(t, store)

	removed, err := newServiceWith(t, store, failingAuthorizer{}).RemoveOwner(t.Context(), ownerAna)
	if !errors.Is(err, errAuthorizer) || removed != 0 || len(store.views) != 3 {
		t.Fatalf("RemoveOwner = %d, %v with %d views; want 0, the authorizer error and 3 views",
			removed, err, len(store.views))
	}
}

// TestCleanupReportsAFailedDenialEntry checks that a denial entry that cannot
// be written is an error of the cleanup, and that the views stay.
func TestCleanupReportsAFailedDenialEntry(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	seedThreeNamespaces(t, store)

	svc := newServiceWithDenials(t, store, identitytest.NewPolicyAuthorizer(cleanupSubject, nil), failingLog{})

	removed, err := svc.RemoveOwner(t.Context(), ownerAna)
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errAppend) || removed != 0 || len(store.views) != 3 {
		t.Fatalf("RemoveOwner = %d, %v; want a denial and the append error, and 3 views", removed, err)
	}
}

// TestCleanupReachSetting runs the cleanup with the setting
// access.installationGrantsReachNamespaces true and false. The grants of the
// principal are on each namespace, so the setting does not change the result.
func TestCleanupReachSetting(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		reaches bool
	}{{"the setting is true", true}, {"the setting is false", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newStoredFixture(t, tc.reaches)
			f.namespace(t, "acme")
			f.owner(t)

			svc := f.service(t)
			f.makeViews(t, svc, "acme", 2)

			removed, err := svc.RemoveOwner(t.Context(), ownerAna)
			if err != nil || removed != 2 || f.viewsOf(t, "acme") != 0 {
				t.Fatalf("RemoveOwner = %d, %v; want 2 views removed", removed, err)
			}

			checkStoredEntries(t, f, "acme", audit.OutcomeSuccess, 2)
		})
	}
}

// TestRevokeOfTheStoredGrantStopsTheCleanup revokes the stored grant of the
// purpose on one namespace: the cleanup refuses that namespace only, and the
// grants of the other purposes do not stand in for it. The test runs with the
// setting true and false: a grant on the installation never decides it.
func TestRevokeOfTheStoredGrantStopsTheCleanup(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		reaches bool
	}{{"the setting is true", true}, {"the setting is false", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newStoredFixture(t, tc.reaches)
			f.namespace(t, "acme")
			f.namespace(t, "beta")
			f.owner(t)

			svc := f.service(t)
			f.makeViews(t, svc, "acme", 1)
			f.makeViews(t, svc, "beta", 1)

			purpose, _ := principal.HousekeepingPurposeNamed("saved-view-cleanup")
			f.revokeNamespaceGrant(t, "acme", purpose.NamespaceRole())

			removed, err := svc.RemoveOwner(t.Context(), ownerAna)
			if !errors.Is(err, identity.ErrDenied) || removed != 1 {
				t.Fatalf("RemoveOwner = %d, %v; want 1 removed and a denial for acme", removed, err)
			}

			if f.viewsOf(t, "acme") != 1 || f.viewsOf(t, "beta") != 0 {
				t.Fatalf("views acme %d, beta %d; want 1 and 0", f.viewsOf(t, "acme"), f.viewsOf(t, "beta"))
			}

			checkStoredEntries(t, f, "acme", audit.OutcomeDenied, 1)
			checkStoredEntries(t, f, "beta", audit.OutcomeSuccess, 1)
		})
	}
}

// checkStoredEntries checks that the scope ns holds want entries of view:delete
// with the outcome, and that each names the principal of the purpose.
func checkStoredEntries(t *testing.T, f *storedFixture, ns namespace.Name, outcome audit.Outcome, want int) {
	t.Helper()

	got := 0

	entries := f.entriesOf(t, ns)

	for i := range entries {
		e := &entries[i]
		if e.Action != "view:delete" {
			continue
		}

		if e.Subject != cleanupSubject || e.Outcome != outcome {
			t.Errorf("entry of %s = subject %q, outcome %q; want %q, %q",
				ns, e.Subject, e.Outcome, cleanupSubject, outcome)
		}

		got++
	}

	if got != want {
		t.Errorf("entries of view:delete in %s = %d, want %d", ns, got, want)
	}
}
