package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

// secondFactorPath is the path of the second factor of a pending sign-in.
const secondFactorPath = "/api/dustpan/v1/sign-in/second-factor"

// secondFactorActor is the actor of the audit entries of the route.
const secondFactorActor = "sign-in:second-factor"

// The refusals of the route that the limiter of the refusals records.
const (
	reasonSecondFactorBudget = "too many passkey starts of a second factor from this address"
	secondFactorBudgetCode   = "sign-in:second-factor:budget"
	reasonSecondFactorOutage = "the server cannot read the keys of the pending cookie"
	secondFactorOutageCode   = "sign-in:second-factor:outage"
)

// secondFactorPasskeyPath is the path that starts the passkey ceremony of a
// pending sign-in.
const secondFactorPasskeyPath = secondFactorPath + "/passkey-options"

// SecondFactorService turns a pending sign-in into a session. *mfasvc.Gate
// meets it.
type SecondFactorService interface {
	// PasskeyOptions starts the passkey ceremony of the pending sign-in of
	// cookie and returns the JSON of the request options. It calls spend one
	// time, after the checks of the pending sign-in.
	PasskeyOptions(
		ctx context.Context, base audit.Entry, cookie string, spend func(context.Context) error,
	) ([]byte, error)
	// Finish checks the second factor and gives the session.
	Finish(
		ctx context.Context, base audit.Entry, cookie string, answer *mfasvc.FactorAnswer,
	) (mfasvc.SecondFactorSignIn, error)
	// HasFactor reports whether the person has a factor of any kind.
	HasFactor(ctx context.Context, personID string) (bool, error)
}

// secondFactorRequest is the body of the second factor. Code holds a TOTP code
// or a recovery code, and Response holds the answer of a passkey. The method
// decides which one the body has.
type secondFactorRequest struct {
	Method   string      `json:"method"`
	Code     string      `json:"code,omitzero"`
	Response passkeyJSON `json:"response,omitzero"`
}

// valid reports whether the body has the fields that its method names, and no
// other field.
func (b *secondFactorRequest) valid() bool {
	switch b.Method {
	case string(mfasvc.SecondFactorTOTP), string(mfasvc.SecondFactorRecoveryCode):
		return b.Code != "" && len(b.Response) == 0
	case string(mfasvc.SecondFactorPasskey):
		return b.Code == "" && len(b.Response) != 0
	default:
		return false
	}
}

var (
	// errSecondFactorFailed is the one answer of each refused second factor.
	// The audit entry holds the real reason.
	errSecondFactorFailed = &codedError{
		status: http.StatusUnauthorized, code: errcode.MFASecondFactorFailed, args: nil,
		message: "The second factor is not valid. Run `opendustpan status` and sign in again.",
	}
	// errSecondFactorUnavailable is the answer when a store cannot answer.
	errSecondFactorUnavailable = &codedError{
		status: http.StatusServiceUnavailable, code: errcode.MFAUnavailable, args: nil,
		message: "the second factor cannot be checked: try again later",
	}
)

// secondFactorOperationLabels names the routes in the description.
func secondFactorOperationLabels() map[string]apidesc.Label {
	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodPost, secondFactorPath): apidesc.Name("signInWithSecondFactor", tagSignIn).
			WithBodies(
				apidesc.Typed[secondFactorRequest]("SecondFactorRequest", passkeyJSONSchema()), apidesc.NoBody,
			),
		apidesc.Pattern(http.MethodPost, secondFactorPasskeyPath): apidesc.
			Name("beginSecondFactorPasskey", tagSignIn).
			WithBodies(
				apidesc.NoBody,
				apidesc.Typed[passkeyRequestOptions]("PasskeyRequestOptions", passkeyJSONSchema()),
			),
	}
}

