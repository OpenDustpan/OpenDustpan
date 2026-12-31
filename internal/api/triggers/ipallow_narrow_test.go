package triggers_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/triggers"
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

	records := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	r := newRigGuarded(t, narrowGrantOnly{}, slog.New(slog.DiscardHandler), nil,
		guardOptions{records: records, limiter: writingLimiter()})
	seed(r)

	known := request{method: http.MethodGet, path: basePath + "/trg-seed", token: testToken, body: "", header: nil}
	absent, malformed := known, known
	absent.path = basePath + "/trg-nope"
	malformed.path = basePath + "/TRG-SEED"

	if rec := serve(t, r.h, known); rec.Code != http.StatusNotFound {
		t.Fatalf("without the gate: status = %d, want 404: %s", rec.Code, rec.Body.String())
	}

	before := len(records.denied())

	triggers.SetAddressGateForTest(r.h, refusedAddresses{})

	queries := []request{known, absent, malformed}
	for _, q := range queries {
		rec := serve(t, r.h, q)
		errcodetest.Check(t, rec.Code, rec.Body.Bytes(), errcodetest.Cause{
			Name:    q.method + " " + q.path,
			Err:     nil,
			Code:    errcode.AccessIPNotAllowed,
			Message: "forbidden",
			Fixed:   true,
		})
	}

	checkDenialEntries(t, records.denied()[before:], len(queries), refusal.ReasonPolicy, "acme")
}
