package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// minNamespaceRoutes is the least number of routes that the test server must
// serve, so that a server with few routes does not pass the test.
const minNamespaceRoutes = 100

// oneNotFoundRoute answers each refusal, also the refusal of an address, with
// the 404 of a record that does not exist. That answer does not tell whether a
// record exists either.
const oneNotFoundRoute = "GET /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}"

// leaseRoutes are the routes that need the lease token of an update and no
// signed-in principal. They answer 401 before they read the stack, and they
// check the address after the lease.
func leaseRoutes() []string {
	const update = " /api/stacks/{namespace}/{project}/{stack}/update/{update}"

	return []string{
		http.MethodPost + update + "/renew_lease",
		http.MethodPost + update + "/events/batch",
		http.MethodPost + update + "/complete",
		http.MethodPatch + update + "/checkpoint",
		http.MethodPatch + update + "/checkpointverbatim",
		http.MethodPatch + update + "/checkpointdelta",
		http.MethodPatch + update + "/journalentries",
	}
}

// TestEveryNamespaceRouteChecksTheAddressFirst sends one hostile request to
// each route that the server serves with a namespace in its path. The caller
// holds a role on one collection only, so the policy refuses its read of the
// namespace, and its address is outside the list of the namespace. Each route
// answers the refusal of the address, for an object that does not exist and
// before any check of the body or of a header, so the answer does not tell
// whether an object exists.
func TestEveryNamespaceRouteChecksTheAddressFirst(t *testing.T) {
	t.Parallel()

	srv := newIPAllowlistAccessServer(t)

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodPut, instAdminToken); code != http.StatusOK {
		t.Fatalf("set the list of acme answers %d: %s", code, body)
	}

	h := startedHandler(t, srv)
	served := 0

	for _, source := range srv.RouteSources() {
		for _, pattern := range source.Patterns {
			if _, public := publicRoutes[pattern]; public || !strings.Contains(pattern, "/{namespace}") {
				continue
			}

			served++

			checkAddressAnswer(t, h, pattern)
		}
	}

	if served < minNamespaceRoutes {
		t.Errorf("the server serves %d routes with a namespace, want at least %d", served, minNamespaceRoutes)
	}
}

// checkAddressAnswer sends one request from a refused address to the route of
// pattern, for the namespace acme, and checks the answer. Each other value of
// the path keeps its name, so it names an object that does not exist.
func checkAddressAnswer(t *testing.T, h http.Handler, pattern string) {
	t.Helper()

	method, path, _ := strings.Cut(pattern, " ")
	path = strings.NewReplacer("{namespace}", "acme", "{", "", "}", "").Replace(path)

	req := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("Authorization", "Bearer "+narrowToken)

	if strings.HasPrefix(path, "/api/stacks/") {
		// The Pulumi Cloud-compatible API reads the scheme of the Pulumi CLI.
		req.Header.Set("Authorization", "token "+narrowToken)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	status, text := http.StatusForbidden, errcode.AccessIPNotAllowed

	switch {
	case slices.Contains(leaseRoutes(), pattern):
		status, text = http.StatusUnauthorized, errcode.AuthUnauthenticated
	case pattern == oneNotFoundRoute:
		status, text = http.StatusNotFound, errcode.GateNotFound
	case strings.HasPrefix(path, "/tofu/"):
		// The OpenTofu HTTP backend answers plain text with no code.
		text = "permission denied"
	case strings.HasPrefix(path, "/v1/"):
		// The registry protocol answers one 404 for each refusal of a read and
		// for an object that does not exist.
		status, text = http.StatusNotFound, errcode.RegistryNotFound
	default:
		// The tool-neutral APIs answer the code of the refusal.
	}

	if rec.Code != status || !strings.Contains(rec.Body.String(), text) {
		t.Errorf("%s answers %d %s, want %d with %s", pattern, rec.Code, rec.Body.String(), status, text)
	}
}

// TestStateRouteRefusesTheAddressBeforeThePolicy sends one request to the
// OpenTofu HTTP state route from a refused address. Its answer has no code, so
// the audit entry shows which check refused: the address check names the read
// of the namespace, and the policy names an action on the unit. The test fails
// when the server gives the adapter no address gate.
func TestStateRouteRefusesTheAddressBeforeThePolicy(t *testing.T) {
	t.Parallel()

	srv := newIPAllowlistAccessServer(t)

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodPut, instAdminToken); code != http.StatusOK {
		t.Fatalf("set the list of acme answers %d: %s", code, body)
	}

	login, ok := handlers.Load(srv)
	if !ok {
		t.Fatal("the server is not registered")
	}

	records, ok := login.(serverLogin).st.(audit.Store) //nolint:errcheck,forcetypeassert // registerServer stores it.
	if !ok {
		t.Fatal("the store keeps no audit entries")
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tofu/state/acme/absent", http.NoBody)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("Authorization", "Bearer "+narrowToken)

	rec := httptest.NewRecorder()
	startedHandler(t, srv).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("state read = %d %s, want 403", rec.Code, rec.Body.String())
	}

	page, err := records.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var denied []string

	for i := range page.Entries {
		if e := page.Entries[i]; e.Outcome == audit.OutcomeDenied && strings.Contains(e.Reason, "/tofu/") {
			denied = append(denied, e.Action)
		}
	}

	if want := []string{string(identity.ActionNamespaceRead)}; !slices.Equal(denied, want) {
		t.Fatalf("denied actions = %v, want %v", denied, want)
	}
}
