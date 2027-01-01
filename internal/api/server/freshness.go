package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errReauthenticate reports a console session whose sign-in is older than
// the fresh-authentication window of the session policy.
var errReauthenticate = errors.New("the sign-in of this console session is too old for this change")

// reauthenticateError is the refusal of a token change from a console
// session whose sign-in is older than window. URL is the path of a new
// sign-in. For an identity provider it starts a sign-in that asks the
// provider for a new authentication, and the console adds the query
// parameter return. A session of the password sign-in has no start route:
// its URL is the password route (POST /api/dustpan/v1/sign-in/password),
// which is no page to open.
type reauthenticateError struct {
	url    string
	window time.Duration
}

func (e reauthenticateError) Error() string {
	if e.url == signInWebauthnBeginPath {
		return fmt.Sprintf("the sign-in of this console session is older than %s or gives no fresh step, so sign "+
			"in again with a passkey through POST %s before this change", e.window, signInWebauthnBeginPath)
	}

	if e.url != "" && !strings.HasPrefix(e.url, sessionauth.SignInStartPrefix) {
		return fmt.Sprintf("the sign-in of this console session is older than %s, so sign in again with the "+
			"password through POST %s before this change", e.window, e.url)
	}

	return fmt.Sprintf("the sign-in of this console session is older than %s, so sign in again at the identity "+
		"provider before this change", e.window)
}

// Unwrap returns errReauthenticate.
func (reauthenticateError) Unwrap() error { return errReauthenticate }

// errNoFreshnessCheck reports a token change from a console session that
// reached an operation with no freshness check: the route table must wrap
// each token change with serveTokenChange. It fails the request closed.
var errNoFreshnessCheck = errors.New("a token change from a console session has no freshness check")

// errFreshStepRequired is the refusal of a change that needs a fresh
// authentication when the request has no console session. An access token
// never gives a fresh authentication.
var errFreshStepRequired = &codedError{
	status: http.StatusForbidden, code: errcode.MFAFreshStepRequired, args: nil,
	message: sessionauth.FreshStepRequiredMessage,
}

// errFreshAuthOffNoSignIn is the refusal of a change that turns
// freshAuthEnabled off on an installation with no console sign-in. The
// installation cannot ask for the fresh authentication that the change needs.
// The text names the option that turns the setting off at a start.
var errFreshAuthOffNoSignIn = &codedError{
	status: http.StatusForbidden, code: errcode.MFAFreshStepRequired, args: nil,
	message: "a change that turns " + setting.SettingFreshAuthEnabled + " off needs a fresh authentication, and " +
		"this installation has no console sign-in to ask for one: start the server with " +
		"--fresh-auth-enabled=false or DUSTPAN_FRESH_AUTH_ENABLED=false",
}

// freshStepRequiredCode is the errorCode of a change that has no fresh
// authentication.
const freshStepRequiredCode = sessionauth.FreshStepRequiredCode

// freshnessKey carries the freshness check of a token change.
type freshnessKey struct{}

// freshGuardKey carries the fresh step guard of the handler.
type freshGuardKey struct{}

// withFreshness returns ctx with the freshness check and the fresh step
// guard of h. A handler that asks for a step calls it before requireFresh.
// For a console session, ctx also carries the session and its sign-in, so the
// fresh step guard of a service sees them.
func (h *Handler) withFreshness(ctx context.Context) context.Context {
	if caller, ok := ctx.Value(sessionKey{}).(sessionCaller); ok {
		ctx = sessionauth.WithSession(ctx, caller.SignIn())
	}

	ctx = context.WithValue(ctx, freshnessKey{}, h.checkFreshAuth)

	return context.WithValue(ctx, freshGuardKey{}, h.freshGuard)
}

// freshWindow is the fresh-authentication window that a check may compare: 0,
// or a whole count of seconds from session.MinFreshAuth to
// session.MaxFreshAuth. newFreshWindow is the only constructor, so no
// raw duration of the store reaches a comparison.
type freshWindow time.Duration

