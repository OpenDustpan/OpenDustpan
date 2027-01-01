package server

// The public routes of the passkey sign-in. A person signs in with a
// discoverable passkey and user verification, with no user name and no
// password.
//
//   - POST /api/dustpan/v1/sign-in/passkey/begin starts a sign-in ceremony and
//     answers the request options. The options name no person. The challenge
//     goes to the browser in a sealed cookie, and the server stores no row for
//     it: the start needs no account, so many addresses could fill a table of
//     open challenges and stop every sign-in.
//   - POST /api/dustpan/v1/sign-in/passkey/finish ends the ceremony with the
//     response of the authenticator, checks it against the challenge of the
//     cookie, and answers 204 with the session cookie. A break-glass account
//     also sends a reason.
//
// Both routes are public: the person has no session yet. A caller who has not
// signed in must not be able to stop the sign-in of another person, also not
// from the same address. So no limit of this file refuses a response that holds
// a valid, unused challenge. Six layers stop the abuse of the routes, and none
// relies on another:
//
//   - the source address has a budget of begins. Over it, each begin of the
//     address waits one second. Failed responses never count for it;
//   - the source address has a budget of failed responses. Over it, an end with
//     no valid challenge gets 429, and the refusals share audit entries;
//   - the checks of the responses have a fixed number of places, and the
//     addresses take turns. The passkeys of break-glass accounts have a place
//     of their own;
//   - the challenge is in a cookie that only the server can seal, with its own
//     purpose and expiry. It gives one try, and a response that passed works
//     once;
//   - the service of the passkeys checks the response against the relying
//     party ID and the origin of the public URL of the server, never against
//     a header of the request;
//   - the sign-in service checks the person, the state of the principal and
//     the user verification again, and starts the session.
//
// A failure of any check answers one text, so that the answer tells nothing
// about a passkey or a person. Every refusal writes an audit entry: the
// service writes the entry of a refusal that it makes, and this adapter writes
// the entry of a refusal that it makes before the service runs. A refusal that
// spends no unit of a budget goes through the limiter of the refusals, so that
// no client writes an entry with each request. A client that
// closes its connection stops no entry.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

// Paths and names of the passkey sign-in.
const (
	signInWebauthnBeginPath  = sessionauth.FactorSignInPath
	signInWebauthnFinishPath = "/api/dustpan/v1/sign-in/passkey/finish"
	signInWebauthnAuditActor = "sign-in:passkey"
	// The reasons of the refusals that spend no unit of a budget. Each one has
	// its own code, which keeps its entry apart from the other refusals of the
	// same address.
	reasonOverBudget   = "too many passkey sign-ins from this address"
	overBudgetCode     = "sign-in:passkey:budget"
	reasonBadReason    = "reason not valid"
	badReasonCode      = "sign-in:passkey:reason"
	reasonCookieOutage = "challenge cookie cannot be opened"
	cookieOutageCode   = "sign-in:passkey:cookie"
	reasonManyFailures = "passkey sign-in failed; the address has no failure budget left"
	manyFailuresCode   = "sign-in:passkey:failed"
	reasonCheckOutage  = "passkey sign-in cannot be checked: the store cannot answer"
	checkOutageCode    = "sign-in:passkey:outage"
	reasonStartOutage  = "challenge cannot be made or sealed"
	startOutageCode    = "sign-in:passkey:start"
	reasonBusy         = "no place for the check of the passkey was free"
	busyCode           = "sign-in:passkey:busy"
	reasonSlowed       = "passkey sign-in start slowed, not refused: too many starts from this address"
	slowedCode         = "sign-in:passkey:slowed"
	// passkeySignInRefused is the audit action of a refusal that this adapter
	// makes before the service of the passkeys runs.
	passkeySignInRefused = "passkey.sign-in-refused"
	passkeySignInObject  = "passkey:unknown"
	passkeySignInRoutes  = 2
	// maxSignInBody is the most bytes of the body of the end of a sign-in. A
	// response of an authenticator to a sign-in has less than 3 KiB: it holds no
	// attestation. The body is in memory while the end waits, so its limit is
	// lower than the limit of the other passkey routes.
	maxSignInBody = 16 << 10
)

