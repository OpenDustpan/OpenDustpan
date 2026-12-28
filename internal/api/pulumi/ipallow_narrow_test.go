package pulumi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/pulumi"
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
// first request of the table passes, so the gate alone makes the refusal.
func TestAddressGateRefusesANarrowGrant(t *testing.T) {
	t.Parallel()

	h, stores := newEnforcingHandler(t, narrowGrantOnly{})
	send := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "token test-token")

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		return rec
	}

	const create = `{"stackName":"prod"}`

	if rec := send(http.MethodPost, "/api/stacks/acme/web", create); rec.Code != http.StatusOK {
		t.Fatalf("without the gate: status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	made := len(stores.created)

	pulumi.SetAddressGateForTest(h, refusedAddresses{})

	for _, q := range []struct{ method, path, body string }{
		{method: http.MethodPost, path: "/api/stacks/acme/web", body: create},
		{method: http.MethodPost, path: "/api/stacks/acme/web", body: "not JSON"},
		{method: http.MethodGet, path: "/api/stacks/acme/web/prod", body: ""},
		{method: http.MethodGet, path: "/api/stacks/acme/web/absent", body: ""},
		{method: http.MethodDelete, path: "/api/stacks/acme/web/absent", body: ""},
	} {
		rec := send(q.method, q.path, q.body)
		errcodetest.Check(t, rec.Code, rec.Body.Bytes(), errcodetest.Cause{
			Name:    q.method + " " + q.path,
			Err:     nil,
			Code:    errcode.AccessIPNotAllowed,
			Message: "forbidden",
			Fixed:   true,
		})
	}

	if len(stores.created) != made {
		t.Errorf("the refused requests made %d stacks, want none", len(stores.created)-made)
	}
}