// secondFactorRoutes returns the routes of the second factor, or none when the
// handler has no gate or no budget: no route checks a code or starts a ceremony
// with no limit.
func (h *Handler) secondFactorRoutes() []Route {
	if h.signIn == nil || h.signIn.secondFactor == nil || h.signIn.passwords == nil ||
		h.signIn.secondFactorBegins == nil {
		return nil
	}

	return []Route{{
		Method: http.MethodPost, Path: secondFactorPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
		ActionsFor: nil, OpaqueDenial: false, Serve: h.secondFactor,
	}, {
		Method: http.MethodPost, Path: secondFactorPasskeyPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
		ActionsFor: nil, OpaqueDenial: false, Serve: h.secondFactorPasskey,
	}}
}

// answerPending answers a correct password that needs a second factor: 202
// with the pending cookie and no session cookie.
func (h *Handler) answerPending(w http.ResponseWriter, p mfasvc.PendingSignIn) {
	http.SetCookie(w, browserCookie(
		session.PendingCookie, p.Cookie, p.ExpiresAt.Sub(h.signIn.sessions.Now()), http.SameSiteStrictMode,
	))
	w.WriteHeader(http.StatusAccepted)
}

// admitSecondFactor does the checks of both routes that come before the
// pending sign-in. It reports whether the request can go on, and answers when
// it cannot. ownSite checks where the request comes from: a route
// with no body cannot ask for a JSON media type.
func (h *Handler) admitSecondFactor(
	w http.ResponseWriter, r *http.Request, ownSite func(*sessionauth.Checker, *http.Request) bool,
) bool {
	ctx := r.Context()

	noReferrer(w)

	// Defense in depth: secondFactorRoutes mounts this route only with a gate
	// and the password budget. This check stays so that a change to the route
	// table never serves a check of a code with no limit.
	if h.signIn == nil || h.signIn.secondFactor == nil || h.signIn.passwords == nil {
		h.writeError(ctx, w, errSecondFactorUnavailable)

		return false
	}

	// Login CSRF: refuse a request of another site before the budget and
	// before the body is read. It spends nothing.
	//
	// Defense in depth: the browser sends the pending cookie to this site only
	// (SameSite=Strict). This check does not rely on the browser.
	if !ownSite(h.signIn.checker, r) {
		h.recordOtherSiteSignIn(ctx, r, secondFactorSignInRoute())
		h.writeError(ctx, w, errSecondFactorFailed)

		return false
	}

	if err := h.admitPassword(r); err != nil {
		h.writeError(ctx, w, err)

		return false
	}

	return true
}

// pendingCookieOf returns the pending cookie of r. A request with no cookie
// goes on with an empty value: the gate refuses it and writes the audit entry.
func pendingCookieOf(r *http.Request) string {
	value, _ := apidesc.Cookie(r, session.PendingCookie)

	return value
}

// secondFactor takes the second factor of the pending sign-in of the browser.
// It answers 204 with the session cookie. Each refusal spends one unit of the
// password budget of the source address and answers 401 with one text.
func (h *Handler) secondFactor(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if !h.admitSecondFactor(w, r, (*sessionauth.Checker).SignInFromBody) {
		return
	}

	var req secondFactorRequest
	if err := textbody.Decode(w, r, maxPasskeyBody, &req); err != nil || !req.valid() {
		h.failPassword(ctx)
		h.refuseSecondFactorBody(w, r)

		return
	}

	entry := signInEntry(r, secondFactorActor, session.ActionSignIn)

	in, err := h.signIn.secondFactor.Finish(ctx, entry, pendingCookieOf(r), &mfasvc.FactorAnswer{
		Method: mfasvc.SecondFactor(req.Method), Code: req.Code, Response: req.Response,
	})
	if err != nil {
		h.answerSecondFactorError(w, r, err)

		return
	}

	http.SetCookie(w, sessionCookie(in.Secret.Reveal(), h.sessionLength(ctx, in.Session)))
	http.SetCookie(w, browserCookie(session.PendingCookie, "", -1, http.SameSiteStrictMode))
	h.setAccessCookie(ctx, w, &in.Session, secondFactorStep(in.Factor))
	w.WriteHeader(http.StatusNoContent)
}