// PasskeySignInService is the part of the service of the passkeys that the
// passkey sign-in uses. *mfasvc.Service meets it.
type PasskeySignInService interface {
	// BeginSignIn starts a sign-in ceremony and returns the JSON of the request
	// options with the challenge that the adapter seals into the cookie.
	BeginSignIn() (mfasvc.SignInStart, error)
	// FinishSignIn ends a sign-in ceremony. It returns mfasvc.ErrBusy when no
	// place was free, and wraps mfasvc.ErrNotRecorded for a refusal that the
	// caller must record.
	FinishSignIn(ctx context.Context, a mfasvc.Actor, end *mfasvc.SignInEnd) (mfasvc.SignedIn, error)
}

// PasskeyBudget is the budget of an address of one step of the passkey sign-in.
// *authgate.Gate meets it.
type PasskeyBudget interface {
	// Spend uses one unit of the budget of the address of the request in one
	// step. Over the budget it returns an error that wraps
	// identity.ErrRateLimited, or it waits and returns true.
	Spend(ctx context.Context) (bool, error)
}

// passkeySignInRequest is the body of the end of a passkey sign-in. Reason is
// the text that a person of a break-glass account types.
type passkeySignInRequest struct {
	Response passkeyJSON `json:"response"`
	Reason   string      `json:"reason"`
}

// passkeyRequestOptions is the answer of the begin of a passkey sign-in: the
// options that a browser gives to navigator.credentials.get. The handler
// writes the bytes of the relying party, and this type only describes them.
type passkeyRequestOptions struct {
	PublicKey passkeyJSON `json:"publicKey"`
}

// The errors of the passkey sign-in that no domain sentinel carries.
var (
	errPasskeySignInFailed = &codedError{
		status: http.StatusUnauthorized, code: errcode.MFASignInFailed, args: nil,
		message: "the passkey sign-in failed: start the sign-in again",
	}
	errBreakGlassReason = &codedError{
		status:  http.StatusBadRequest,
		code:    errcode.MFABreakGlassReasonRequired,
		args:    nil,
		message: "the sign-in needs a valid reason: type 1 to 500 characters without control or hidden characters, and start the sign-in again",
	}
	// errBreakGlassLimitUnavailable is the answer of a break-glass sign-in
	// when the limit of its session cannot be read: no cookie and no session
	// that the client can use.
	errBreakGlassLimitUnavailable = &codedError{
		status: http.StatusServiceUnavailable, code: errcode.BreakGlassLimitUnavailable, args: nil,
		message: "the break-glass session limit cannot be read: check the setting " +
			"session.breakGlassMaxLength with GET /api/dustpan/v1/settings",
	}
	errPasskeySignInUnavailable = &codedError{
		status: http.StatusServiceUnavailable, code: errcode.MFAUnavailable, args: nil,
		message: "the passkeys cannot answer: try again later",
	}
	// errPasskeySignInBusy keeps the challenge, so that the browser can send
	// the same response again.
	errPasskeySignInBusy = &codedError{
		status: http.StatusServiceUnavailable, code: errcode.MFASignInBusy, args: nil,
		message: "the server checks many passkeys now: send the same response again after 1 second",
	}
)

// busyRetryAfter is the Retry-After value of errPasskeySignInBusy, in seconds.
const busyRetryAfter = "1"

// passkeySignInRoutes returns the rows of the passkey sign-in. The routes need
// the service of the passkeys, the console sign-in, the sealer of the challenge
// cookie, and a budget for the begins and a budget for the failures of the
// source address: with one of them missing, they are not mounted, so that no
// route serves a ceremony with no limit or with a challenge that is not sealed.
func (h *Handler) passkeySignInRoutes() []Route {
	if h.passkeys == nil || h.signIn == nil || h.signIn.passkeySignIn == nil || h.signIn.challengeSealer == nil ||
		h.signIn.passkeyBegins == nil || h.signIn.passkeyFailures == nil {
		return nil
	}

	routes := make([]Route, 0, passkeySignInRoutes)

	return append(routes,
		Route{
			Method: http.MethodPost, Path: signInWebauthnBeginPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.beginPasskeySignIn,
		},
		Route{
			Method: http.MethodPost, Path: signInWebauthnFinishPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.finishPasskeySignIn,
		},
	)
}

