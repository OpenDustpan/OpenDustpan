//go:build e2e

package e2e

import (
	"log/slog"
	"net/http"
	"testing"

	changeorderapi "opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// coverageChangeOrderRoutes returns the change order adapter's route table.
func coverageChangeOrderRoutes(tb testing.TB, namespaces *namespace.Service) []RouteRef {
	tb.Helper()

	handler, err := changeorderapi.NewHandler(changeorderapi.Config{
		Namespaces:     namespaces,
		Units:          coverageReader{},
		Orders:         struct{ changeorder.Store }{nil},
		Service:        struct{ changeorderapi.Service }{nil},
		Idempotency:    nil,
		Authenticator:  coverageAuthenticator{},
		Authorizer:     coverageAuthorizer{},
		Audit:          coverageAuditStore{},
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		AddressGate:    nil,
		Logger:         slog.New(slog.DiscardHandler),
	})
	if err != nil {
		tb.Fatalf("change order handler: %v", err)
	}

	routes := handler.Routes()
	out := make([]RouteRef, 0, len(routes))

	for i := range routes {
		out = append(out, RouteRef{Method: routes[i].Method, Path: routes[i].Path})
	}

	return out
}

// changeOrderAllowEntries covers the change order routes. No CLI calls them:
// the console and the clients of the API do. The harness steps of
// TestChangeOrdersAPI call each of them through the API: a create with an
// Idempotency-Key and its replay, a list, a get, a close, and the reads of a
// person who cannot read each unit.
func changeOrderAllowEntries() []AllowEntry {
	const (
		test = "TestChangeOrdersAPI"
		why  = "Console and client route: no CLI calls it. The harness steps of TestChangeOrdersAPI call it " +
			"through the API."
		base = "/api/dustpan/v1/namespaces/{namespace}/change-orders"
	)

	return []AllowEntry{
		{Method: http.MethodPost, Path: base, CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base, CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base + "/{id}", CoveringTest: test, Reason: why},
		{Method: http.MethodPost, Path: base + "/{id}/close", CoveringTest: test, Reason: why},
	}
}
