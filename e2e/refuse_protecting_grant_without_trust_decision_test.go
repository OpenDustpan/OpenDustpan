//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
)

// checkProtectingGrant grants the operator role to the group that reads, which has a
// member from the directory, with the access token of a site administrator. The
// server refuses the grant with no decision on the trust of the group and stores
// nothing. The same grant with a decision is stored, and the group shows the
// trust.
func checkProtectingGrant(ctx context.Context, t *testing.T, env *e2e.Env, g dirGroups) {
	t.Helper()

	type groupState struct {
		Trust     *groupTrust `json:"identityProviderTrust"`
		Protected bool        `json:"protected"`
	}

	id := g.ids[claimReaders]
	read := principalStep{http.MethodGet, "/api/server/groups/" + id, "", http.StatusOK}
	body := `{"subject":"group:` + id + `#member","role":"` + access.RoleInstallationOperator + `"`

	var refused struct {
		Message   string `json:"message"`
		ErrorCode string `json:"errorCode"`
	}

	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/grants", body + `}`, http.StatusBadRequest,
	}, &refused)

	if refused.ErrorCode != "access.trust-decision-required" ||
		!strings.Contains(refused.Message, "trustIdentityProvider") {
		t.Fatalf("refusal of a protecting grant = %+v, want the code and the name of the field", refused)
	}

	var state groupState
	principalCallWithToken(ctx, t, env, read, &state)

	if state.Protected || state.Trust != nil {
		t.Fatalf("group after a refused grant = %+v, want no protection and no trust", state)
	}

	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/grants", body + `,"trustIdentityProvider":true}`, http.StatusCreated,
	}, nil)
	principalCallWithToken(ctx, t, env, read, &state)

	if !state.Protected || state.Trust == nil || state.Trust.SetBy != "admin" {
		t.Fatalf("group after the grant with a decision = %+v, want protection and the trust of admin", state)
	}
}
