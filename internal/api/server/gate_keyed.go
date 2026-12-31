package server

import (
	"errors"
	"net/http"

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
}

// errGateResult reports a store that passed another result than the stored
// object for the answer.
var errGateResult = errors.New("the store passed no stored object for the answer")

// serveGateSet serves the write s. The request may carry the Idempotency-Key
// header.
func serveGateSet[T any](h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal, s gateSet[T]) {
	h.keyed(w, r, p, keyedCall{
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

// serveGateRemove serves a delete of the gate configuration: it answers 204,
// or what refuse writes for an error of remove. The request may carry the
// Idempotency-Key header.
func (h *Handler) serveGateRemove(
	w http.ResponseWriter, r *http.Request, p identity.Principal,
	remove func(r *http.Request) error, refuse func(w http.ResponseWriter, r *http.Request, err error),
) {
	h.keyed(w, r, p, keyedCall{
		build: noContentAnswer,
		serve: func(w http.ResponseWriter, r *http.Request) {
			if err := remove(r); err != nil {
				refuse(w, r, err)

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
