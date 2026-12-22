package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// onListedRoute returns ctx as the server gives it to a handler on a route of the
// list.
func onListedRoute(ctx context.Context) context.Context {
	return context.WithValue(ctx, jobRouteKey{}, true)
}

// noJobRoutes is the gate of a test that sends no job token.
func noJobRoutes() jobRouteGate {
	return jobRouteGate{guard: nil, units: nil, logger: nil, routes: jobRouteList{mux: nil}, known: nil}
}

// jobCallers are the principals that claim to be a job token: a job token, and one
// with each single mark.
func jobCallers() map[string]identity.Principal {
	token := jobTokenPrincipal("alice")

	onlyJob, onlyCredential := token, token
	onlyJob.Credential = ""
	onlyCredential.JobID = ""

	return map[string]identity.Principal{
		"job token": token, "job ID only": onlyJob, "credential only": onlyCredential,
	}
}

// TestJobRouteGateRefusesAlone sends a job token to a handler that checks nothing.
// The gate answers 403 on a route off the list, and lets a person pass.
func TestJobRouteGateRefusesAlone(t *testing.T) {
	t.Parallel()

	gate := jobRouteGate{
		guard: nil, units: nil, logger: slog.New(slog.DiscardHandler),
		routes: newJobRouteList([]string{"GET /open/{id}"}), known: nil,
	}

	send := func(p identity.Principal, method, path string) (bool, int) {
		rec := httptest.NewRecorder()
		refused := gate.refuses(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil), p)

		return refused, rec.Code
	}

	for name, p := range jobCallers() {
		for _, req := range []struct{ method, path string }{
			{http.MethodGet, "/closed"},
			{http.MethodPost, "/open/1"},
			{http.MethodGet, "/open/1/more"},
			{http.MethodGet, "/open/1%2Fmore/x"},
			{http.MethodGet, "/open/"},
			{http.MethodGet, "/closed/../open"},
		} {
			if refused, code := send(p, req.method, req.path); !refused || code != http.StatusForbidden {
				t.Errorf("%s: %s %s: refused = %t, status %d, want 403", name, req.method, req.path, refused, code)
			}
		}

		if refused, _ := send(p, http.MethodGet, "/open/1"); refused {
			t.Errorf("%s: the route of the list is refused", name)
		}
	}

	person := jobTokenPrincipal("alice")
	person.JobID, person.Credential = "", ""

	if refused, _ := send(person, http.MethodGet, "/closed"); refused {
		t.Error("a person is refused")
	}
}

// TestJobRouteRuleRefusesAlone asks the rule for each decision with a context that
// the list did not mark, as if the gate let the request pass.
func TestJobRouteRuleRefusesAlone(t *testing.T) {
	t.Parallel()

	w := newJobTokenWorld(t)

	ports, err := newAuthPorts(w.cfg, nil)
	if err != nil {
		t.Fatalf("auth ports: %v", err)
	}

	rule, ok := ports.authorizer.(jobRouteRule)
	if !ok {
		t.Fatalf("the authorizer is a %T, want the rule of the routes", ports.authorizer)
	}

	p := jobTokenPrincipal("alice")

	decide := func(ctx context.Context) map[string]error {
		_, startErr := rule.AuthorizeStartupRead(ctx, p, w.unit.Namespace())
		_, _, orgErr := rule.JobOrganization(ctx, p)

		return map[string]error{
			"action":           rule.Authorize(ctx, p, identity.ActionUnitRead, w.unit),
			"start-up read":    startErr,
			"job organization": orgErr,
		}
	}

	for name, err := range decide(t.Context()) {
		if !errors.Is(err, errJobTokenRoute) || !errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s off the list = %v, want the refusal of the route", name, err)
		}
	}

	for name, err := range decide(onListedRoute(t.Context())) {
		if errors.Is(err, errJobTokenRoute) {
			t.Errorf("%s on the list = %v, want no refusal of the route", name, err)
		}
	}

	scope, err := rule.ListObjects(t.Context(), p, identity.ActionUnitRead)
	if err != nil || len(scope.Units) != 0 {
		t.Errorf("list off the list = %v, %v, want no unit", scope.Units, err)
	}
}
