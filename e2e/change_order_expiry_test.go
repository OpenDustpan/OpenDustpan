//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

const changeOrderExpirySubject = "housekeeping:changeorder-expiry"

func TestChangeOrderExpiryAPI(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			var env *e2e.Env
			if e2e.UseBinaryServer() {
				env = e2e.NewEnv(t.Context(), t, e2e.NoCLI(), store)
			} else {
				env = e2e.NewEnvWithClaimTiming(t.Context(), t, store)
			}

			changeOrderExpiryScenario(t.Context(), t, env)
		})
	}
}

func changeOrderExpiryScenario(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	checkReady(ctx, t, env)

	var principal e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/server/principals/prn-housekeeping-changeorder-expiry", "", http.StatusOK,
	}, &principal)
	if principal.Subject != changeOrderExpirySubject || principal.Kind != "service" || principal.Source != "builtin" {
		t.Fatalf("housekeeping principal = %+v, want the built-in service principal", principal)
	}

	var unitID string
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "create the workspace for expiry", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + changeOrderWorkspace + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: workspaceID(&unitID),
	})

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/change-orders"
	createdAt := time.Now().UTC().Add(-31 * 24 * time.Hour).Truncate(time.Millisecond)
	first := env.SeedIdleChangeOrder(ctx, t, e2e.IdleChangeOrderInput{
		Namespace: e2e.Namespace,
		Tool:      "opentofu",
		UnitName:  changeOrderWorkspace,
		UnitID:    unitID,
		CreatedAt: createdAt,
	})
	env.StartChangeOrderReconcile(ctx, t, "e2e-changeorder-expiry-success")
	waitChangeOrderExpiryState(ctx, t, env, first, "expired")
	waitChangeOrderExpiryEntry(ctx, t, env, first, "success")

	second := env.SeedIdleChangeOrder(ctx, t, e2e.IdleChangeOrderInput{
		Namespace: e2e.Namespace,
		Tool:      "opentofu",
		UnitName:  changeOrderWorkspace,
		UnitID:    unitID,
		CreatedAt: createdAt,
	})
	grant := changeOrderExpiryGrant(ctx, t, env)
	if grant.ID == "" || grant.Subject != "principal:prn-housekeeping-changeorder-expiry" ||
		grant.Role != "housekeeping-changeorder-expiry" {
		t.Fatalf("expiry grant = %+v, want the stored namespace grant", grant)
	}
	changeOrderExpiryAccessReview(ctx, t, env, grant.ID)
	principalCall(ctx, t, env, principalStep{
		http.MethodDelete, "/api/server/grants/" + grant.ID, "", http.StatusNoContent,
	}, nil)
	if revoked := changeOrderExpiryGrant(ctx, t, env); revoked.ID != "" {
		t.Fatalf("revoked expiry grant is still listed: %+v", revoked)
	}

	env.StartChangeOrderReconcile(ctx, t, "e2e-changeorder-expiry-denied")
	waitChangeOrderExpiryEntry(ctx, t, env, second, "denied")
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "read the order after the revoked grant", Method: http.MethodGet,
		Path: base + "/" + second, Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc changeOrderDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.State != "planning" || doc.Version != 1 {
				return fmt.Errorf("%w: order after revoke %s, want planning at version 1", errChangeOrderDoc, body)
			}

			return nil
		},
	})
}

func changeOrderExpiryAccessReview(ctx context.Context, t *testing.T, env *e2e.Env, grantID string) {
	t.Helper()

	var review e2eReview
	principalCall(ctx, t, env, principalStep{
		http.MethodGet,
		"/api/dustpan/v1/namespaces/" + e2e.Namespace +
			"/access-review?subject=principal:prn-housekeeping-changeorder-expiry",
		"", http.StatusOK,
	}, &review)
	for i := range review.Grants {
		row := review.Grants[i]
		if row.GrantID != grantID {
			continue
		}
		if row.Subject != "principal:prn-housekeeping-changeorder-expiry" ||
			row.Role != "housekeeping-changeorder-expiry" || row.Object != e2e.Namespace {
			t.Fatalf("expiry access-review row = %+v, want the stored namespace grant", row)
		}

		return
	}
	t.Fatalf("access review does not list expiry grant %s: %+v", grantID, review.Grants)
}

func changeOrderExpiryGrant(ctx context.Context, t *testing.T, env *e2e.Env) e2eGrant {
	t.Helper()

	var list e2eGrantList
	principalCall(ctx, t, env, principalStep{
		http.MethodGet,
		"/api/server/namespaces/" + e2e.Namespace + "/grants?role=housekeeping-changeorder-expiry",
		"", http.StatusOK,
	}, &list)
	if len(list.Grants) > 1 {
		t.Fatalf("expiry grants = %d, want at most one", len(list.Grants))
	}
	if len(list.Grants) == 0 {
		return e2eGrant{ID: "", Subject: "", Role: "", Object: "", HolderName: "", HolderKind: ""}
	}

	return list.Grants[0]
}

func waitChangeOrderExpiryState(ctx context.Context, t *testing.T, env *e2e.Env, id, want string) {
	t.Helper()

	path := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/change-orders/" + id
	env.APIStepUntil(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "wait for the idle expiry", Method: http.MethodGet,
		Path: path, Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc changeOrderDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("%w: %s: %w", errChangeOrderDoc, body, err)
			}
			if doc.State != want || doc.Version != 2 || doc.ExpiresAt != "" {
				return fmt.Errorf("%w: state %s version %d expiresAt %q, want %s version 2 and no expiry time",
					errChangeOrderDoc, doc.State, doc.Version, doc.ExpiresAt, want)
			}

			return nil
		},
	}, nil, 240)
}

func waitChangeOrderExpiryEntry(ctx context.Context, t *testing.T, env *e2e.Env, id, outcome string) {
	t.Helper()

	env.APIStepUntil(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "wait for the expiry audit entry " + outcome, Method: http.MethodGet,
		Path: "/api/audit/entries?organization=" + e2e.Namespace + "&pageSize=200",
		Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var list changeOrderAuditDoc
			if err := json.Unmarshal([]byte(body), &list); err != nil {
				return fmt.Errorf("%w: audit %s: %w", errChangeOrderDoc, body, err)
			}
			for _, entry := range list.Entries {
				if entry.Action != "changeorder:expire" || entry.ObjectID != id {
					continue
				}
				if entry.Outcome != outcome || entry.Subject != changeOrderExpirySubject {
					return fmt.Errorf("%w: entry %+v, want outcome %s and subject %s",
						errChangeOrderDoc, entry, outcome, changeOrderExpirySubject)
				}

				return nil
			}

			return fmt.Errorf("%w: no changeorder:expire entry for %s with outcome %s", errChangeOrderDoc, id, outcome)
		},
	}, nil, 240)
}
