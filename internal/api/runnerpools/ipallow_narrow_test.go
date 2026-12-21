package runnerpools_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/runnerpools"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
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
// policy answers 404, so the gate alone makes the refusal of the address.
func TestAddressGateRefusesANarrowGrant(t *testing.T) {
	t.Parallel()

	records := newTestAudit()
	audited := func(cfg *runnerpools.Config) {
		cfg.Audit = records
		cfg.DenialLimiter = writingLimiter()
	}
	gated := func(cfg *runnerpools.Config) { cfg.AddressGate = refusedAddresses{} }

	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		req.Header.Set("Authorization", "token "+adminToken)

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		return rec
	}

	const known = "/api/dustpan/v1/namespaces/acme/runner-pools"

	if rec := get(handlerAuthorizing(t, narrowGrantOnly{}, audited), known); rec.Code == http.StatusForbidden {
		t.Fatalf("without the gate: status = 403, want no address refusal: %s", rec.Body.String())
	}

	before := len(records.denied())
	h := handlerAuthorizing(t, narrowGrantOnly{}, audited, gated)

	paths := []string{known, known + "/pool-absent", known + "/POOL"}
	for _, path := range paths {
		rec := get(h, path)
		errcodetest.Check(t, rec.Code, rec.Body.Bytes(), errcodetest.Cause{
			Name: path, Err: nil, Code: errcode.AccessIPNotAllowed, Message: "forbidden", Fixed: true,
		})
	}

	checkDenialEntries(t, records.denied()[before:], len(paths), refusal.ReasonPolicy, "acme")
}
