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

// seedFloorGroup stores the group grp-floor with the grant of the site
// administrator role, and one working break-glass person with a passkey and
// no direct grant for each subject. Each person is a member of the group, so
// the person works only through the group.
func (f accessFixture) seedFloorGroup(t *testing.T, subjects ...string) {
	t.Helper()

	ctx := t.Context()
	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	grp := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-floor", Name: "floor", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := f.store.CreateGroup(ctx, grp, storetest.ServerChange(at, "group:grp-floor")); err != nil {
		t.Fatalf("create the group: %v", err)
	}

	grant := access.Grant{
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-floor",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-floor"},
	}

	fence, e := storetest.GrantWrite(t, f.store, identity.ServerObject(), at, "grant:grt-floor")
	if err := f.store.CreateGrant(ctx, grant, fence, e, nil); err != nil {
		t.Fatalf("grant the group: %v", err)
	}

	for _, subject := range subjects {
		id := "prn-" + subject

		prn := principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
			ID: id, Subject: subject, DisplayName: "", Kind: principal.KindPerson,
			Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
		}
		if err := f.store.CreatePrincipal(ctx, prn, storetest.ServerChange(at, "principal:"+id)); err != nil {
			t.Fatalf("seed break-glass principal: %v", err)
		}

		passkey := mfa.Passkey{
			CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
			ID: "pky-" + subject, PersonID: id, Name: "key",
			CredentialID: []byte("credential-" + subject), PublicKey: mfatest.ValidPublicKey(),
			Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
		}
		if err := f.store.AddPasskey(ctx, passkey, storetest.ServerChange(at, "passkey:"+passkey.ID)); err != nil {
			t.Fatalf("seed passkey: %v", err)
		}

		mem := principal.Membership{
			AddedAt: at, SuspendedAt: time.Time{}, GroupID: "grp-floor", PrincipalID: id,
			Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
			Pinned: false,
		}
		change := storetest.ServerChange(at, "group:grp-floor#member:"+id)

		if err := f.store.AddMember(ctx, mem, change, nil); err != nil {
			t.Fatalf("add member: %v", err)
		}
	}
}

// wantOneGroupRefusal fails the test unless the scope @server holds exactly
// one denied entry of the group management on object, with the reason
// principal.no-working-break-glass.
func wantOneGroupRefusal(t *testing.T, f accessFixture, scope namespace.Name, object string) {
	t.Helper()

	listing, err := f.store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	var failures []audit.Entry

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionServerManageGroups) &&
			e.Object == object {
			failures = append(failures, *e)
		}
	}

	if len(failures) != 1 {
		t.Fatalf("denied entries of the group write on %s = %+v, want one", object, failures)
	}

	if failures[0].Reason != errcode.PrincipalNoWorkingBreakGlass {
		t.Fatalf("reason = %q, want %q", failures[0].Reason, errcode.PrincipalNoWorkingBreakGlass)
	}
}

// TestBreakGlassFloorGroupWrites proves that the removal of a member and the
// delete of a group, when they leave fewer than two working break-glass
// accounts, answer 409 with the catalog code, keep the member and the group,
// and write one denied entry with the same code as its reason. The same
// writes work when two accounts stay.
func TestBreakGlassFloorGroupWrites(t *testing.T) {
	t.Parallel()

	t.Run("remove a member below the floor", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		var answer errorAnswer

		f.as(t, "boss",
			apiCall{http.MethodDelete, "/api/server/groups/grp-floor/members/prn-bg-a", "", http.StatusConflict},
			&answer)

		if answer.ErrorCode != errcode.PrincipalNoWorkingBreakGlass {
			t.Fatalf("error code = %q, want %q", answer.ErrorCode, errcode.PrincipalNoWorkingBreakGlass)
		}

		if got := memberCountOf(t, f, "grp-floor"); got != 2 {
			t.Fatalf("members after the refused removal = %d, want 2", got)
		}

		wantOneGroupRefusal(t, f, audit.ServerScope, "group:grp-floor#member:prn-bg-a")
	})

	t.Run("delete a group below the floor", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		var answer errorAnswer

		f.as(t, "boss",
			apiCall{http.MethodDelete, "/api/server/groups/grp-floor", "", http.StatusConflict}, &answer)

		if answer.ErrorCode != errcode.PrincipalNoWorkingBreakGlass {
			t.Fatalf("error code = %q, want %q", answer.ErrorCode, errcode.PrincipalNoWorkingBreakGlass)
		}

		if _, err := f.store.GetGroup(t.Context(), "grp-floor"); err != nil {
			t.Fatalf("group after the refused delete: %v, want the group to stay", err)
		}

		wantOneGroupRefusal(t, f, audit.ServerScope, "group:grp-floor")
	})

	t.Run("remove a member that leaves two", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b", "bg-c")

		f.as(t, "boss",
			apiCall{http.MethodDelete, "/api/server/groups/grp-floor/members/prn-bg-a", "", http.StatusNoContent}, nil)
	})

	t.Run("delete a group when a direct grant keeps two", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")
		f.grant(t, "bg-a", access.RoleSiteAdministrator, identity.ServerObject())
		f.grant(t, "bg-b", access.RoleSiteAdministrator, identity.ServerObject())

		f.as(t, "boss", apiCall{http.MethodDelete, "/api/server/groups/grp-floor", "", http.StatusNoContent}, nil)
	})
}

// memberCountOf returns the number of current members of the group.
func memberCountOf(t *testing.T, f accessFixture, groupID string) int64 {
	t.Helper()

	_, total, err := f.store.ListMembers(t.Context(), groupID, principal.Query{
		After: "", Low: "", High: "", Limit: 1, InstallationOnly: false,
	})
	if err != nil {
		t.Fatalf("list members: %v", err)
	}

	return total
}
