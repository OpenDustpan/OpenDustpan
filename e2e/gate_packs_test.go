//go:build e2e

package e2e_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestGatePackCatalog(t *testing.T) {
	t.Parallel()
	databases, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}
			checkGatePackAccess(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), db))
		})
	}
}

func checkGatePackAccess(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	principalCall(
		ctx,
		t,
		env,
		principalStep{http.MethodPost, "/api/server/namespaces", `{"name":"packtest"}`, http.StatusCreated},
		nil,
	)
	var reader e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("reader@example.com") + `","kind":"person"}`, http.StatusCreated,
	}, &reader)
	var grant e2eGrant
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/packtest/grants",
		`{"subject":"principal:` + reader.ID + `","role":"viewer"}`, http.StatusCreated,
	}, &grant)
	pat := env.PersonalToken(ctx, t, reader.ID, "packs")
	list := func(ns string, want int) string {
		t.Helper()
		status, body, err := env.ServerAPIStatusAs(
			ctx,
			pat.Secret,
			http.MethodGet,
			"/api/dustpan/v1/namespaces/"+ns+"/gate-packs",
			"",
		)
		if err != nil || status != want {
			t.Fatalf("list packs: status %d, want %d, error %v", status, want, err)
		}
		return body
	}
	if !strings.Contains(list("packtest", http.StatusOK), "designed against SOC 2 CC8.1") {
		t.Fatal("missing pack")
	}
	principalCall(
		ctx,
		t,
		env,
		principalStep{http.MethodDelete, "/api/server/grants/" + grant.ID, "", http.StatusNoContent},
		nil,
	)
	denied := list("packtest", http.StatusForbidden)
	if denied != list("unknown", http.StatusForbidden) || strings.Contains(denied, "change-plan") {
		t.Fatal("denial disclosed pack or namespace information")
	}

	if !e2e.UseBinaryServer() {
		checkPackDenial(t, env)
	}
}

func checkPackDenial(t *testing.T, env *e2e.Env) {
	t.Helper()
	entries, err := env.AuditEntries(t.Context(), "packtest")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range entries {
		entry := &entries[i]
		if entry.Action != string(identity.ActionNamespaceReadGates) {
			continue
		}
		count++
		const reason = "denied by policy on GET /api/dustpan/v1/namespaces/{namespace}/gate-packs"
		if entry.Outcome != audit.OutcomeDenied || entry.Reason != reason || len(entry.Changes) != 0 {
			t.Fatal("unexpected gate read entry")
		}
	}
	if count != 1 {
		t.Fatalf("gate read entries = %d, want 1", count)
	}
}

// TestGatePackCoverage checks that the report uses the real catalog test for
// the namespace route. Neither CLI sends a request for this list.
func TestGatePackCoverage(t *testing.T) {
	t.Parallel()
	const path = "/api/dustpan/v1/namespaces/{namespace}/gate-packs"
	route := e2e.RouteRef{Method: http.MethodGet, Path: path}
	allowed := e2e.CoverageAllowlist()
	if missing := e2e.UncoveredRoutes([]e2e.RouteRef{route}, allowed, nil); len(missing) != 0 {
		t.Fatalf("uncovered route: %s", route)
	}
	for _, entry := range allowed {
		if entry.Method == route.Method && entry.Path == path && entry.CoveringTest == "TestGatePackCatalog" {
			return
		}
	}
	t.Fatal("the starter pack list needs TestGatePackCatalog")
}
