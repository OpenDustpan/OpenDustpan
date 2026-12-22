package tfe_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errRefusedAddress is the refusal of an address by the IP allowlist.
var errRefusedAddress = errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)

// errListUnread is the error of a gate that cannot decide.
var errListUnread = errors.New("the list is not readable")

// addressRefuser is an Authorizer that refuses each check for the address of
// the client, as the allowlist gate of the server does.
type addressRefuser struct{ runnerGrants }

func (addressRefuser) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errRefusedAddress
}

// refusedPoolAddress is an address gate that refuses every address.
type refusedPoolAddress struct{}

func (refusedPoolAddress) CheckAddress(context.Context, namespace.Name) error {
	return errRefusedAddress
}

// TestAgentTokenRefusedAddressHidesThePool proves that a caller from a refused
// address gets the answer of an unknown pool for a pool that exists. Each case
// has one layer only: the address gate, with an Authorizer that allows or
// denies by policy, or the Authorizer with no gate.
func TestAgentTokenRefusedAddressHidesThePool(t *testing.T) {
	t.Parallel()

	manager := runnerGrants{manage: map[namespace.Name]bool{"acme": true}, read: nil}
	gate := refusedPoolAddress{}

	cases := map[string]struct {
		authz identity.Authorizer
		gate  tfe.AddressGate
	}{
		"the gate, for a manager of runners":   {manager, gate},
		"the gate, for a caller with no grant": {runnerGrants{manage: nil, read: nil}, gate},
		"the authorizer, with no address gate": {addressRefuser{manager}, nil},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			entries := newTestAudit()
			handler := newAgentTokenHandlerGate(t, tc.authz, tc.gate, entries)

			known, absent := postAgentToken(t, handler, acmePoolID), postAgentToken(t, handler, unknownPool)
			if known != absent || known.status != http.StatusNotFound || known.code != errcode.RunnerNotFound {
				t.Fatalf("known pool answers %+v, unknown pool answers %+v, want the same 404", known, absent)
			}

			if len(entries.entries) != 1 || entries.entries[0].Namespace != "acme" {
				t.Fatalf("entries = %+v, want one denied entry in acme", entries.entries)
			}
		})
	}
}

// TestAgentTokenAddressGateError proves that a gate that cannot decide stops
// the request with 500.
func TestAgentTokenAddressGateError(t *testing.T) {
	t.Parallel()

	gate := &uploadAddressGate{calls: 0, ns: "", err: errListUnread}
	handler := newAgentTokenHandlerGate(
		t, runnerGrants{manage: map[namespace.Name]bool{"acme": true}, read: nil}, gate, newTestAudit(),
	)

	if got := postAgentToken(t, handler, acmePoolID); got.status != http.StatusInternalServerError {
		t.Fatalf("answer = %+v, want 500", got)
	}
}
