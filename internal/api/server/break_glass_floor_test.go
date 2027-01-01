package server_test

import (
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// seedNamespaceBreakGlass seeds a break-glass person of the namespace ns with
// a passkey and a current admin grant on ns. The grant ID is
// "grt-seed-<subject>".
func (f accessFixture) seedNamespaceBreakGlass(t *testing.T, ns namespace.Name, subject string) {
	t.Helper()

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	id := "prn-" + subject
	obj := identity.NamespaceObject(ns)
	fence, entry := storetest.GrantWrite(t, f.store, obj, at, "principal:"+id)

	prn := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
		ID: id, Subject: subject, DisplayName: "", Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: true,
	}
	if err := f.store.CreateNamespacePrincipal(t.Context(), prn, fence, entry); err != nil {
		t.Fatalf("seed namespace break-glass principal: %v", err)
	}

	passkey := mfa.Passkey{
		CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + subject, PersonID: id, Name: "key",
		CredentialID: []byte("credential-" + subject), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
	_, addErr := f.store.AddPasskey(
		t.Context(),
		passkey,
		0,
		storetest.ServerChange(at, "passkey:"+passkey.ID),
	)
	if addErr != nil {
		t.Fatalf("seed passkey: %v", addErr)
	}

	f.grant(t, subject, access.RoleAdmin, obj)
}

// seedWorkingBreakGlass seeds a break-glass person with a passkey and a
// current grant of the site administrator role. The grant ID is
// "grt-seed-<subject>".
func (f accessFixture) seedWorkingBreakGlass(t *testing.T, subject string) {
	t.Helper()

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	id := "prn-" + subject

	prn := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
		ID: id, Subject: subject, DisplayName: "", Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}
	if err := f.store.CreatePrincipal(t.Context(), prn, storetest.ServerChange(at, "principal:"+id)); err != nil {
		t.Fatalf("seed break-glass principal: %v", err)
	}

	passkey := mfa.Passkey{
		CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + subject, PersonID: id, Name: "key",
		CredentialID: []byte("credential-" + subject), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
	_, addErr := f.store.AddPasskey(
		t.Context(),
		passkey,
		0,
		storetest.ServerChange(at, "passkey:"+passkey.ID),
	)
	if addErr != nil {
		t.Fatalf("seed passkey: %v", addErr)
	}

	f.grant(t, subject, access.RoleSiteAdministrator, identity.ServerObject())
}

// TestBreakGlassFloorOtherWrites proves that the revoke of a grant that
// leaves fewer than two working break-glass accounts answers 409 with the
// catalog code, keeps the grant, and writes one failure entry with the same
// code as its reason. A revoke that leaves two accounts, and the revoke of the
// grant of a person who is no break-glass account, work.
func TestBreakGlassFloorOtherWrites(t *testing.T) {
	t.Parallel()

	t.Run("revoke below the floor", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedWorkingBreakGlass(t, "bg-a")
		f.seedWorkingBreakGlass(t, "bg-b")

		var answer errorAnswer

		f.as(
			t,
			"boss",
			apiCall{http.MethodDelete, "/api/server/grants/grt-seed-bg-a", "", http.StatusConflict},
			&answer,
		)

		if answer.ErrorCode != errcode.PrincipalNoWorkingBreakGlass {
			t.Fatalf("error code = %q, want %q", answer.ErrorCode, errcode.PrincipalNoWorkingBreakGlass)
		}

		if _, err := f.store.GetGrant(t.Context(), "grt-seed-bg-a"); err != nil {
			t.Fatalf("grant after the refused revoke: %v, want the grant to stay current", err)
		}

		wantOneBreakGlassRefusal(t, f, "grant:grt-seed-bg-a")
	})

	t.Run("revoke that leaves two", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedWorkingBreakGlass(t, "bg-a")
		f.seedWorkingBreakGlass(t, "bg-b")
		f.seedWorkingBreakGlass(t, "bg-c")

		f.as(t, "boss", apiCall{http.MethodDelete, "/api/server/grants/grt-seed-bg-a", "", http.StatusNoContent}, nil)
	})

	t.Run("namespace revoke below the floor", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seedNamespaceBreakGlass(t, "acme", "bg-a")
		f.seedNamespaceBreakGlass(t, "acme", "bg-b")

		var answer errorAnswer

		f.as(
			t,
			"alice",
			apiCall{http.MethodDelete, "/api/server/namespaces/acme/grants/grt-seed-bg-a", "", http.StatusConflict},
			&answer,
		)

		if answer.ErrorCode != errcode.PrincipalNoWorkingBreakGlass {
			t.Fatalf("error code = %q, want %q", answer.ErrorCode, errcode.PrincipalNoWorkingBreakGlass)
		}

		if _, err := f.store.GetGrant(t.Context(), "grt-seed-bg-a"); err != nil {
			t.Fatalf("grant after the refused revoke: %v, want the grant to stay current", err)
		}

		wantOneRefusalInScope(t, f, "acme", "grant:grt-seed-bg-a")
	})

	t.Run("revoke of another grant", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seed(t, "ops", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedWorkingBreakGlass(t, "bg-a")
		f.seedWorkingBreakGlass(t, "bg-b")

		f.as(t, "boss", apiCall{http.MethodDelete, "/api/server/grants/grt-seed-ops", "", http.StatusNoContent}, nil)
	})
}

// wantOneBreakGlassRefusal fails the test unless the scope @server holds
// exactly one failure entry of the grant management on object, with the reason
// principal.no-working-break-glass.
func wantOneBreakGlassRefusal(t *testing.T, f accessFixture, object string) {
	t.Helper()

	wantOneRefusalInScope(t, f, audit.ServerScope, object)
}

// wantOneRefusalInScope fails the test unless the scope holds exactly one
// failure entry of a grant management on object, with the reason
// principal.no-working-break-glass.
func wantOneRefusalInScope(t *testing.T, f accessFixture, scope namespace.Name, object string) {
	t.Helper()

	listing, err := f.store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	var failures []audit.Entry

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Outcome == audit.OutcomeFailure && (e.Action == string(identity.ActionServerManageAccess) ||
			e.Action == string(identity.ActionNamespaceManageAccess)) && e.Object == object {
			failures = append(failures, *e)
		}
	}

	if len(failures) != 1 {
		t.Fatalf("failure entries of the revoke on %s = %+v, want one", object, failures)
	}

	if failures[0].Reason != errcode.PrincipalNoWorkingBreakGlass {
		t.Fatalf("reason = %q, want %q", failures[0].Reason, errcode.PrincipalNoWorkingBreakGlass)
	}
}
