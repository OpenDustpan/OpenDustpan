package server_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/reducingroute"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// TestReducingRoutesAnswerInMaintenanceMode proves that the routes which only
// reduce access answer their success status through the real route, the
// service and the store while the installation is in maintenance mode: a
// revoked access token, a revoked grant on the installation and in a
// namespace, a disabled principal. Incident response needs each of them.
func TestReducingRoutesAnswerInMaintenanceMode(t *testing.T) {
	t.Parallel()

	reducing := serverReducingKeys()

	handler := newTestHandler(t)
	found := 0

	for _, route := range handler.Routes() {
		key := route.Method + " " + route.Path
		if !slices.Contains(reducing, key) {
			continue
		}

		found++

		t.Run(key, func(t *testing.T) {
			t.Parallel()

			h, st := newServiceBackedHandlerOf(
				t,
				tokenAuthenticator{},
				selectiveAuthorizer{deny: map[identity.Action]bool{}},
				failedSeed(),
			)

			if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
				t.Fatalf("enter maintenance mode: %v", err)
			}

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, routeRequest(t, route, "test-token"))

			if want := wantSuccessStatus(route); rec.Code != want {
				t.Fatalf("%s in maintenance mode answers %d, want %d (%s)", key, rec.Code, want, rec.Body.String())
			}
		})
	}

	if found != len(reducing) {
		t.Fatalf("found %d of the %d reducing routes in the table", found, len(reducing))
	}
}

// serverReducingKeys returns "METHOD pattern" of each entry of the list of
// reducing routes that belongs to the installation API.
//
// It leaves out the sign-in provider routes: a handler mounts them only with
// a provider service, which the handler of these tests has not. A provider
// test below proves that route in maintenance mode.
func serverReducingKeys() []string {
	var keys []string

	for _, r := range reducingroute.Routes() {
		if strings.HasPrefix(r.Pattern, "/api/server/sign-in-providers") {
			continue
		}

		if strings.HasPrefix(r.Pattern, "/api/server/") || strings.HasPrefix(r.Pattern, "/api/dustpan/v1/me/") {
			keys = append(keys, r.Method+" "+r.Pattern)
		}
	}

	return keys
}

// notReductions holds the routes whose shape looks like an access reduction
// and that the list leaves out on purpose, each with its reason.
func notReductions() map[string]string {
	return map[string]string{
		"DELETE /api/dustpan/v1/me/tokens/{id}/ip-allowlist": "the delete of the IP allowlist of a token " +
			"lets the token in from more addresses: it widens access",
	}
}

// allServerRoutes returns the routes of the handler of these tests and the
// routes that only a handler with a provider service mounts.
func allServerRoutes(t *testing.T) []apiserver.Route {
	t.Helper()

	return slices.Concat(newTestHandler(t).Routes(), newProviderEnv(t).handler.Routes())
}

// reductionPathWords are the path segments that name a credential or a
// runner: a DELETE below one of them is a candidate for the list.
func reductionPathWords() []string {
	return []string{
		"token", "tokens", "grant", "grants", "unit-grants", "session", "sessions",
		"sign-in-provider", "sign-in-providers", "runner", "runners", "join-token", "join-tokens",
	}
}

// looksReducing reports whether the route has the shape of an access
// reduction: a path that ends in /revoke, /retire or /disable, or a DELETE on
// a path with a credential or runner segment.
func looksReducing(method, path string) bool {
	for _, suffix := range []string{"/revoke", "/retire", "/disable"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}

	if method != http.MethodDelete {
		return false
	}

	for segment := range strings.SplitSeq(path, "/") {
		if slices.Contains(reductionPathWords(), segment) {
			return true
		}
	}

	return false
}

// TestReductionShapedRoutesAreOnTheList fails when a registered route has
// the shape of an access reduction and is neither on the list of reducing
// routes nor named in notReductions with a reason. The action names do not
// tell a reduction (they are manage actions), so the shape of the route does.
func TestReductionShapedRoutesAreOnTheList(t *testing.T) {
	t.Parallel()

	listed := map[string]bool{}
	for _, r := range reducingroute.Routes() {
		listed[r.Method+" "+r.Pattern] = true
	}

	for _, route := range allServerRoutes(t) {
		key := route.Method + " " + route.Path
		if !looksReducing(route.Method, route.Path) || listed[key] {
			continue
		}

		if reason := notReductions()[key]; reason == "" {
			t.Errorf("%s has the shape of an access reduction and is not on reducingroute.Routes; "+
				"add it there, or name it in notReductions with a reason", key)
		}
	}
}

