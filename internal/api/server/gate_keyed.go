package server

import (
	"context"
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
)

// gateSet is a write that stores one object T of the gate configuration.
type gateSet[T any] struct {
	// put reads, checks and stores the object of the request.
	put func(w http.ResponseWriter, r *http.Request) (T, error)
	// answer makes the answer for the stored object. The stored answer of a
	// keyed request and the sent answer both come from it. It runs in the
	// transaction of the write, so it reads no store.
	answer func(stored T) (idempotency.Answer, error)
	// refuse writes the answer of an error of put.
	refuse func(w http.ResponseWriter, r *http.Request, err error)
	// object is the object that the route resolved: the installation or a namespace.
	object identity.Object
}

// gateRemove is a delete of the gate configuration.
type gateRemove struct {
	remove func(r *http.Request) error
	// refuse writes the answer of an error of remove.
	refuse func(w http.ResponseWriter, r *http.Request, err error)
	// object is the object that the route resolved: the installation or a namespace.
	object identity.Object
}

// expectedIDKey is the context key of the stable ID that expectTarget read.
type expectedIDKey struct{}

// expectTarget reads the stable ID of the collection or the unit that the path of a
// request with a key names. It returns the ID, and the request whose gateScopeOf gives
// the scope with that ID. So the lookup of the key and the write use one ID, and a new
// object that takes the name in between gets neither the old answer nor the write. The ID
// is empty for a request with no key, for another scope and for a name that no object has.
func (h *Handler) expectTarget(r *http.Request, obj identity.Object) (*http.Request, string, error) {
	if !idempotent.Present(r) {
		return r, "", nil
	}

	scope, err := gateScopeOf(r, obj)
	if err != nil {
		return r, "", err
	}

	scope, err = h.gates.Expect(r.Context(), scope)
	if err != nil {
		return r, "", err
	}

	id := scope.ExpectedID()
	if scope.Level() != gate.LevelUnit && scope.Level() != gate.LevelCollection {
		return r, "", nil
	}

	return r.WithContext(context.WithValue(r.Context(), expectedIDKey{}, id)), id, nil
}

// withExpectedID returns scope with the ID that expectTarget read for the request r.
func withExpectedID(r *http.Request, scope gate.Scope) (gate.Scope, error) {
	id, ok := r.Context().Value(expectedIDKey{}).(string)
	if !ok {
		return scope, nil
	}

	// An empty ID here records an absent target. Only a replay may succeed.
	if id == "" {
		if scope.Level() == gate.LevelUnit {
			return gate.Scope{}, gate.ErrUnitNotFound
		}

		return gate.Scope{}, gate.ErrCollectionNotFound
	}

	return scope.Expect(id)
}

// errGateResult reports a store that passed another result than the stored
// object for the answer.
var errGateResult = errors.New("the store passed no stored object for the answer")

// serveGateSet serves the write s. The request may carry the Idempotency-Key
// header.
func serveGateSet[T any](h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal, s gateSet[T]) {
	r, id, err := h.expectTarget(r, s.object)
	if err != nil {
		s.refuse(w, r, err)

		return
	}

	h.keyed(w, r, p, keyedCall{
		objectID: id,
		build: func(result any) (idempotency.Answer, error) {
			stored, ok := result.(T)
			if !ok {
				return idempotency.Answer{}, errGateResult
			}

			return s.answer(stored)
		},
		serve: func(w http.ResponseWriter, r *http.Request) {
			stored, err := s.put(w, r)
			if err != nil {
				s.refuse(w, r, err)

				return
			}

			answer, err := s.answer(stored)
			if err != nil {
				h.writeError(r.Context(), w, err)

				return
			}

			writeAnswer(w, answer)
		},
		required: false,
	})
}

// serveGateRemove serves the delete d: it answers 204, or what d.refuse writes for an
// error of d.remove. The request may carry the Idempotency-Key header.
func (h *Handler) serveGateRemove(w http.ResponseWriter, r *http.Request, p identity.Principal, d gateRemove) {
	r, id, err := h.expectTarget(r, d.object)
	if err != nil {
		d.refuse(w, r, err)

		return
	}

	h.keyed(w, r, p, keyedCall{
		objectID: id,
		build:    noContentAnswer,
		serve: func(w http.ResponseWriter, r *http.Request) {
			if err := d.remove(r); err != nil {
				d.refuse(w, r, err)

				return
			}

			w.WriteHeader(http.StatusNoContent)
		},
		required: false,
	})
}

// refuseGate writes the answer of an error of a gate configuration write.
func (h *Handler) refuseGate(w http.ResponseWriter, r *http.Request, err error) {
	h.writeError(r.Context(), w, err)
}

func gateAnswer(stored gate.Gate, warnings []string) (idempotency.Answer, error) {
	out := gateOf(stored)
	out.Warnings = warnings

	return jsonAnswer(http.StatusOK, stored.Version, out, "")
}

func accessLimitAnswer(stored gate.AccessLimit) (idempotency.Answer, error) {
	return jsonAnswer(http.StatusOK, stored.Version, accessLimitOf(stored), "")
}

func pathSetAnswer(stored gate.PathSet) (idempotency.Answer, error) {
	return jsonAnswer(http.StatusOK, stored.Version, pathSetOf(stored), "")
}

// approvalDefaultAnswer takes the setting enforced as a value: the answer is
// made in the transaction of the write, so the caller reads it before that.
func approvalDefaultAnswer(enforced bool) func(gate.ApprovalDefault) (idempotency.Answer, error) {
	return func(stored gate.ApprovalDefault) (idempotency.Answer, error) {
		return jsonAnswer(http.StatusOK, stored.Version, approvalDefaultOf(stored, enforced), "")
	}
}

// approvalRuleAnswer takes the setting enforced as a value, as
// approvalDefaultAnswer does.
func approvalRuleAnswer(enforced bool) func(gate.ApprovalRule) (idempotency.Answer, error) {
	return func(stored gate.ApprovalRule) (idempotency.Answer, error) {
		return jsonAnswer(http.StatusOK, stored.Version, approvalRuleOf(stored, enforced), "")
	}
}
