package tofuhttp_test

import (
	"log/slog"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tofuhttp"
)

// TestRoutesReturnsACopy proves Routes lists the four routes of the address
// and that a change to the result does not change the table of the handler.
func TestRoutesReturnsACopy(t *testing.T) {
	t.Parallel()

	h, err := tofuhttp.NewHandler(tofuhttp.Config{
		AddressGate:    nil,
		Authenticator:  tokenAuth{},
		Authorizer:     userAuthz{},
		Logger:         slog.New(slog.DiscardHandler),
		Workspaces:     newFakeUnits(true),
		Namespaces:     fakeNamespaces{},
		Audit:          newTestAudit(),
		Gate:           nil,
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
		Placer:         testPlacer(),
	})
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}

	routes := h.Routes()
	if len(routes) != 4 {
		t.Fatalf("routes = %d, want 4", len(routes))
	}

	// The job token of a canceling job may use only the state write and the
	// release of the lock.
	for i := range routes {
		last := routes[i].Method == "UNLOCK" || routes[i].Method == http.MethodPost
		if routes[i].LastWrite != last {
			t.Errorf("%s: LastWrite = %v, want %v", routes[i].Method, routes[i].LastWrite, last)
		}
	}

	want := routes[0].Actions[0]
	routes[0].Actions[0] = "changed"
	routes[0].Path = "/changed"

	again := h.Routes()
	if again[0].Actions[0] != want || again[0].Path == "/changed" {
		t.Fatalf("route table changed through the result of Routes: %+v", again[0])
	}
}
