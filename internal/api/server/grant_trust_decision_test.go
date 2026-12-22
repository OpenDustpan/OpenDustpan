package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// providerGroup makes a group with one member that the identity provider added.
func (f accessFixture) providerGroup(t *testing.T) string {
	t.Helper()

	id := f.trustGroup(t)
	f.seed(t, "ivo", "", identity.Object{})

	ivo, err := f.store.GetPrincipalBySubject(t.Context(), "ivo")
	if err != nil {
		t.Fatalf("read ivo: %v", err)
	}

	allow := func(context.Context, principal.GroupReads) error { return nil }

	err = f.store.AddMember(t.Context(), principal.Membership{
		AddedAt:     time.Unix(1, 0),
		SuspendedAt: time.Time{},
		GroupID:     id,
		PrincipalID: ivo.ID,
		Source:      principal.MembershipSourceClaim,
		SourceID:    "corp",
		State:       principal.MembershipStateActive,
		Pinned:      false,
	}, storetest.ServerChange(time.Unix(1, 0), "group:"+id), allow, nil)
	if err != nil {
		t.Fatalf("add the member: %v", err)
	}

	return id
}

// refuseTrustValues sends the grant of body with each value that is no decision.
func (f accessFixture) refuseTrustValues(t *testing.T, body string) {
	t.Helper()

	for _, bad := range []string{`"yes"`, `1`, `[]`, `{}`, `null`} {
		f.as(t, "admin", apiCall{
			http.MethodPost,
			"/api/server/grants",
			body + `,"trustIdentityProvider":` + bad + `}`,
			http.StatusBadRequest,
		}, nil)
	}

	// A null is refused for a principal too, where no decision is needed.
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"principal:prn-ivo","role":"` + access.RoleViewer + `","trustIdentityProvider":null}`,
		http.StatusBadRequest,
	}, nil)
}

// TestProtectingGrantAsksForATrustDecision proves the refusal and the decision
// through the API: the grant with no decision answers 400 with the code, stores
// nothing and writes a failure entry. The same grant with a decision is stored.
func TestProtectingGrantAsksForATrustDecision(t *testing.T) {
	t.Parallel()

	for _, decision := range []string{"true", "false"} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			id := f.providerGroup(t)
			body := `{"subject":"group:` + id + `#member","role":"` + access.RoleInstallationOperator + `"`

			var refused struct {
				Message   string `json:"message"`
				ErrorCode string `json:"errorCode"`
			}

			f.as(
				t,
				"admin",
				apiCall{http.MethodPost, "/api/server/grants", body + `}`, http.StatusBadRequest},
				&refused,
			)

			if refused.ErrorCode != errcode.AccessTrustDecisionRequired ||
				!strings.Contains(refused.Message, "trustIdentityProvider") {
				t.Fatalf("refusal = %+v, want the code and the name of the field", refused)
			}

			e := auditEntryOf(t, f, "admin", identity.ActionServerManageAccess, audit.OutcomeFailure)
			if e.Reason != errcode.AccessTrustDecisionRequired {
				t.Fatalf("reason of the entry = %q, want the code", e.Reason)
			}

			var group groupDoc
			f.as(t, "admin", apiCall{http.MethodGet, "/api/server/groups/" + id, "", http.StatusOK}, &group)

			if group.Protected {
				t.Fatal("a refused grant protects the group")
			}

			f.refuseTrustValues(t, body)

			f.as(t, "admin", apiCall{
				http.MethodPost,
				"/api/server/grants",
				body + `,"trustIdentityProvider":` + decision + `}`,
				http.StatusCreated,
			}, nil)

			if got := f.trustOf(t, id); (got.Trust != nil) != (decision == "true") {
				t.Fatalf("trust = %+v after the decision %s", got.Trust, decision)
			}
		})
	}
}

// TestRefusedTrustDecisionIsInTheAuditLog proves that a decision of a caller that
// may grant the role, but may not change the trust, writes a denied entry with
// the action of a trust change.
func TestRefusedTrustDecisionIsInTheAuditLog(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	id := f.providerGroup(t)
	f.seed(t, "gm", access.RoleInstallationOperator, identity.ServerObject())

	var role struct {
		ID string `json:"id"`
	}

	f.as(t, "admin", apiCall{
		http.MethodPost,
		"/api/server/roles",
		`{"name":"granter","actions":["server:manage-access"]}`,
		http.StatusCreated,
	}, &role)
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-gm","role":"` + role.ID + `"}`,
		http.StatusCreated,
	}, nil)
	f.as(t, "gm", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"group:` + id + `#member","role":"` + access.RoleInstallationOperator +
			`","trustIdentityProvider":true}`,
		http.StatusForbidden,
	}, nil)

	e := auditEntryOf(t, f, "gm", identity.ActionServerManageSignIn, audit.OutcomeDenied)
	failed := auditEntryOf(t, f, "gm", identity.ActionServerManageAccess, audit.OutcomeFailure)

	for _, reason := range []string{e.Reason, failed.Reason} {
		if !strings.Contains(reason, "trust of the group") || !strings.Contains(reason, "server:manage-sign-in") {
			t.Fatalf("reason = %q, want the decision on the trust and the missing action", reason)
		}
	}

	if got := f.trustOf(t, id); got.Trust != nil {
		t.Fatalf("trust = %+v after a refused decision", got.Trust)
	}
}

// TestEachCauseOfARefusedDecisionHasItsEntry proves that a refusal for the
// missing action does not hide the next refusal for the missing reach.
func TestEachCauseOfARefusedDecisionHasItsEntry(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	id := f.providerGroup(t)
	f.seed(t, "gm", access.RoleInstallationOperator, identity.ServerObject())

	var granter, signIn roleDoc

	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/roles", `{"name":"granter","actions":["server:manage-access"]}`,
		http.StatusCreated,
	}, &granter)
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/roles", `{"name":"trust","actions":["server:manage-sign-in"]}`,
		http.StatusCreated,
	}, &signIn)
	f.seedReachGrant(t, "grt-gm-granter", "gm", granter.ID, identity.ServerObject())

	refused := apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"group:` + id + `#member","role":"` + access.RoleInstallationOperator +
			`","trustIdentityProvider":true}`,
		http.StatusForbidden,
	}
	f.as(t, "gm", refused, nil)

	f.seedReachGrant(t, "grt-gm-trust", "gm", signIn.ID, identity.ServerObject())
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"group:` + id + `#member","role":"` + access.RoleSiteAdministrator +
			`","trustIdentityProvider":false}`,
		http.StatusCreated,
	}, nil)
	f.as(t, "gm", refused, nil)

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	reasons := make(map[string]bool)

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Subject == "gm" && e.Outcome == audit.OutcomeDenied {
			reasons[e.Reason] = true
		}
	}

	if len(reasons) != 2 {
		t.Fatalf("denied reasons = %v, want the missing action and the missing reach", reasons)
	}
}
