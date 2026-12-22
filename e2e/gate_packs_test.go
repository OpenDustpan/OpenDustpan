//go:build e2e

package e2e_test

import (
	"net/http"
	"slices"
	"strconv"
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
	checkPackInstall(t, env, pat.Secret)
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

// checkPackInstall installs a pack with a personal token. The viewer with the
// token reader may not install it. A namespace administrator may.
func checkPackInstall(t *testing.T, env *e2e.Env, reader string) {
	t.Helper()
	ctx := t.Context()
	call := func(token, method, path string, want int) string {
		t.Helper()
		status, body, err := env.ServerAPIStatusAs(ctx, token, method, "/api/dustpan/v1/namespaces/packtest"+path, "")
		if err != nil || status != want {
			t.Fatalf("%s %s: status %d, want %d, error %v", method, path, status, want, err)
		}
		return body
	}
	const install = "/gate-packs/change-plan/install"
	call(reader, http.MethodPost, install, http.StatusForbidden)

	var admin e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("packadmin@example.com") + `","kind":"person"}`, http.StatusCreated,
	}, &admin)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/packtest/grants",
		`{"subject":"principal:` + admin.ID + `","role":"admin"}`, http.StatusCreated,
	}, nil)
	pat := env.PersonalToken(ctx, t, admin.ID, "packs")
	call(pat.Secret, http.MethodPost, install, http.StatusCreated)
	got := call(reader, http.MethodGet, "/gates/require-plan", http.StatusOK)
	if !strings.Contains(got, `"mode":"evaluate"`) {
		t.Fatalf("gate = %s, want evaluate mode", got)
	}
	call(pat.Secret, http.MethodPost, install, http.StatusConflict)
	checkGateWriteKeys(t, env)
}

// checkGateWriteKeys sends each write two times with one Idempotency-Key. The
// second request gets the first answer. Without the key, the install and the
// path set would answer 409 and 428, and a delete of a gate 404.
func checkGateWriteKeys(t *testing.T, env *e2e.Env) {
	t.Helper()

	const base = "/api/dustpan/v1/namespaces/packtest"

	gate := base + "/gates/require-plan"
	rule := `{"count":1,"approvers":{"unitOwners":true}}`

	for key, s := range []pathSetStep{
		{http.MethodDelete, gate, "", `"1"`, http.StatusNoContent, ""},
		{http.MethodPost, base + "/gate-packs/change-plan/install", "", "", http.StatusCreated, `"version":1`},
		{http.MethodPut, base + "/path-sets/docs", pathSetDocsDoc, "", http.StatusOK, `"version":1`},
		{http.MethodPut, base + "/approval-default", rule, "", http.StatusOK, `"version":1`},
	} {
		label := ownershipLabel{level: "namespace", key: "gate-write-" + strconv.Itoa(key)}

		for range 2 {
			ownershipKeyedCall(t.Context(), t, env, label, s)
		}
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
	allowed := e2e.CoverageAllowlist()
	for _, route := range []e2e.RouteRef{
		{Method: http.MethodGet, Path: path}, {Method: http.MethodPost, Path: path + "/{id}/install"},
	} {
		if missing := e2e.UncoveredRoutes([]e2e.RouteRef{route}, allowed, nil); len(missing) != 0 {
			t.Fatalf("uncovered route: %s", route)
		}
		if !slices.ContainsFunc(allowed, func(a e2e.AllowEntry) bool {
			return a.Method == route.Method && a.Path == route.Path && a.CoveringTest == "TestGatePackCatalog"
		}) {
			t.Fatalf("%s needs TestGatePackCatalog", route)
		}
	}
}