// secondFactorStep returns the fresh step that a sign-in with the factor f
// gives. A recovery code signs the person in and gives no step. An unknown
// factor gives none either.
func secondFactorStep(f mfasvc.SecondFactor) sessionauth.SignInMethod {
	if f == mfasvc.SecondFactorTOTP || f == mfasvc.SecondFactorPasskey {
		return sessionauth.SignInPasswordMFA
	}

	return sessionauth.SignInNoStep
}

// secondFactorPasskey answers 200 with the options of the passkey ceremony.
// Each start writes a challenge row, so it spends one unit of the budget of these
// starts of the address. The budget has no part in the sign-in with a passkey.
func (h *Handler) secondFactorPasskey(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	if !h.admitSecondFactor(w, r, (*sessionauth.Checker).SignInFromOrigin) {
		return
	}

	entry := signInEntry(r, secondFactorActor, session.ActionSignIn)

	options, err := h.signIn.secondFactor.PasskeyOptions(ctx, entry, pendingCookieOf(r), h.spendSecondFactorStart)
	if err != nil {
		h.answerSecondFactorError(w, r, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, json.RawMessage(options))
}

// spendSecondFactorStart uses one unit of the budget of the starts of a passkey
// as a second factor. It refuses a start over the budget.
//
// Defense in depth: secondFactorRoutes mounts no route without the budget. The
// nil check stays so that a change to the route table never serves a start with
// no limit.
func (h *Handler) spendSecondFactorStart(ctx context.Context) error {
	if h.signIn == nil || h.signIn.secondFactorBegins == nil {
		return identity.ErrRateLimited
	}

	if _, err := h.signIn.secondFactorBegins.Take(ctx); err != nil {
		return fmt.Errorf("second factor start budget: %w", err)
	}

	return nil
}

// answerSecondFactorError answers an error of the gate, which wrote the audit
// entry or returned mfasvc.ErrNotRecorded. A store that cannot answer and a start
// over its budget are no wrong factor, so the password budget of the address does
// not change.
func (h *Handler) answerSecondFactorError(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	limited := errors.Is(err, identity.ErrRateLimited)

	if errors.Is(err, mfasvc.ErrNotRecorded) {
		reason, code := reasonSecondFactorOutage, secondFactorOutageCode
		if limited {
			reason, code = reasonSecondFactorBudget, secondFactorBudgetCode
		}

		h.recordFreeRefusal(r, secondFactorActor, mfasvc.ActionSecondFactorRefused, reason, code)
	}

	switch {
	case limited:
		h.writeError(ctx, w, err)

		return
	case errors.Is(err, mfa.ErrUnavailable):
		h.writeError(ctx, w, errSecondFactorUnavailable)

		return
	}

	h.failPassword(ctx)
	h.writeError(ctx, w, errSecondFactorFailed)
}

// refuseSecondFactorBody writes the audit entry of a body that is not valid,
// and answers 401. The entry holds no part of the body.
func (h *Handler) refuseSecondFactorBody(w http.ResponseWriter, r *http.Request) {
	e := signInEntry(r, secondFactorActor, mfasvc.ActionSecondFactorRefused)
	e.At = h.now()
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindSecurity
	e.Outcome = audit.OutcomeDenied
	e.Object = passkeySignInObject
	e.Changes = []audit.Change{{Key: "cause", Old: nil, New: "request body not valid", Layer: "", TakesEffect: ""}}

	// A client that closes its connection cannot stop the append.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refusalAppendTimeout)
	defer cancel()

	if _, err := h.audit.AppendServer(ctx, e); err != nil {
		h.failAudit(ctx)
	}

	h.writeError(r.Context(), w, errSecondFactorFailed)
}
