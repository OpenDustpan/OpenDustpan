package inventory_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// oneUnitGrant allows each action on the unit with the ID unitID and denies
// every other check by policy, as for a caller with a grant on one unit only.
type oneUnitGrant struct{ unitID string }

func (g oneUnitGrant) Authorize(
	_ context.Context, _ identity.Principal, _ identity.Action, obj identity.Object,
) error {
	if obj.UnitID() == g.unitID {
		return nil
	}

	return identity.ErrDenied
}

func (oneUnitGrant) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, identity.ErrDenied
}

// oneNameGrant is oneUnitGrant for the unit with the reference ref.
type oneNameGrant struct{ ref string }

func (g oneNameGrant) Authorize(
	_ context.Context, _ identity.Principal, _ identity.Action, obj identity.Object,
) error {
	if obj.String() == g.ref {
		return nil
	}

	return identity.ErrDenied
}

func (oneNameGrant) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, identity.ErrDenied
}

// refusedAddresses is an address gate that asks no policy and refuses every
// address.
type refusedAddresses struct{}

func (refusedAddresses) CheckAddress(context.Context, namespace.Name) error {
	return errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
}

// errGateDown is the error of an address gate that cannot decide.
var errGateDown = errors.New("allowlist unread")

// brokenGate is an address gate that cannot decide.
type brokenGate struct{}

func (brokenGate) CheckAddress(context.Context, namespace.Name) error { return errGateDown }

// TestUnitQueryAddressGate proves that a route with its namespace in the unit
// query value checks the address before the policy. A refused address gets one
// 403 for the unit of the grant and for another unit, and a gate that cannot
// decide stops the request with 500.
func TestUnitQueryAddressGate(t *testing.T) {
	t.Parallel()

	routes := map[string]struct{ method, path string }{
		"read lock":    {http.MethodGet, "/api/inventory/unit-lock"},
		"take lock":    {http.MethodPut, "/api/inventory/unit-lock"},
		"remove lock":  {http.MethodDelete, "/api/inventory/unit-lock"},
		"force unlock": {http.MethodPost, "/api/inventory/unit-lock/force-unlock"},
	}

	for name, rt := range routes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			send := func(gate route.AddressChecker, unit string) (int, string) {
				f := newLockFixtureGate(t, oneNameGrant{ref: lockUnitRef}, gate)
				rec := f.do(t, "alice", rt.method, rt.path+"?unit="+url.QueryEscape(unit), "{}")

				return rec.Code, rec.Body.String()
			}

			code, known := send(refusedAddresses{}, lockUnitRef)
			if code != http.StatusForbidden {
				t.Errorf("refused address answers %d, want 403: %s", code, known)
			}

			if _, other := send(refusedAddresses{}, "pulumi:acme/web/absent"); other != known {
				t.Errorf("granted unit answers %s, other unit answers %s, want one answer", known, other)
			}

			_, knownNoGate := send(nil, lockUnitRef)
			if _, other := send(nil, "pulumi:acme/web/absent"); other == knownNoGate {
				t.Errorf("without the gate both units answer %s, want two answers", other)
			}

			if code, body := send(brokenGate{}, lockUnitRef); code != http.StatusInternalServerError {
				t.Errorf("broken gate answers %d, want 500: %s", code, body)
			}
		})
	}
}

// TestDeletedUnitAddressGateHidesTheUnit proves that a caller with a grant on
// one deleted unit gets the same 403 from a refused address for that unit and
// for a unit that does not exist, on the routes that take the namespace from
// the query. Without the gate the two answers differ.
func TestDeletedUnitAddressGateHidesTheUnit(t *testing.T) {
	t.Parallel()

	routes := map[string]struct{ method, suffix string }{
		"restore": {http.MethodPost, "/restore?organization=acme"},
		"purge":   {http.MethodDelete, "?organization=acme"},
	}

	for name, rt := range routes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := deletedAnswers(t, nil, rt.method, rt.suffix); got[0] == got[1] {
				t.Fatalf("without the gate both units answer %s, want two answers", got[0])
			}

			if got := deletedAnswers(t, refusedAddresses{}, rt.method, rt.suffix); got[0] != got[1] {
				t.Errorf("known unit answers %s, absent unit answers %s, want one answer", got[0], got[1])
			}
		})
	}
}

// deletedAnswers sends the request of method and suffix for a unit that the
// caller has a grant on, and for a unit that does not exist, to a handler with
// the address gate gate. It returns the status and the body of each answer.
func deletedAnswers(t *testing.T, gate route.AddressChecker, method, suffix string) [2]string {
	t.Helper()

	cfg, _ := guardedConfig(t, guardSpec{
		entries: fiveDeleted(), authz: oneUnitGrant{unitID: "s1"}, lifecycleErr: nil,
		scope: fixedScope{err: nil, ids: nil, all: true}, guard: stategate.Off("the test keeps no gates"),
	})
	cfg.AddressGate = gate

	handler, err := newCheckedHandler(t, cfg)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	f := deletedFixture{handler: handler, pulumi: nil, deleted: nil}

	var out [2]string

	for i, unitID := range []string{"s1", "s-absent"} {
		rec := f.serve(t, method, "/api/inventory/deleted-units/pulumi/"+unitID+suffix, "{}")
		if gate != nil && rec.Code != http.StatusForbidden {
			t.Errorf("unit %s answers %d, want 403: %s", unitID, rec.Code, rec.Body.String())
		}

		out[i] = strconv.Itoa(rec.Code) + " " + rec.Body.String()
	}

	return out
}
