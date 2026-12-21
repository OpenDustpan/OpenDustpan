package runnerapi

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	// actionRequestRefused is the action of the entry of a request that the
	// route wrapper refuses for its release or for the proof of its runner key.
	actionRequestRefused identity.Action = "runner.request.refused"
	// actionJoinRefused is the action of the entry of a refused join.
	actionJoinRefused identity.Action = "runner.join.refused"
)

// The reasons of the entry of a request that the route wrapper refuses. A
// reason is a code: no entry holds the proof, a header or the text of an
// error.
const (
	requestRefusedRelease     = "release"
	requestRefusedProofHeader = "proof-header"
	requestRefusedUnknown     = "runner-unknown"
	requestRefusedProofKey    = "proof-key"
	requestRefusedRetired     = "runner-retired"
	requestRefusedKeyExpired  = "key-expired"
	requestRefusedNonce       = "nonce-replay"
	requestRefusedStore       = "runner-store"
)

// The reasons of the entry of a refused join, in addition to
// requestRefusedRelease. No entry holds the join token or its hash.
const (
	joinRefusedRequest      = "join-request"
	joinRefusedPool         = "pool-mismatch"
	joinRefusedChallenge    = "challenge"
	joinRefusedTokenUnknown = "token-unknown"
	joinRefusedTokenUsed    = "token-used"
	joinRefusedTokenExpired = "token-expired"
	joinRefusedOnline       = "runner-online"
	joinRefusedLimit        = "limit"
	joinRefusedNotHome      = "namespace-not-home"
	joinRefusedStore        = "join-store"
)

// refuseRequest writes the denial entry of a request that the route wrapper
// refuses, and returns err unchanged, so the answer does not depend on the
// entry. runnerID is the runner whose key verified the proof. It is empty
// before that point: the entry then names no runner, and the limiter keys it
// by client, so one client that floods a route cannot hide the refusal of
// another client.
//
// The runner ID of a proof that did not verify never reaches the entry: the
// caller chose it.
func (h *Handler) refuseRequest(r *http.Request, reason, runnerID string, err error) error {
	subject := runnerID
	if runnerID == "" {
		subject = unverifiedCaller
	}

	h.recordRequestRefusal(r, actionRequestRefused, reason, subject, runnerID == "")

	return err
}

// refuseNonce is refuseRequest for err, an error of the nonce of a verified
// runner. A request above the rate has its own entry, so it writes none here.
func (h *Handler) refuseNonce(r *http.Request, runnerID string, err error) error {
	if errors.Is(err, errRequestRate) {
		return err
	}

	reason := requestRefusedStore
	if errors.Is(err, runner.ErrReplay) {
		reason = requestRefusedNonce
	}

	return h.refuseRequest(r, reason, runnerID, err)
}

// refuseJoin writes the denial entry of a refused join and returns err
// unchanged. A join that is refused gives no runner, so the entry names none.
func (h *Handler) refuseJoin(r *http.Request, reason string, err error) error {
	h.recordRequestRefusal(r, actionJoinRefused, reason, unverifiedRunner, true)

	return err
}

// joinStoreReason returns the reason of a join that a store refused with err.
func joinStoreReason(err error) string {
	for _, c := range []struct {
		err    error
		reason string
	}{
		{runner.ErrNotFound, joinRefusedTokenUnknown},
		{runner.ErrTokenUsed, joinRefusedTokenUsed},
		{runner.ErrTokenExpired, joinRefusedTokenExpired},
		{runner.ErrRunnerOnline, joinRefusedOnline},
		{runner.ErrLimit, joinRefusedLimit},
		{runner.ErrInvalid, joinRefusedRequest},
		{namespace.ErrNotHome, joinRefusedNotHome},
	} {
		if errors.Is(err, c.err) {
			return c.reason
		}
	}

	return joinRefusedStore
}

// recordRequestRefusal writes one entry in the installation scope, within the
// bound of the denial limiter. The reason code is part of the key of the
// limiter, so a flood of one reason cannot hide another reason.
func (h *Handler) recordRequestRefusal(
	r *http.Request, action identity.Action, reason, subject string, byClient bool,
) {
	var p identity.Principal

	p.Subject = subject

	h.refusals.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: action, Object: identity.ServerObject(), Reason: reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reason, ByClient: byClient})
}