// spendPasskeyFailure uses one unit of the failure budget of the address. It
// returns false when the budget is spent.
//
// Defense in depth: passkeySignInRoutes mounts no route without the budgets. The
// nil check stays so that a change to the route table never gives each refusal
// its own audit entry with no limit.
func (h *Handler) spendPasskeyFailure(ctx context.Context) bool {
	if h.signIn == nil || h.signIn.passkeyFailures == nil {
		return false
	}

	_, err := h.signIn.passkeyFailures.Spend(ctx)

	return err == nil
}

// takePasskeyStart uses one unit of the budget of the starts of the address.
// Over the budget, the start waits, and one audit entry counts the slowed
// starts of the address.
func (h *Handler) takePasskeyStart(r *http.Request) error {
	// Defense in depth: passkeySignInRoutes mounts no route without this
	// budget. This check stays so that a change to the route table never
	// serves a start with no limit.
	if h.signIn == nil || h.signIn.passkeyBegins == nil {
		return errPasskeySignInUnavailable
	}

	slowed, err := h.signIn.passkeyBegins.Spend(r.Context())
	if err != nil {
		return fmt.Errorf("passkey start budget: %w", err)
	}

	if slowed {
		h.recordFreeRefusal(r, signInWebauthnAuditActor, string(session.ActionSignIn), reasonSlowed, slowedCode)
	}

	return nil
}

// refuseOverBudget answers err, the error of a budget of the address of r.
func (h *Handler) refuseOverBudget(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, identity.ErrRateLimited) {
		h.recordFreeRefusal(r, signInWebauthnAuditActor, string(session.ActionSignIn), reasonOverBudget, overBudgetCode)
	}

	h.writeError(r.Context(), w, err)
}

// recordFreeRefusal records a refusal that spends no unit of a budget. The
// client can send such a request without end, so the limiter of the refusals
// writes one entry for each client and code in a window and counts the others:
// the entries are no flood. The entry outlives the request.
func (h *Handler) recordFreeRefusal(r *http.Request, actor, action, reason, code string) {
	var p identity.Principal

	p.Subject = actor

	h.guard.RecordKeyed(r.Context(), r, p, denials.Denial{
		Action: identity.Action(action), Object: identity.ServerObject(),
		Reason: reason, ReasonWithin: nil, Window: 0,
	}, denials.KeyHint{Code: code, ByClient: true})
}

// refusalAppendTimeout is the longest time that a step takes that a client that
// goes away must not stop: the append of a refusal, the open of the challenge
// cookie, and the read of the limit of a break-glass session.
const refusalAppendTimeout = 5 * time.Second

// refuseBadChallenge answers an end with no valid, unused challenge. It checks
// no signature. The refusal spends the failure budget of the address, and with a
// spent budget it is 429.
func (h *Handler) refuseBadChallenge(w http.ResponseWriter, r *http.Request, cause string) {
	if !h.spendPasskeyFailure(r.Context()) {
		h.refuseOverBudget(w, r, fmt.Errorf("passkey failure budget: %w", authgate.ErrLimited))

		return
	}

	h.refusePasskeySignIn(w, r, cause, errPasskeySignInFailed)
}

