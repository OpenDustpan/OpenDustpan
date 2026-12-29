package gate_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// limitCall returns a read of obj by subject.
func limitCall(t *testing.T, subject string, obj identity.Object) gate.AccessCall {
	t.Helper()

	return gate.AccessCall{
		Principal: swWrite(t, subject, "web", gate.OperationLock).Principal,
		Action:    identity.ActionNamespaceRead, Object: obj,
	}
}

// TestLimitRefusesAPrincipalThatItCannotName proves that a limit that covers
// the object refuses a principal that the policies have no name for, whatever
// the limit says, with a record that names the limit, and that a limit that
// does not cover the object leaves the call to the grants.
func TestLimitRefusesAPrincipalThatItCannotName(t *testing.T) {
	t.Parallel()

	inst, ns := gate.InstallationScope(), gate.NamespaceScope("acme")

	for name, tc := range map[string]struct {
		scope  gate.Scope
		obj    identity.Object
		record namespace.Name
	}{
		"installation limit, installation":   {inst, identity.ServerObject(), audit.ServerScope},
		"installation limit, namespace":      {inst, identity.NamespaceObject("acme"), "acme"},
		"namespace limit, namespace":         {ns, identity.NamespaceObject("acme"), "acme"},
		"namespace limit, unit":              {ns, objectOf(t, "opentofu:acme/web"), "acme"},
		"unit limit, unit":                   {swUnitScope(t, "web"), objectOf(t, "opentofu:acme/web"), "acme"},
		"collection limit, other unit":       {gate.CollectionScope("acme", "prod"), objectOf(t, "opentofu:acme/api"), ""},
		"namespace limit, installation":      {ns, identity.ServerObject(), ""},
		"collection limit, other collection": {gate.CollectionScope("acme", "prod"), identity.CollectionObject("acme", "dev"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnitsOfTests(), nil)
			// The limit does not match an agent: the refusal comes from what the
			// server cannot evaluate, and not from the text of the limit.
			e.putScopeLimit(t, tc.scope, forbidServiceCalls)

			err := e.svc.CheckAccess(t.Context(), limitCall(t, "nameless", tc.obj))

			if tc.record == "" {
				if err != nil {
					t.Fatalf("CheckAccess() = %v, want nil for an object that no limit covers", err)
				}

				return
			}

			e.wantUnnamedRefusal(t, tc.record, err)
		})
	}
}

// wantUnnamedRefusal fails the test when err is not the refusal of a principal
// with no name, or when its record in ns does not hold one limit in error.
func (e swEnv) wantUnnamedRefusal(t *testing.T, ns namespace.Name, got error) {
	t.Helper()

	refusal, ok := errors.AsType[*gate.RefusalError](got)
	if !ok || !errors.Is(got, gate.ErrLimitPrincipal) || errors.Is(got, gate.ErrLimited) {
		t.Fatalf("CheckAccess() = %v, want a refusal with ErrLimitPrincipal", got)
	}

	if len(refusal.Messages) != 1 || !strings.Contains(refusal.Messages[0], "limit-1") {
		t.Fatalf("messages = %q, want one that names the limit", refusal.Messages)
	}

	rec, err := e.store.Records().Get(t.Context(), ns, refusal.Record)
	if err != nil {
		t.Fatalf("read the record of the refusal: %v", err)
	}

	limits := limitsOfRecord(rec)
	if rec.Result != gate.ResultError || len(limits) != 1 || limits[0].Matched || !limits[0].Error {
		t.Fatalf("record = %+v, limits = %+v, want one limit in error", rec, limits)
	}
}

// limitsOfRecord returns the limits of the record of a refused call. The record
// of a unit holds them in the result of the unit.
func limitsOfRecord(rec gate.Record) []gate.PolicyResult {
	if rec.Access != nil {
		return rec.Access.Limits
	}

	if len(rec.Units) != 1 {
		return nil
	}

	return rec.Units[0].Gates
}

// TestLimitsThatCannotBeReadRefuseAPrincipalWithNoName proves that a principal
// that the policies have no name for is refused when the server cannot read the
// limits, also when no limit exists.
func TestLimitsThatCannotBeReadRefuseAPrincipalWithNoName(t *testing.T) {
	t.Parallel()

	e := newWrappedSWEnv(t, swUnits{collections: nil, labels: nil}, nil, func(st *sqlite.Store) gate.Store {
		return brokenSnapshotStore{Store: st}
	})

	err := e.svc.CheckAccess(t.Context(), limitCall(t, "nameless", identity.NamespaceObject("acme")))
	if !errors.Is(err, errSnapshotDown) || !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("CheckAccess() = %v, want the denial and the failed read", err)
	}

	if errors.Is(err, gate.ErrLimitPrincipal) {
		t.Fatalf("CheckAccess() = %v, names a limit that the server did not read", err)
	}
}

// TestLimitRefusesACanceledPrincipalForWhatItIs proves that a principal that is
// refused for another reason does not get the answer that no limit can be
// evaluated for its kind.
func TestLimitRefusesACanceledPrincipalForWhatItIs(t *testing.T) {
	t.Parallel()

	e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	e.putScopeLimit(t, gate.NamespaceScope("acme"), forbidServiceCalls)

	err := e.svc.CheckAccess(t.Context(), limitCall(t, "runner-canceled", identity.NamespaceObject("acme")))
	if !errors.Is(err, identity.ErrDenied) || errors.Is(err, gate.ErrLimitPrincipal) {
		t.Fatalf("CheckAccess() = %v, want the denial of the principal", err)
	}
}
