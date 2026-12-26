package tofuhttp_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// narrowGrantOnly refuses the namespace read by policy and allows every other
// check, as for a caller with a grant on a collection or a unit only. It does
// not check the client address.
type narrowGrantOnly struct{}

func (narrowGrantOnly) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	if action == identity.ActionNamespaceRead {
		return identity.ErrDenied
	}

	return nil
}

func (narrowGrantOnly) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, identity.ErrDenied
}

// refusedAddresses is an address gate that asks no policy and refuses every
// address.
type refusedAddresses struct{}

func (refusedAddresses) CheckAddress(context.Context, namespace.Name) error {
	return errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
}

// TestAddressGateRefusesANarrowGrant proves that a caller with a grant on a
// collection or a unit only gets the same 403 from a refused address for an
// object that exists and for one that does not. Without the address gate the
// first request of the table passes, so the gate alone makes the refusal.
func TestAddressGateRefusesANarrowGrant(t *testing.T) {
	t.Parallel()

	records := newTestAudit()
	handler := func(units *fakeUnits, gate route.AddressChecker) http.Handler {
		h, err := tofuhttp.NewHandler(tofuhttp.Config{
			AddressGate: gate, Authenticator: tokenAuth{}, Authorizer: narrowGrantOnly{},
			Logger: slog.New(slog.DiscardHandler), Workspaces: units, Namespaces: fakeNamespaces{},
			Audit: records, Gate: nil, OnAuditFailure: nil, DenialLimiter: nil,
			StateGuard: stategate.Off("the test keeps no gates"), Placer: testPlacer(),
		})
		if err != nil {
			t.Fatalf("new handler: %v", err)
		}

		return h
	}

	open := do(handler(newFakeUnits(true), nil), http.MethodGet, unitPath, "", bearer(adminToken))
	if open.Code == http.StatusForbidden {
		t.Fatalf("without the gate: status = 403, want no refusal: %s", open.Body.String())
	}

	known := do(handler(newFakeUnits(true), refusedAddresses{}), http.MethodGet, unitPath, "", bearer(adminToken))
	absent := do(handler(newFakeUnits(false), refusedAddresses{}), http.MethodGet, unitPath, "", bearer(adminToken))

	if known.Code != http.StatusForbidden || absent.Code != known.Code || absent.Body.String() != known.Body.String() {
		t.Errorf("known answers %d %q, absent answers %d %q, want the same 403",
			known.Code, known.Body.String(), absent.Code, absent.Body.String())
	}
}
