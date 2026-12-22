//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// housekeepingErrorDoc is the body of an error answer of the installation API.
type housekeepingErrorDoc struct {
	ErrorCode string         `json:"errorCode"`
	ErrorArgs map[string]any `json:"errorArgs"`
}

// checkHousekeepingRefusals drives the path of the operator through the
// installation API: read the install grant of the token sweep, refuse a token
// of a housekeeping principal and a grant out of its purpose, revoke the
// grant of the token sweep, and grant it again.
func checkHousekeepingRefusals(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	const sweeper = "prn-housekeeping-token-sweep"

	var tokenErr housekeepingErrorDoc
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals/" + sweeper + "/tokens", `{"name":"refused"}`,
		http.StatusForbidden,
	}, &tokenErr)

	if tokenErr.ErrorCode != "principal.housekeeping" {
		t.Fatalf("token of a housekeeping principal: code %q, want principal.housekeeping", tokenErr.ErrorCode)
	}

	var grantErr housekeepingErrorDoc
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-housekeeping-artifact-sweep","role":"admin"}`,
		http.StatusUnprocessableEntity,
	}, &grantErr)

	if grantErr.ErrorCode != "access.grant-out-of-purpose" || grantErr.ErrorArgs["purpose"] != "artifact-sweep" {
		t.Fatalf("grant out of purpose: %+v, want access.grant-out-of-purpose of artifact-sweep", grantErr)
	}

	grant := tokenSweepGrant(ctx, t, env)
	if grant.ID == "" || grant.Subject != "principal:"+sweeper {
		t.Fatalf("install grant of the token sweep = %+v, want one grant of %s", grant, sweeper)
	}

	principalCall(ctx, t, env, principalStep{
		http.MethodDelete, "/api/server/grants/" + grant.ID, "", http.StatusNoContent,
	}, nil)

	if again := tokenSweepGrant(ctx, t, env); again.ID != "" {
		t.Fatalf("the revoked grant is still listed: %+v", again)
	}

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/grants",
		`{"subject":"principal:` + sweeper + `","role":"housekeeping-token-sweep"}`, http.StatusCreated,
	}, nil)

	if back := tokenSweepGrant(ctx, t, env); back.ID == "" {
		t.Fatal("the grant of the token sweep is not listed after the new grant")
	}
}

// tokenSweepGrant returns the grant of the role of the token sweep on the
// installation, or no grant.
func tokenSweepGrant(ctx context.Context, t *testing.T, env *e2e.Env) e2eGrant {
	t.Helper()

	var list e2eGrantList
	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/server/grants?role=housekeeping-token-sweep", "", http.StatusOK,
	}, &list)

	if len(list.Grants) > 1 {
		t.Fatalf("grants of the token sweep role = %d, want at most 1", len(list.Grants))
	}

	if len(list.Grants) == 0 {
		var none e2eGrant

		return none
	}

	return list.Grants[0]
}
