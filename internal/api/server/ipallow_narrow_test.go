package server_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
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

	env := newHostEnv(t, narrowGrantOnly{})
	wantHost(t, env.send(t, http.MethodGet, hostConnectionsPath, ""), http.StatusOK)

	apiserver.SetAddressGateForTest(env.handler.Handler, refusedAddresses{})

	for _, path := range []string{
		hostConnectionsPath, hostConnectionsPath + "/ghc-absent", hostConnectionsPath + "/GHC",
		"/api/dustpan/v1/namespaces/acme/settings", "/api/dustpan/v1/namespaces/absent/settings",
	} {
		rec := env.send(t, http.MethodGet, path, "")
		errcodetest.Check(t, rec.status, []byte(rec.body), errcodetest.Cause{
			Name: path, Err: nil, Code: errcode.AccessIPNotAllowed, Message: "forbidden", Fixed: true,
		})
	}
}
