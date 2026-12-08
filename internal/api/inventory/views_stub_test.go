package inventory_test

import (
	"testing"

	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/savedview"
)

// testViewsConfig returns a saved view config whose store and principal
// directory answer nothing: the route table tests build a handler with it, so
// the table holds the saved view rows.
func testViewsConfig(t *testing.T) *apiinventory.ViewsConfig {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("saved-view-cleanup")
	if !ok {
		t.Fatal("no housekeeping purpose saved-view-cleanup")
	}

	service, err := savedview.NewService(savedview.Config{
		Store: struct{ savedview.Store }{nil}, Namespaces: struct{ savedview.Namespaces }{nil},
		Housekeeping: principal.Housekeeping(purpose), Authorizer: struct{ identity.Authorizer }{nil},
		Denials: struct{ savedview.DenialLog }{nil}, Now: nil,
	})
	if err != nil {
		t.Fatalf("saved view service: %v", err)
	}

	return &apiinventory.ViewsConfig{
		Service: service, Principals: struct{ apiinventory.ViewPrincipals }{nil}, Idempotency: nil,
	}
}