// refusePasskeySignIn writes the audit entry of a refusal that the adapter
// makes, and answers err.
func (h *Handler) refusePasskeySignIn(w http.ResponseWriter, r *http.Request, cause string, err error) {
	e := signInEntry(r, signInWebauthnAuditActor, passkeySignInRefused)
	e.At = h.now()
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindSecurity
	e.Outcome = audit.OutcomeDenied
	e.Object = passkeySignInObject
	e.Changes = []audit.Change{{Key: "cause", Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	// A client that goes away cannot stop the entry of its own refusal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refusalAppendTimeout)
	defer cancel()

	if _, appendErr := h.audit.AppendServer(ctx, e); appendErr != nil {
		h.failAudit(ctx)
	}

	h.writeError(r.Context(), w, err)
}

// challengeCookie returns the cookie of the challenge of a passkey sign-in. It
// is SameSite=Strict, so the browser never sends it with a request that a page
// of another site starts. A negative maxAge deletes the cookie.
func challengeCookie(value string, maxAge time.Duration) *http.Cookie {
	return browserCookie(signinchallenge.Cookie, value, maxAge, http.SameSiteStrictMode)
}

// openChallenge opens the challenge cookie of r. The second result is the
// cause of a refusal for the audit entry, and is empty with a nil error. A
// cookie that is missing, changed, of another purpose or expired gives the one
// error of a failed sign-in. A key ring that cannot answer gives
// the error of a server that cannot answer: nothing is known about the cookie.
func (h *Handler) openChallenge(r *http.Request) (signinchallenge.Claims, string, error) {
	var none signinchallenge.Claims

	raw, found := apidesc.Cookie(r, signinchallenge.Cookie)
	if !found {
		return none, "no challenge cookie", errPasskeySignInFailed
	}

	// A client that goes away cannot turn a bad cookie into an outage, which
	// spends no unit of the failure budget.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refusalAppendTimeout)
	defer cancel()

	start, err := h.signIn.challengeSealer.OpenChallenge(ctx, raw, h.now())

	switch {
	case err == nil:
		return start, "", nil
	case errors.Is(err, session.ErrCookieExpired):
		return none, "challenge expired", errPasskeySignInFailed
	case errors.Is(err, session.ErrCookieMalformed), errors.Is(err, session.ErrCookieKeyUnknown),
		errors.Is(err, session.ErrCookieOpen):
		return none, "challenge cookie not valid", errPasskeySignInFailed
	default:
		h.logger.WarnContext(ctx, "open the challenge cookie", slog.String("error", err.Error()))

		return none, reasonCookieOutage, errPasskeySignInUnavailable
	}
}

// beginPasskeySignIn starts a sign-in ceremony, sets the challenge cookie and
// answers 200 with the request options. Each begin spends one unit of the
// begin budget of its address, whatever its result: a begin needs no account.
// Over the budget it waits. No failed response slows or refuses a begin.
func (h *Handler) beginPasskeySignIn(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	// The answer belongs to one browser: noReferrer also keeps each cache from
	// storing the cookie and the challenge.
	noReferrer(w)

	if h.signIn == nil || h.signIn.passkeySignIn == nil || h.signIn.challengeSealer == nil {
		h.writeError(ctx, w, errPasskeySignInUnavailable)

		return
	}

	// Login CSRF: refuse a start of another site before the budget and before
	// a challenge cookie is set. It spends nothing. The start takes no body,
	// so the check reads the Origin and Sec-Fetch-Site headers only.
	//
	// Defense in depth: the end of the ceremony checks the origin of the
	// response against the public URL, and the end route runs the full check.
	// This check stays so that a page of another site cannot spend the budget
	// of the address of a visitor or replace the challenge cookie of an open
	// sign-in.
	if err := h.signIn.checker.SignInFromOrigin(r); err != nil {
		h.writeError(ctx, w, h.refuseSignInOrigin(r, passkeySignInRoute(), err))

		return
	}

	if err := h.takePasskeyStart(r); err != nil {
		h.refuseOverBudget(w, r, err)

		return
	}

	start, err := h.signIn.passkeySignIn.BeginSignIn()
	if err != nil {
		h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonStartOutage, startOutageCode)
		h.writeError(ctx, w, passkeySignInError(err))

		return
	}

	value, err := h.signIn.challengeSealer.SealChallenge(ctx, start.Challenge)
	if err != nil {
		h.logger.WarnContext(ctx, "seal the challenge cookie", slog.String("error", err.Error()))
		h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonStartOutage, startOutageCode)
		h.writeError(ctx, w, errPasskeySignInUnavailable)

		return
	}

	http.SetCookie(w, challengeCookie(value, mfa.ChallengeLifetime))
	h.writeJSON(ctx, w, http.StatusOK, json.RawMessage(start.Options))
}