// newFreshWindow returns the window d when it is 0, or a whole count of
// seconds from session.MinFreshAuth to session.MaxFreshAuth. It
// reports false for each other value.
func newFreshWindow(d time.Duration) (freshWindow, bool) {
	if d == 0 {
		return freshWindow(0), true
	}

	if d < session.MinFreshAuth || d > session.MaxFreshAuth || d%time.Second != 0 {
		return 0, false
	}

	return freshWindow(d), true
}

// asksEachTime reports whether w is 0: a window of 0 asks for a fresh
// authentication at each step, so no sign-in passes.
func (w freshWindow) asksEachTime() bool { return w == 0 }

// limit returns the verdict v of a step under w: under a window of 0, a step
// that passed is stale.
func (w freshWindow) limit(v sessionauth.StepVerdict) sessionauth.StepVerdict {
	// Defense in depth: sessionauth.Fresh refuses a window of 0 in
	// sessionauth.CheckStep, and each other caller of Fresh (the TFE, the
	// issuer, the profile and the Pulumi paths) refuses with it. This check
	// stays, so that this route cannot pass a step if Fresh accepts a window
	// of 0 again.
	if w.asksEachTime() && v == sessionauth.StepPassed {
		return sessionauth.StepStale
	}

	return v
}

// duration returns w as a time.Duration for the comparison of
// sessionauth.Fresh.
func (w freshWindow) duration() time.Duration { return time.Duration(w) }

// requireFresh runs the freshness check of a change on a request with a
// console session. A request with no session, for example one with an
// access token, returns errFreshStepRequired. A request with a session and
// no check in its context returns errNoFreshnessCheck. With the setting
// freshAuthEnabled off, it asks for no step and returns nil.
func requireFresh(r *http.Request) error {
	// Defense in depth: each handler that asks for a step asks the guard
	// through this function, and the services and the store hold the same
	// policy. This guard does not rely on the route table, the services or the
	// store. A request context with no guard requires the step (fail closed).
	ctx := r.Context()

	if guard, ok := ctx.Value(freshGuardKey{}).(freshstep.Guard); ok && guard.Require(ctx, "") == nil {
		return nil
	}

	if _, ok := sessionFromRequest(r); !ok {
		return errFreshStepRequired
	}

	check, ok := r.Context().Value(freshnessKey{}).(func(*http.Request) error)
	if !ok {
		return errNoFreshnessCheck
	}

	return check(r)
}

// freshParam reports whether the start of a sign-in asks for a new
// authentication at the identity provider (fresh=1). Another value of the
// parameter returns errFreshParam.
func freshParam(r *http.Request) (bool, error) {
	switch queryOf(r).Get("fresh") {
	case "":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errFreshParam
	}
}

// freshnessWindow returns the fresh-authentication window of the session policy.
// With no session policy service, it is session.DefaultFreshAuth. It
// asks no setting, so each check of a sign-in reads the same window.
func (h *Handler) freshnessWindow(ctx context.Context) freshWindow {
	set := session.DefaultFreshAuth

	if h.sessions != nil {
		policy, err := h.sessions.Policy(ctx)
		if err != nil {
			// Defense in depth: newFreshWindow refuses a stored window that
			// is out of range, and sessionauth.Fresh refuses a window of 0
			// at the comparison. The server fails closed here as well, so
			// that a policy read that cannot answer cannot widen the window
			// or turn the check off: an unknown window is 0.
			set = 0
		} else {
			set = policy.FreshAuth
		}
	}

	window, ok := newFreshWindow(set)
	if !ok {
		// Defense in depth: ValidFreshAuth refuses an out-of-range
		// window at the write of the session policy (internal/api/server/
		// sessionpolicy.go), and sessionauth.Fresh refuses a window of 0.
		// This check stays, so that a row that another version wrote cannot
		// extend the window or turn the check off: an unknown window
		// refuses like a window of 0.
		window = freshWindow(0)
	}

	return window
}

