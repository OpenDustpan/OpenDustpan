package jobtest

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// HousekeepingPrincipal returns the principal of the housekeeping purpose name,
// for the config of a sweep or of the reconcile.
func HousekeepingPrincipal(tb testing.TB, name string) identity.Principal {
	tb.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		tb.Fatalf("no housekeeping purpose named %q", name)
	}

	return principal.Housekeeping(purpose)
}

// AllowAll is an identity.Authorizer that allows every action on every object.
// A conformance case that tests a store, not the grants of a principal, uses
// it. A case of the grants of a principal uses the authorizer of the server.
type AllowAll struct{}

// Authorize implements identity.Authorizer.
func (AllowAll) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// ListObjects implements identity.Authorizer.
func (AllowAll) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Every(), nil
}
