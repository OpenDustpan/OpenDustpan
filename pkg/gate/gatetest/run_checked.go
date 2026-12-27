package gatetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
)

// checkedCases returns the cases of gate.CheckedObjects.
func checkedCases(fx *fixtures) []StoreCase {
	method := gate.CheckedObjects[gate.AccessLimit].PutChecked
	kinds := []Kind{KindAccessLimit}

	return []StoreCase{
		{
			Name: "put-checked-same-set-commits", Port: PortObjects, Method: method, Kinds: kinds,
			Scopes: []gate.Scope{fx.installation, fx.acme}, Policies: nil, Want: nil,
			Checks: "PutChecked with the refs of the other limits of the installation and of its scope stores the " +
				"object, and so does a replace of it, with no ref of the object itself.",
		},
		{
			Name: "put-checked-other-set-conflicts", Port: PortObjects, Method: method, Kinds: kinds,
			Scopes: []gate.Scope{fx.installation, fx.acme}, Policies: nil, Want: gate.ErrConflict,
			Checks: "PutChecked returns ErrConflict and stores nothing when Others lacks a stored limit of the " +
				"installation or of the scope, holds one that is not stored, or holds another version.",
		},
		{
			Name: "put-checked-ignores-other-scopes", Port: PortObjects, Method: method, Kinds: kinds,
			Scopes: []gate.Scope{fx.installation, fx.acme, fx.globex}, Policies: nil, Want: nil,
			Checks: "PutChecked at a namespace commits next to a limit of another namespace, and PutChecked at the " +
				"installation commits next to a limit of a namespace, with none of them in Others.",
		},
		{
			Name: "put-checked-race-has-one-winner", Port: PortObjects, Method: method, Kinds: kinds,
			Scopes: []gate.Scope{fx.installation, fx.acme}, Policies: nil, Want: gate.ErrConflict,
			Checks: "Of many PutChecked calls at the same time with empty Others, for other IDs of one scope, " +
				"exactly one commits and each other one returns ErrConflict.",
		},
		{
			Name: "put-checked-stores-the-answer", Port: PortObjects, Method: method, Kinds: kinds,
			Scopes: []gate.Scope{fx.installation, fx.acme}, Policies: nil, Want: nil,
			Checks: "PutChecked with a completion stores the answer of the request in its transaction. A call that " +
				"returns ErrConflict stores no answer, and a call whose request lost its key stores no limit.",
		},
	}
}

// checkedRunners returns the runners of the cases of checkedCases.
func checkedRunners() map[string]runner {
	return map[string]runner{
		"put-checked-same-set-commits":     once(caseCheckedSameSet),
		"put-checked-other-set-conflicts":  once(caseCheckedOtherSet),
		"put-checked-ignores-other-scopes": once(caseCheckedOtherScopes),
		"put-checked-race-has-one-winner":  once(caseCheckedRace),
		"put-checked-stores-the-answer":    once(caseCheckedCompletion),
	}
}

// putChecked calls PutChecked for the limit id at scope.
func (e *env) putChecked(scope gate.Scope, id gate.ID, prev int64, checked ...gate.ObjectRef) error {
	e.t.Helper()

	return e.putCheckedIn(e.t.Context(), scope, id, prev, checked...)
}

// putCheckedIn is putChecked with a context, for example of a request with a key.
func (e *env) putCheckedIn(
	ctx context.Context, scope gate.Scope, id gate.ID, prev int64, checked ...gate.ObjectRef,
) error {
	e.t.Helper()

	l := sample[gate.AccessLimit](e.t, scope, id, "one")

	read := gate.CheckedWrite{Prev: prev, Others: checked}

	_, err := e.h.Store.AccessLimits().PutChecked(ctx, l, read, e.fence(scope), e.entry(scope))
	if err != nil {
		return fmt.Errorf("put checked: %w", err)
	}

	return nil
}

// limitRef returns the ref of the limit id of scope at version.
func limitRef(scope gate.Scope, id gate.ID, version int64) gate.ObjectRef {
	return gate.ObjectRef{Scope: scope, ID: id, Version: version}
}

func caseCheckedSameSet(t *testing.T, e *env) {
	t.Helper()

	inst, acme := e.fx.installation, e.fx.acme

	mustNil(t, "PutChecked with no other limit", e.putChecked(inst, "wide", 0))
	mustNil(t, "PutChecked next to the installation", e.putChecked(acme, "a", 0, limitRef(inst, "wide", 1)))
	mustNil(t, "PutChecked of a replace", e.putChecked(acme, "a", 1, limitRef(inst, "wide", 1)))
	mustNil(t, "PutChecked next to both",
		e.putChecked(acme, "b", 0, limitRef(inst, "wide", 1), limitRef(acme, "a", 2)))
}

