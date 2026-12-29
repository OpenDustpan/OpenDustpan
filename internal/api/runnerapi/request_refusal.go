package runnerapi

import (
	"context"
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
	// actionRotateRefused is the action of the entry of a refused key rotation.
	actionRotateRefused identity.Action = "runner.rotate.refused"
	// actionRenewRefused is the action of the entry of a refused renewal of a
	// claim.
	actionRenewRefused identity.Action = "runner.claim.renew.refused"
	// actionReleaseRefused is the action of the entry of a refused release of a
	// claim.
	actionReleaseRefused identity.Action = "runner.claim.release.refused"
)

// The reasons of the entry of a request of a verified runner that its handler
// refuses.
const (
	rotateRefusedKey       = "new-key"
	rotateRefusedProof     = "new-key-proof"
	claimRefusedOtherOwner = "wrong-runner"
)

// unauthenticatedCode is the code of the limiter key for a proof that does not
// authenticate, both for an unknown runner and for a known runner with another
// key. With one code for each, only the first refusal of each cause would wait
// for the append of its entry. The time of the answer would then tell a caller
// whether a runner ID exists, which the answer itself hides.
const unauthenticatedCode = "proof-not-authenticated"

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
	if clientLeft(r, err) {
		return err
	}

	d := requestDenial{
		action: actionRequestRefused, reason: reason, code: reason, subject: runnerID, byClient: runnerID == "",
	}

	if d.byClient {
		d.subject = unverifiedCaller
	}

	if reason == requestRefusedUnknown || reason == requestRefusedProofKey {
		d.code = unauthenticatedCode
	}

	h.recordRequestRefusal(r, d)

	return err
}

// clientLeft reports whether err comes from a client that closed the request.
// The server refused nothing then, and an entry would report a fault of a
// store that did not occur.
func clientLeft(r *http.Request, err error) bool {
	return errors.Is(err, context.Canceled) && r.Context().Err() != nil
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
	} else if errors.Is(err, runner.ErrProofStale) {
		reason = handoffRefusedStale
	}

	return h.refuseRequest(r, reason, runnerID, err)
}

// refuseJoin writes the denial entry of a refused join and returns err
// unchanged. tokenID is the ID of the join token when the caller sent a token
// that the server knows, so an administrator can revoke it. It is empty before
// that point. A join that is refused gives no runner, so the entry names none.
func (h *Handler) refuseJoin(r *http.Request, reason, tokenID string, err error) error {
	if clientLeft(r, err) {
		return err
	}

	subject := tokenID
	if subject == "" {
		subject = unverifiedRunner
	}

	h.recordRequestRefusal(r, requestDenial{
		action: actionJoinRefused, reason: reason, code: reason, subject: subject, byClient: true,
	})

	return err
}

// refuseRotate writes the denial entry of a rotation to a key that the server
// refuses, and returns err unchanged.
func (h *Handler) refuseRotate(r *http.Request, reason, runnerID string, err error) error {
	h.recordRequestRefusal(r, requestDenial{
		action: actionRotateRefused, reason: reason, code: reason, subject: runnerID, byClient: false,
	})

	return err
}

// refuseOtherClaim writes the denial entry of the action when err says that the
// claim is of another runner, and returns err unchanged. That runner can be
// late: its lease passed, and another runner took the operation. A claim that
// ended with no new holder is no denial.
func (h *Handler) refuseOtherClaim(r *http.Request, action identity.Action, runnerID string, err error) error {
	if errors.Is(err, runner.ErrWrongRunner) {
		h.recordRequestRefusal(r, requestDenial{
			action: action, reason: claimRefusedOtherOwner, code: claimRefusedOtherOwner,
			subject: runnerID, byClient: false,
		})
	}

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

// requestDenial is one refusal for recordRequestRefusal.
type requestDenial struct {
	action identity.Action
	reason string
	// code is the cause in the key of the limiter.
	code    string
	subject string
	// byClient keys the limiter by the client address, for a caller that no
	// proof verified.
	byClient bool
}

// recordRequestRefusal writes one entry in the installation scope, within the
// bound of the denial limiter. The code is part of the key of the limiter, so
// a flood of one cause cannot hide another cause.
func (h *Handler) recordRequestRefusal(r *http.Request, d requestDenial) {
	var p identity.Principal

	p.Subject = d.subject

	h.refusals.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: d.action, Object: identity.ServerObject(), Reason: d.reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: d.code, ByClient: d.byClient})
}
