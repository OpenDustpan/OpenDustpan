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

			auditEntryOf(t, f, "admin", identity.ActionServerManageAccess, audit.OutcomeFailure)

			var group groupDoc
			f.as(t, "admin", apiCall{http.MethodGet, "/api/server/groups/" + id, "", http.StatusOK}, &group)

			if group.Protected {
				t.Fatal("a refused grant protects the group")
			}

			for _, bad := range []string{`"yes"`, `1`, `[]`, `{}`} {
				f.as(t, "admin", apiCall{
					http.MethodPost,
					"/api/server/grants",
					body + `,"trustIdentityProvider":` + bad + `}`,
					http.StatusBadRequest,
				}, nil)
			}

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