func caseCheckedOtherSet(t *testing.T, e *env) {
	t.Helper()

	inst, acme := e.fx.installation, e.fx.acme

	mustNil(t, "PutChecked(wide)", e.putChecked(inst, "wide", 0))
	mustNil(t, "PutChecked(a)", e.putChecked(acme, "a", 0, limitRef(inst, "wide", 1)))

	for name, checked := range map[string][]gate.ObjectRef{
		"no limit":                    nil,
		"no limit of the scope":       {limitRef(inst, "wide", 1)},
		"no limit of the server":      {limitRef(acme, "a", 1)},
		"another version":             {limitRef(inst, "wide", 1), limitRef(acme, "a", 2)},
		"a limit that is not stored":  {limitRef(inst, "wide", 1), limitRef(acme, "a", 1), limitRef(acme, "c", 1)},
		"the ID in the other scope":   {limitRef(inst, "a", 1), limitRef(acme, "wide", 1)},
		"the ID of another namespace": {limitRef(inst, "wide", 1), limitRef(e.fx.globex, "a", 1)},
	} {
		if err := e.putChecked(acme, "b", 0, checked...); !errors.Is(err, gate.ErrConflict) {
			t.Errorf("PutChecked with %s = %v, want ErrConflict", name, err)
		}
	}

	if _, err := e.h.Store.AccessLimits().Get(t.Context(), acme, "b"); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("Get after the conflicts = %v, want ErrNotFound", err)
	}
}

func caseCheckedCompletion(t *testing.T, e *env) {
	t.Helper()

	inst, acme := e.fx.installation, e.fx.acme

	stored := begin(t, e.h, "checked", writtenText[gate.AccessLimit])
	mustNil(t, "PutChecked with a key", e.putCheckedIn(stored.ctx(t), inst, "wide", 0))
	stored.wantReplay(t, e.h, "wide@1")

	refused := begin(t, e.h, "checked-refused", writtenText[gate.AccessLimit])
	wantErr(t, "PutChecked(another set)", e.putCheckedIn(refused.ctx(t), acme, "a", 0), gate.ErrConflict)

	res, err := e.h.Records.Begin(t.Context(), refused.ref, []byte("body"), completionTime())
	if err != nil || res.Outcome != idempotency.InProgress || refused.c.Stored() {
		t.Fatalf("repeat after a conflict = outcome %d, %v, stored %t; want InProgress, nil, false",
			res.Outcome, err, refused.c.Stored())
	}

	lost := begin(t, e.h, "checked-lost", writtenText[gate.AccessLimit])
	start(t, e.h, lost.ref, completionTime().Add(idempotency.PendingTTL+time.Second))

	err = e.putCheckedIn(lost.ctx(t), acme, "a", 0, limitRef(inst, "wide", 1))
	wantErr(t, "PutChecked(lost record)", err, idempotency.ErrLost)

	_, err = e.h.Store.AccessLimits().Get(t.Context(), acme, "a")
	wantErr(t, "Get(lost put)", err, gate.ErrNotFound)
}

func caseCheckedOtherScopes(t *testing.T, e *env) {
	t.Helper()

	mustNil(t, "PutChecked(globex)", e.putChecked(e.fx.globex, "a", 0))
	mustNil(t, "PutChecked(acme)", e.putChecked(e.fx.acme, "a", 0))
	mustNil(t, "PutChecked(installation)", e.putChecked(e.fx.installation, "a", 0))
}

func caseCheckedRace(t *testing.T, e *env) {
	t.Helper()

	ids := []gate.ID{"a", "b", "c", "d", "e", "f"}

	for _, scope := range []gate.Scope{e.fx.acme, e.fx.installation} {
		checked := []gate.ObjectRef{}
		errs := make([]error, len(ids))
		start := make(chan struct{})

		var wg sync.WaitGroup

		for i, id := range ids {
			wg.Go(func() {
				<-start

				errs[i] = e.putChecked(scope, id, 0, checked...)
			})
		}

		close(start)
		wg.Wait()

		won := 0

		for i, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, gate.ErrConflict):
				t.Errorf("PutChecked(%s, %s) = %v, want ErrConflict", scope, ids[i], err)
			default:
			}
		}

		if won != 1 {
			t.Errorf("%d of %d writes at %s committed, want 1", won, len(ids), scope)
		}
	}
}