// checkFreshAuth refuses a token change, or a change of the session
// policy, from a console session whose sign-in is older than the token
// freshness window of the session policy. A request with no console
// session, for example one with an access token, returns
// errFreshStepRequired. A sign-in after now is too old. A window of 0 asks
// at each step, so no sign-in passes. With no session policy
// service, the window is session.DefaultFreshAuth.
//
// With the setting freshAuthEnabled off, it returns nil: nothing is asked.
func (h *Handler) checkFreshAuth(r *http.Request) error {
	// Defense in depth: requireFresh asks the guard too. This guard stays, so
	// that a caller of this check, for example a service through the context,
	// cannot skip the setting. It does not rely on the services or the store.
	if !h.freshRequired(r.Context()) {
		return nil
	}

	return h.checkSignInFreshness(r)
}

// SetFreshPolicy sets the policy that says if a change needs a fresh
// authentication. The server sets it once, before the handler serves a
// request. With no policy, each change needs the step.
func (h *Handler) SetFreshPolicy(p freshstep.Policy) {
	if p == nil {
		// NewGuard refuses a nil policy. The nil PolicyFunc is a policy
		// that always requires the step, so a nil policy fails closed.
		p = freshstep.PolicyFunc(nil)
	}

	h.freshGuard = newFreshGuard(p)
}

// newFreshGuard returns the fresh step guard of p. Its check returns
// errFreshStepRequired, so Require returns nil only when p asks for no step.
// Each site that gets a refusal runs its own check of the request.
func newFreshGuard(p freshstep.Policy) freshstep.Guard {
	guard, err := freshstep.NewGuard(p, func(context.Context, string) error { return errFreshStepRequired })
	if err != nil {
		// NewGuard refuses only a nil policy or a nil check, and both are
		// set here. The zero Guard runs its check and refuses, so this also
		// fails closed.
		return freshstep.Guard{}
	}

	return guard
}

// freshRequired reports whether the installation requires a fresh step. A
// handler with no policy, or a guard that cannot answer, requires it (fail
// closed).
func (h *Handler) freshRequired(ctx context.Context) bool {
	return h.freshGuard.Require(ctx, "") != nil
}

// checkSignInFreshness runs the fresh step check of checkFreshAuth with
// no policy. It is the proof of a person, and the setting does not turn it
// off. A caller that uses it for a step asks the policy first.
//
// It reads the sealed fresh fact of the access cookie of the session, never
// the time of the sign-in alone: the kind of the fact must count for the
// sign-in method of the session (sessionauth.CheckStep). A person with no
// step that counts gets errNoFactorStep. A missing, forged, expired or
// foreign access cookie gives no fact, so the request needs a new step.
func (h *Handler) checkSignInFreshness(r *http.Request) error {
	caller, ok := sessionFromRequest(r)
	if !ok {
		return errFreshStepRequired
	}

	if h.signIn == nil {
		return errNoFreshnessCheck
	}

	window := h.freshnessWindow(r.Context())
	stale := reauthenticateError{
		url:    "",
		window: window.duration(),
	}

	verdict, facts, err := h.stepVerdict(
		r.Context(), caller.SignIn(), h.signIn.sessions.Now(), window.duration(),
		func() (bool, error) { return h.hasFactor(r, &caller) },
	)
	if err != nil {
		// Fail closed: a lookup that cannot answer gives no step.
		return fmt.Errorf("check the fresh step: %w", err)
	}

	verdict = window.limit(verdict)
	if verdict == sessionauth.StepStale {
		stale.url = sessionauth.NewSignInPath(facts, caller.Match.Session.Provider)
	}

	// A fact after now has a negative age and is refused like a stale one.
	switch verdict {
	case sessionauth.StepPassed:
		return nil
	case sessionauth.StepStale:
		return stale
	case sessionauth.StepNoFactor:
		return errNoFactorStep
	case sessionauth.StepRefused:
		// An agent and an unknown method get no step.
		return errFreshStepRequired
	default:
		// An unknown verdict gives no step (fail closed).
		return fmt.Errorf("unknown fresh step verdict %d: %w", verdict, errFreshStepRequired)
	}
}