// TestReducingListMatchesRoutes proves the other side: every entry of the
// list that belongs to the installation API is a registered route, with the
// actions that the list names.
func TestReducingListMatchesRoutes(t *testing.T) {
	t.Parallel()

	registered := map[string][]string{}

	for _, route := range allServerRoutes(t) {
		actions := make([]string, 0, len(route.Actions))
		for _, a := range route.Actions {
			actions = append(actions, string(a))
		}

		registered[route.Method+" "+route.Path] = actions
	}

	for _, r := range reducingroute.Routes() {
		if !strings.HasPrefix(r.Pattern, "/api/server/") && !strings.HasPrefix(r.Pattern, "/api/dustpan/v1/me/") {
			continue
		}

		key := r.Method + " " + r.Pattern

		got, ok := registered[key]
		if !ok {
			t.Errorf("%s is on the list and is not a registered route", key)

			continue
		}

		if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(r.Actions))) {
			t.Errorf("%s declares the actions %v, the list names %v", key, got, r.Actions)
		}
	}
}

// TestWideningRoutesStayRefusedInMaintenanceMode proves the other side: the
// routes that grant or widen access answer 503 in maintenance mode, also for
// the caller who may call them.
func TestWideningRoutesStayRefusedInMaintenanceMode(t *testing.T) {
	t.Parallel()

	widening := []string{
		"POST /api/server/principals/{id}/enable",
		"POST /api/server/grants",
		"POST /api/server/principals/{principal}/tokens",
		"DELETE /api/server/principals/{id}",
	}

	handler := newTestHandler(t)
	found := 0

	for _, route := range handler.Routes() {
		key := route.Method + " " + route.Path
		if !slices.Contains(widening, key) {
			continue
		}

		found++

		if slices.Contains(freshAuthRoutes(), key) {
			// An access token never gives a fresh authentication, so the route
			// refuses it before the maintenance check.
			// TestFreshAuthTokenCreateInMaintenanceMode covers the maintenance
			// refusal with a console session.
			continue
		}

		t.Run(key, func(t *testing.T) {
			t.Parallel()

			h, st := newServiceBackedHandlerOf(
				t,
				tokenAuthenticator{},
				selectiveAuthorizer{deny: map[identity.Action]bool{}},
				failedSeed(),
			)

			if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
				t.Fatalf("enter maintenance mode: %v", err)
			}

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, routeRequest(t, route, "test-token"))

			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "maintenance") {
				t.Fatalf("%s in maintenance mode answers %d %s, want 503 for maintenance mode", key, rec.Code,
					rec.Body.String())
			}
		})
	}

	if found != len(widening) {
		t.Fatalf("found %d of the %d widening routes in the table", found, len(widening))
	}
}

// controlPathWrites holds the write routes of the installation API that
// answer success in maintenance mode and are not on the list of reducing
// routes, each with its reason. A write runs in maintenance mode only when its
// store method uses the control path.
func controlPathWrites() map[string]string {
	return map[string]string{
		"POST /api/dustpan/v1/maintenance/enter": "it changes the installation state itself",
		"POST /api/dustpan/v1/maintenance/leave": "it changes the installation state itself",
		"POST /api/dustpan/v1/backups": "a backup reads the data and records its run in the backup registry, " +
			"a control table, so an operator can take one in maintenance mode",
		"POST /api/dustpan/v1/restores/{id}/cancel": "a restore runs in maintenance mode, so its cancel must too",
		"POST /api/dustpan/v1/store-checks": "a store check reads the data and records its run in a control " +
			"table",
		"POST /api/server/audit/checkpoint-epochs": "the audit log and its checkpoints have no installation " +
			"state check: maintenance mode never stops the audit log",
		"POST /api/dustpan/v1/deleted-units/sweep": "the seed of this test holds no deleted unit, so the " +
			"sweep purges nothing and writes no row",
	}
}

// TestControlPathWritesAreOnTheList proves the converse of
// TestReducingRoutesAnswerInMaintenanceMode: each write route of the
// installation API that still answers success in maintenance mode is on the
// list of reducing routes, or is named in controlPathWrites with a reason. So
// a store method that moves to the control path with no entry on the list
// fails here.
func TestControlPathWritesAreOnTheList(t *testing.T) {
	t.Parallel()

	listed := map[string]bool{}
	for _, r := range reducingroute.Routes() {
		listed[r.Method+" "+r.Pattern] = true
	}

	for _, route := range newTestHandler(t).Routes() {
		if route.Method == http.MethodGet || route.Method == http.MethodHead {
			continue
		}

		key := route.Method + " " + route.Path

		t.Run(key, func(t *testing.T) {
			t.Parallel()

			h, st := newServiceBackedHandlerOf(
				t,
				tokenAuthenticator{},
				selectiveAuthorizer{deny: map[identity.Action]bool{}},
				failedSeed(),
			)

			if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
				t.Fatalf("enter maintenance mode: %v", err)
			}

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, routeRequest(t, route, "test-token"))

			if rec.Code < 200 || rec.Code > 299 {
				return
			}

			_, named := controlPathWrites()[key]
			if listed[key] == named {
				t.Errorf("%s answers %d in maintenance mode: on the list of reducing routes=%v, "+
					"in controlPathWrites=%v; it must be in exactly one of them", key, rec.Code, listed[key], named)
			}
		})
	}
}