// finishPasskeySignIn ends a sign-in ceremony. It answers 204 with the session
// cookie. It opens the challenge cookie first: an end with no valid, unused
// challenge costs no signature check. An end with one goes on to the check, also
// when the failure budget of its address is spent, so that no other caller of
// the address can stop it. Each answer deletes the challenge cookie of the
// browser, apart from the answer to a request of another site and the answer
// that asks for the same response again. Each failed response spends one unit of
// the failure budget of its address and answers 401 with one text.
func (h *Handler) finishPasskeySignIn(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	noReferrer(w)

	if h.signIn == nil || h.signIn.passkeySignIn == nil || h.signIn.challengeSealer == nil || h.signIn.service == nil {
		h.writeError(ctx, w, errPasskeySignInUnavailable)

		return
	}

	// Login CSRF: refuse a request of another site before the budget and
	// before the body is read. It spends nothing and leaves the challenge.
	//
	// Defense in depth: the service checks the origin in the response of the
	// authenticator against the public URL, and the browser does not send the
	// challenge cookie with a request of another site. This check stays so that
	// a change to the service never lets a page of another site sign a browser
	// in.
	if err := h.signIn.checker.SignInFromBody(r); err != nil {
		h.writeError(ctx, w, h.refuseSignInOrigin(r, passkeySignInRoute(), err))

		return
	}

	start, ok := h.takeChallenge(w, r)
	if !ok {
		return
	}

	req, ok := h.readPasskeyFinish(w, r)
	if !ok {
		return
	}

	entry := signInEntry(r, signInWebauthnAuditActor, session.ActionSignIn)

	signed, err := h.signIn.passkeySignIn.FinishSignIn(
		ctx, mfasvc.Actor{
			Entry:       entry,
			PrincipalID: "",
			SessionID:   "",
			Caller:      nil,
			SignedInAt:  time.Time{},
			Fresh:       false,
			Generation:  0,
		}, &mfasvc.SignInEnd{Start: start, Response: req.Response, Spend: h.spendPasskeyFailure},
	)

	switch {
	case err == nil:
		http.SetCookie(w, challengeCookie("", -1))
		h.completePasskey(w, r, &entry, signed, req.Reason)
	case errors.Is(err, mfasvc.ErrBusy):
		h.refuseBusy(w, r, &start)
	default:
		http.SetCookie(w, challengeCookie("", -1))
		h.recordPasskeyFailure(r, err)
		h.writeError(ctx, w, passkeySignInError(err))
	}
}

// refuseBusy answers an end that found no place for its check. Nothing was
// checked, so the challenge stays good, and the browser can send the same
// response again. The challenge of a client that went away stays used: that
// client sends nothing again, and it could otherwise use one challenge without
// end.
func (h *Handler) refuseBusy(w http.ResponseWriter, r *http.Request, start *signinchallenge.Claims) {
	if r.Context().Err() == nil {
		h.signIn.usedChallenges.GiveBack(start)
	}

	h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonBusy, busyCode)
	w.Header().Set("Retry-After", busyRetryAfter)
	h.writeError(r.Context(), w, errPasskeySignInBusy)
}

// recordPasskeyFailure records a refusal of the service of the passkeys that has
// no audit entry of its own.
func (h *Handler) recordPasskeyFailure(r *http.Request, err error) {
	switch {
	case !errors.Is(err, mfasvc.ErrNotRecorded):
	case errors.Is(err, mfa.ErrUnavailable):
		h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonCheckOutage, checkOutageCode)
	default:
		h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonManyFailures, manyFailuresCode)
	}
}

// takeChallenge opens the challenge cookie of the end of a sign-in and uses the
// challenge up. When it refuses, it answers, records the refusal and returns
// false.
func (h *Handler) takeChallenge(w http.ResponseWriter, r *http.Request) (signinchallenge.Claims, bool) {
	start, cause, err := h.openChallenge(r)

	switch {
	case err == nil && h.signIn.usedChallenges.Take(&start, h.now()):
		return start, true
	case err == nil:
		// Defense in depth: the service records each response that passed, in the
		// database. This check stays so that one challenge gives one signature
		// check, and it does not rely on that record.
		cause, err = "challenge used before", errPasskeySignInFailed
	default:
		// The challenge did not open. cause and err say why.
	}

	http.SetCookie(w, challengeCookie("", -1))

	if errors.Is(err, errPasskeySignInFailed) {
		h.refuseBadChallenge(w, r, cause)
	} else {
		// The client did not cause the outage, so it spends no unit.
		h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, cause, cookieOutageCode)
		h.writeError(r.Context(), w, err)
	}

	return start, false
}