// fresh wraps a write that needs a fresh authentication: a console session
// must have signed in recently enough. A request with an access token gets
// 403 with the error code mfa.fresh-step-required, and a session with an old
// sign-in, or a session under a window of 0, gets the same 403 with the path
// of a new sign-in. Each refusal writes one failure entry for action on the
// object, best effort.
func (h *Handler) fresh(action identity.Action, serve RouteHandler) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		ctx := h.withFreshness(r.Context())

		r = r.WithContext(ctx)

		// Defense in depth: the handlers behind this wrapper do not check the
		// session themselves, and the route table and the policy check do not
		// know the sign-in time. This check runs for each write, so a new
		// route cannot answer a token by default.
		if err := requireFresh(r); err != nil {
			h.appendObjectChange(r, p, obj, serverChange{
				at: h.now(), action: action, object: obj.String(), outcome: audit.OutcomeFailure,
			})
			h.writeError(ctx, w, err)

			return
		}

		repeatStep(r, stepCheck{ask: requireFresh, caller: p, action: string(action), object: obj.String()})
		serve(w, r, p, obj)
	}
}

// stepCheck is a check of the fresh step that passed before the body of a request, and
// the caller, the action and the object of its audit entry.
type stepCheck struct {
	ask            func(*http.Request) error
	caller         identity.Principal
	action, object string
}

// repeatStep has c run again after the last byte of the body of r: the step can become
// too old while the body arrives.
func repeatStep(r *http.Request, c stepCheck) {
	recheck.Add(r.Context(), recheck.Check{
		Repeat: func() error {
			err := c.ask(r)
			if err == nil {
				return nil
			}

			refused := errors.Is(err, errReauthenticate) || errors.Is(err, errNoFactorStep) ||
				errors.Is(err, errFreshStepRequired)
			if refused {
				return recheck.Denied(err)
			}

			return err
		},
		Denied: nil, Caller: c.caller, Action: c.action, Object: c.object,
		Reason: "the fresh sign-in ended before the end of the request body",
	})
}

// requireFreshBody is requireFresh for a change by p whose body the handler did not
// read yet. The check runs again after the body.
func requireFreshBody(r *http.Request, p identity.Principal, action, object string) error {
	if err := requireFresh(r); err != nil {
		return err
	}

	repeatStep(r, stepCheck{ask: requireFresh, caller: p, action: action, object: object})

	return nil
}

// freshAlways wraps a write that always needs a fresh authentication, whatever
// the setting freshAuthEnabled says: a passkey change and a local-user reset.
// A request with an access token gets 403 with the error code
// mfa.fresh-step-required, and a session with an old sign-in gets the same 403
// with the path of a new sign-in. The refusal is audited as in fresh.
func (h *Handler) freshAlways(action identity.Action, serve RouteHandler) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		ctx := h.withFreshness(r.Context())

		r = r.WithContext(ctx)

		if err := h.requireAlwaysFresh(r); err != nil {
			h.appendObjectChange(r, p, obj, serverChange{
				at: h.now(), action: action, object: obj.String(), outcome: audit.OutcomeFailure,
			})
			h.writeError(ctx, w, err)

			return
		}

		repeatStep(r, stepCheck{ask: h.requireAlwaysFresh, caller: p, action: string(action), object: obj.String()})
		serve(w, r, p, obj)
	}
}

// requireAlwaysFresh runs the sign-in age check of a write that always needs a
// fresh authentication. It reads no setting and no policy of the installation,
// so the setting freshAuthEnabled cannot turn it off. A request with no console
// session, for example one with an access token, returns errFreshStepRequired.
func (h *Handler) requireAlwaysFresh(r *http.Request) error {
	// Defense in depth: checkSignInFreshness refuses a request with no console
	// session too. This check stays, so that a caller cannot reach the age check
	// with an access token if checkSignInFreshness changes.
	if _, ok := sessionFromRequest(r); !ok {
		return errFreshStepRequired
	}

	return h.checkSignInFreshness(r)
}
