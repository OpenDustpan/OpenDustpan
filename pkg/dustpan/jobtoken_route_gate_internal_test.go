package dustpan

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/jobcancel"
	"opendustpan.org/opendustpan/pkg/identity"
)

// onListedRoute returns ctx as the server gives it to a handler on a route of the
// list.
func onListedRoute(ctx context.Context) context.Context {
	return context.WithValue(ctx, jobRouteKey{}, true)
}

// noJobRoutes is the gate of a test that sends no job token.
func noJobRoutes() jobRouteGate {
	return closedJobRouteGate(nil)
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
		routes: newJobRouteList([]string{"GET /open/{id}"}), marked: jobRouteList{mux: nil}, known: nil,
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

	canceling, ok := ports.authorizer.(jobcancel.Rule)
	if !ok {
		t.Fatalf("the authorizer is a %T, want the rule of canceling jobs", ports.authorizer)
	}

	rule, ok := canceling.Next.(jobRouteRule)
	if !ok {
		t.Fatalf("the rule of canceling jobs asks a %T, want the rule of the routes", canceling.Next)
	}

	for name, p := range jobCallers() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkRouteRule(t, w, rule, p)
		})
	}
}

// checkRouteRule asks rule for each decision about p, off the list and on it.
func checkRouteRule(t *testing.T, w jobTokenWorld, rule jobRouteRule, p identity.Principal) {
	t.Helper()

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

// TestZeroJobRouteListHoldsNothing asks a list that nobody built. It closes every
// route.
func TestZeroJobRouteListHoldsNothing(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/open/1", nil)
	if (jobRouteList{mux: nil}).holds(r) || newJobRouteList(nil).holds(r) {
		t.Error("an empty list holds a route")
	}
}

// TestJobRouteGateAnswersOpenTofu wants the document that OpenTofu shows, and the
// name of the route for the request log.
func TestJobRouteGateAnswersOpenTofu(t *testing.T) {
	t.Parallel()

	const pattern = "GET /api/v2/things/{id}"

	gate := jobRouteGate{
		guard: nil, units: nil, logger: slog.New(slog.DiscardHandler), routes: newJobRouteList(nil),
		marked: jobRouteList{mux: nil}, known: []jobRouteList{newJobRouteList([]string{pattern})},
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v2/things/secret-in-path", nil)

	if !gate.refuses(rec, r, jobTokenPrincipal("alice")) || rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}

	var doc maintenanceTFEDocument
	if err := json.NewDecoder(rec.Body).Decode(&doc); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(doc.Errors) != 1 || doc.Errors[0].Status != "403" || doc.Errors[0].Code != errcode.AccessDenied ||
		!strings.Contains(doc.Errors[0].Detail, pattern) || strings.Contains(doc.Errors[0].Detail, "secret-in-path") {
		t.Errorf("errors = %+v, want one 403 that names %s", doc.Errors, pattern)
	}

	if r.Pattern != pattern {
		t.Errorf("route of the request log = %q, want %q", r.Pattern, pattern)
	}
}