// readPasskeyFinish reads the body of the end of a sign-in. When it refuses the
// body, it answers, records the refusal and returns false.
func (h *Handler) readPasskeyFinish(w http.ResponseWriter, r *http.Request) (passkeySignInRequest, bool) {
	var req passkeySignInRequest

	ctx := r.Context()

	if err := textbody.Decode(w, r, maxSignInBody, &req); err != nil {
		http.SetCookie(w, challengeCookie("", -1))

		answer := passkeyBodyError(err)
		if errors.Is(answer, errPasskeyBodyTooLarge) {
			answer = errSignInBodyTooLarge
		}

		if h.spendPasskeyFailure(ctx) {
			h.refusePasskeySignIn(w, r, "request body not valid", answer)
		} else {
			h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonManyFailures, manyFailuresCode)
			h.writeError(ctx, w, answer)
		}

		return req, false
	}

	// Defense in depth: the sign-in service checks the reason of a
	// break-glass sign-in too. This check stays so that the route refuses a
	// reason with control or hidden characters, or with more than 500
	// characters, before the ceremony ends, and it does not rely on the
	// check of the service. An empty reason passes here: only the service
	// knows whether the account is a break-glass account that needs one.
	// This refusal does not count as a failed sign-in, because the passkey was
	// not checked. The limiter of the refusals bounds its entries.
	if req.Reason != "" && audit.ValidateReason(req.Reason) != nil {
		http.SetCookie(w, challengeCookie("", -1))
		h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonBadReason, badReasonCode)
		h.writeError(ctx, w, errBreakGlassReason)

		return req, false
	}

	return req, true
}

// completePasskey gives the passkey sign-in in to the sign-in service and
// answers. The person of the passkey is the principal of the Assertion, never
// a value of the request.
func (h *Handler) completePasskey(
	w http.ResponseWriter, r *http.Request, entry *audit.Entry, signed mfasvc.SignedIn, reason string,
) {
	ctx := r.Context()

	person := signed.Passkey.PersonID
	at := h.signIn.sessions.Now()

	res, err := h.signIn.service.CompletePasskey(ctx, &signinsvc.PasskeyRequest{
		Entry: *entry, PrincipalID: person, Reason: reason, UserVerified: signed.UserVerified,
		Spend: h.spendPasskeyFailure,
		Assertion: session.Assertion{
			AuthTime: at, ProviderID: session.LocalProviderID, PrincipalID: person, Subject: person, UserName: "",
			Email: "", Method: session.MethodPasskey, Names: nil, Groups: nil,
			Factors:       []session.Factor{session.FactorPasskey},
			EmailVerified: false, GroupsPresent: false, AuthTimeKnown: true,
		},
	})

	if signinsvc.IsUnrecorded(err) {
		h.recordFreeRefusal(r, signInWebauthnAuditActor, passkeySignInRefused, reasonManyFailures, manyFailuresCode)
	}

	switch {
	case err == nil:
		length := h.sessionLength(ctx, res.Session)
		if res.BreakGlass {
			// The cookie of a break-glass session ends at its limit too. A
			// limit that cannot be read fails closed: the answer holds no
			// cookie, and the sessions service recorded the failed read.
			// A client that goes away must not look like a failed read.
			limitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalAppendTimeout)
			defer cancel()

			limit, limitErr := h.signIn.sessions.BreakGlassMaxLength(limitCtx)
			if limitErr != nil {
				h.writeError(ctx, w, errBreakGlassLimitUnavailable)

				return
			}

			length = min(length, limit)
		}

		http.SetCookie(w, sessionCookie(res.Secret.Reveal(), length))

		// A passkey with user verification is a fresh step.
		how := sessionauth.SignInNoStep
		if signed.UserVerified {
			how = sessionauth.SignInPasskey
		}

		h.setAccessCookie(ctx, w, &res.Session, how)
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, signinsvc.ErrReasonRequired):
		// The sign-in service refused the sign-in of the break-glass account
		// and spent a unit. The person knows the passkey, so the
		// answer may name the missing reason.
		h.writeError(ctx, w, errBreakGlassReason)
	case signinsvc.IsRefusal(err):
		h.writeError(ctx, w, errPasskeySignInFailed)
	default:
		h.writeError(ctx, w, err)
	}
}

// passkeySignInError returns the answer of an error of a step of the passkey
// sign-in. A store that cannot answer is a 503. Every other error answers the
// text of a failed sign-in: the answer tells nothing about a passkey, a
// person or a ceremony.
func passkeySignInError(err error) error {
	if errors.Is(err, mfa.ErrUnavailable) {
		return errPasskeySignInUnavailable
	}

	return errPasskeySignInFailed
}
