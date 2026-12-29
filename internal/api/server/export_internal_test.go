package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// The helpers below serve the black-box tests of the rotation handler. The
// tests call the handler without the route in front of it, so the checks of
// the handler are the only layer that they reach.

// NewBreakGlassRotateRefusalHandlerForTest returns a handler that has only an
// authorizer, an audit store and a clock. It has no principal service and no
// passkey service, so a handler check that is removed reads the account first
// and fails on the missing service.
func NewBreakGlassRotateRefusalHandlerForTest(
	authz identity.Authorizer, entries audit.ServerStore, now time.Time,
) *Handler {
	h := new(Handler)
	h.authz = authz
	h.audit = entries
	h.logger = slog.New(slog.DiscardHandler)
	h.now = func() time.Time { return now }

	return h
}

// WithoutAccessForTest returns a copy of h with no access service, as a server
// that wires none.
func WithoutAccessForTest(h *Handler) *Handler {
	c := *h
	c.access = nil

	return &c
}

// ServeBreakGlassRotateForTest calls the rotation handler of h with p as the
// caller, without the route and its checks.
func ServeBreakGlassRotateForTest(h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal) {
	h.rotateBreakGlass(w, r, p, identity.ServerObject())
}

// ServeBreakGlassAddForTest calls the add handler of h with p as the caller,
// without the route and its checks.
func ServeBreakGlassAddForTest(h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal) {
	h.addBreakGlass(w, r, p, identity.ServerObject())
}

// ServeBreakGlassStaleRefusalForTest answers r with the refusal of a
// break-glass write whose fresh check returned a stale sign-in, with p as the
// caller. The request of the test decides whether a console session is
// present.
func ServeBreakGlassStaleRefusalForTest(h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal) {
	h.breakGlassRefusal(r.Context(), w, r, p, reauthenticateError{url: localSignInPath, window: time.Hour})
}

// WithPrincipalForTest returns ctx carrying p, as enforce stores the caller
// before it runs a resolver, so a test can call a resolver directly.
func WithPrincipalForTest(ctx context.Context, p identity.Principal) context.Context {
	return withPrincipal(ctx, p)
}

// ServeAccessLimitSaveForTest calls the save of an access limit through the
// route of h, with p as the caller and a console session whose sign-in is
// now. The route table, the authentication and the policy check are not in
// the way, so a test reaches the freshness check and the group reach check
// with the caller that it names.
func ServeAccessLimitSaveForTest(
	h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	var caller sessionCaller

	caller.Match.Session.AuthTime = h.signIn.sessions.Now()
	caller.Match.Session.Provider = "corp"
	caller.Match.Owner.Kind = principal.KindPerson
	caller.Fresh = sessionauth.FreshFact{At: h.signIn.sessions.Now(), Kind: session.FreshSSO, MFAAt: time.Time{}}

	ctx := context.WithValue(r.Context(), sessionKey{}, caller)
	h.fresh(identity.ActionNamespaceManageGates, h.writeAccessLimit)(w, r.WithContext(ctx), p, obj)
}

// ServeRedeemFirstAdministratorForTest calls the redeem of the first
// administrator with p as the caller and a console session whose sign-in is now
// and whose owner is the owner that the test names. The session
// checker never gives such an owner for a real session, so a test reaches the
// owner check of the handler only through this function.
func ServeRedeemFirstAdministratorForTest(
	h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal, owner session.Owner,
) {
	var caller sessionCaller

	caller.Match.Session.ID = "ses-seam"
	caller.Match.Session.AuthTime = h.signIn.sessions.Now()
	caller.Match.Session.Provider = "corp"
	caller.Match.Owner = owner

	ctx := context.WithValue(r.Context(), sessionKey{}, caller)
	h.redeemFirstAdministrator(w, r.WithContext(ctx), p, identity.ServerObject())
}

// ErrInvalidBodyForTest is the error of a request body that is not valid JSON.
var ErrInvalidBodyForTest = errInvalidBody

// ErrOverrideSwitchesBodyForTest is the error of a switch change without the
// body that it needs.
var ErrOverrideSwitchesBodyForTest = errOverrideSwitchesBody

// ErrInvalidNamespaceBodyForTest is the error of a namespace create body that
// is not valid JSON.
var ErrInvalidNamespaceBodyForTest = errInvalidNamespaceBody

// ErrNamespaceCursorForTest is the error of a cursor that does not decode to a
// namespace name.
var ErrNamespaceCursorForTest = errNamespaceCursor

// ClassifyForTest returns the status and the message that the error
// responses of the handlers give for err.
func ClassifyForTest(err error) (int, string) {
	f := classify(err)

	return f.status, f.message
}

// TokenCodeForTest returns the code of the catalog that the token classifier
// gives for err, and false when the classifier maps no error.
func TokenCodeForTest(err error) (string, bool) {
	f, ok := classifyToken(err)
	if !ok {
		return "", false
	}

	return f.code, true
}

// ClassifyAgentForTest returns the status and the message that classifyAgent
// gives for err.
func ClassifyAgentForTest(err error) (int, string) {
	f, ok := classifyAgent(err)
	if !ok {
		return 0, ""
	}

	return f.status, f.message
}

// WriteAgentRefusalForTest writes the refusal of err with the guard of h, as
// the agent routes do. A test sends a service error to the refusal path with
// it, without the checks that a route runs before the service.
func (h *Handler) WriteAgentRefusalForTest(
	w http.ResponseWriter, r *http.Request, p identity.Principal, action identity.Action, err error,
) {
	h.writeAgentRefusal(w, r, p, action, err)
}

// ReviewExportErrorForTest returns the error of an export that failed and
// whose audit entry also failed, so a test reads its message.
func ReviewExportErrorForTest(export, appendErr error) error {
	return reviewExportError{export: export, append: appendErr}
}

// WriteErrorForTest writes the error answer of err, as a handler of the
// installation API does.
func WriteErrorForTest(w http.ResponseWriter, r *http.Request, err error) {
	var h Handler

	h.logger = slog.New(slog.DiscardHandler)
	h.writeError(r.Context(), w, err)
}

// WriteEnterErrorForTest writes the answer of a failed enter of maintenance
// mode with err, as the enter handler does.
func WriteEnterErrorForTest(w http.ResponseWriter, r *http.Request, err error) {
	var h Handler

	h.logger = slog.New(slog.DiscardHandler)
	h.writeEnterError(r.Context(), w, err)
}

// WriteErrorLogForTest writes the error answer of err with logger, so a test
// can read the log line of the answer.
func WriteErrorLogForTest(w http.ResponseWriter, r *http.Request, err error, logger *slog.Logger) {
	var h Handler

	h.logger = logger
	h.writeError(r.Context(), w, err)
}

// ServeEmptyForTest serves r with a handler that has no route, so every path
// answers the 404 of an unknown route.
func ServeEmptyForTest(w http.ResponseWriter, r *http.Request) {
	var h Handler

	h.logger = slog.New(slog.DiscardHandler)
	h.mux = newPatternMux()
	h.ServeHTTP(w, r)
}

// ServeRouteForTest serves r with route through the registration wrapper of h,
// so a test can exercise the wrapper on a route that it builds.
func (h *Handler) ServeRouteForTest(w http.ResponseWriter, r *http.Request, route Route) {
	h.enforce(route)(w, r)
}

// DevCodeSignInForTest calls the dev sign-in handler of h directly, as the
// route table would, so a test sees what the handler alone does when its
// route is not mounted.
func DevCodeSignInForTest(h *Handler, w http.ResponseWriter, r *http.Request) {
	//nolint:exhaustruct_v5 // The handler ignores the caller and the object.
	h.devCodeSignIn(w, r, identity.Principal{}, identity.Object{})
}

// CodedErrorForTest returns a coded error with status, code, message and
// values, so a test can give the answer a code or arguments that the catalog
// refuses.
func CodedErrorForTest(status int, code, message string, values ...errcode.Value) error {
	return &codedError{status: status, code: code, message: message, args: values}
}

// SignInRefusalForTest returns the refusal of a sign-in with reason, as the
// sign-in handler builds it.
func SignInRefusalForTest(reason string) error { return signInRefusalError{reason: reason} }

// The body, query and store errors of the token and principal routes, for the
// test of their answers.
var (
	ErrTokenBodyForTest              = errTokenBody
	ErrRotateBodyForTest             = errRotateBody
	ErrTokenQueryForTest             = errTokenQuery
	ErrPolicyBodyForTest             = errPolicyBody
	ErrBreakGlassGoneForTest         = errBreakGlassGone
	ErrPrincipalTokenBodyForTest     = errPrincipalTokenBody
	ErrNoTokenStoreForTest           = errNoTokenStore
	ErrPrincipalBodyForTest          = errPrincipalBody
	ErrPrincipalChangeBodyForTest    = errPrincipalChangeBody
	ErrGroupBodyForTest              = errGroupBody
	ErrGroupChangeBodyForTest        = errGroupChangeBody
	ErrMemberBodyForTest             = errMemberBody
	ErrNamespacePrincipalBodyForTest = errNamespacePrincipalBody
	ErrPageQueryForTest              = errPageQuery
	ErrNoPrincipalStoreForTest       = errNoPrincipalStore
)

// CompleteLocalForTest gives the password sign-in in to the sign-in service,
// as the password route does after the check of the password, so that a test
// can send it a hostile Assertion that the service never makes. It returns
// true when the service started a session.
func (h *Handler) CompleteLocalForTest(w http.ResponseWriter, r *http.Request, in localusersvc.SignedIn) bool {
	_, ok := h.completeLocal(w, r, in)

	return ok
}

// BodyTooLargeForTest returns the error of a body longer than limit bytes.
func BodyTooLargeForTest(limit int64) error {
	return errBodyTooLarge(limit)
}

// MarkAllTempAdminForTest calls markAllTempAdmin on each body type that holds
// principals, and returns the bodies in the order of the arguments.
func MarkAllTempAdminForTest(bodies ...any) []any {
	out := make([]any, 0, len(bodies))
	for _, b := range bodies {
		out = append(out, markAllTempAdmin(b))
	}

	return out
}

// PrincipalBodiesForTest returns one body of each type that holds a person.
func PrincipalBodiesForTest() []any {
	p := principalResponse{
		ID: "p1", Subject: "", Name: "", DisplayName: "", Kind: "person", Source: "", CreatedAt: "", UpdatedAt: "",
		DisabledAt: nil, Namespace: "", GroupCount: 0, TemporaryAdministrator: false, TemporaryExpiresAt: nil,
	}
	m := memberResponse{AddedAt: "", Principal: p}

	return []any{
		p,
		principalListResponse{Principals: []principalResponse{p}, NextCursor: "", Total: 1},
		m,
		memberListResponse{Members: []memberResponse{m}, NextCursor: "", Total: 1},
	}
}

// FlagsOfBodiesForTest returns the banner flag of the person of each body of
// PrincipalBodiesForTest, in the same order.
func FlagsOfBodiesForTest(bodies []any) []bool {
	flags := make([]bool, 0, len(bodies))

	for _, b := range bodies {
		switch v := b.(type) {
		case principalResponse:
			flags = append(flags, v.TemporaryAdministrator)
		case principalListResponse:
			flags = append(flags, v.Principals[0].TemporaryAdministrator)
		case memberResponse:
			flags = append(flags, v.Principal.TemporaryAdministrator)
		case memberListResponse:
			flags = append(flags, v.Members[0].Principal.TemporaryAdministrator)
		default:
			flags = append(flags, false)
		}
	}

	return flags
}

// FirstAdminErrorForTest maps an error of the first administrator to the
// answer of the route, as the handlers do.
func FirstAdminErrorForTest(err error) error { return firstAdminError(err) }

// GateScopeOfForTest is gateScopeOf, for the tests of the black-box package
// server_test.
func GateScopeOfForTest(r *http.Request, obj identity.Object) (gate.Scope, error) {
	return gateScopeOf(r, obj)
}

// CheckBreakGlassDisplayNameForTest calls the display name check of the
// break-glass routes alone. The routes decode the body as JSON, and JSON
// decoding replaces each invalid UTF-8 byte with U+FFFD, so only this call
// brings an invalid UTF-8 name to the UTF-8 branch of the check.
func CheckBreakGlassDisplayNameForTest(s string) error {
	return checkBreakGlassDisplayName(s)
}

// BreakGlassDisplayNameRuneForTest reports whether the allowlist of the
// break-glass display name accepts r.
func BreakGlassDisplayNameRuneForTest(r rune) bool {
	return breakGlassDisplayNameRune(r)
}

// BreakGlassActorForTest returns the actor that the break-glass routes build
// for r, so a test can reach the branch of a request with no console session
// without the fresh check in front of it.
func BreakGlassActorForTest(h *Handler, r *http.Request, e audit.Entry, p identity.Principal) *mfasvc.Actor {
	return h.breakGlassActor(r, e, p)
}

// RefineBackupStartErrorForTest runs the refinement of a refused backup start
// of h on err, so that the black-box tests can send it an error that no
// backup start returns today.
func RefineBackupStartErrorForTest(ctx context.Context, h *Handler, err error) error {
	return h.refineBackupStartError(ctx, err)
}

// RefineRestoreStartErrorForTest runs the refinement of a refused restore
// start of h on err.
func RefineRestoreStartErrorForTest(ctx context.Context, h *Handler, err error) error {
	return h.refineRestoreStartError(ctx, err)
}

// AuditRefusedRestoreForTest writes the entry of a refused restore start of h
// for backupID, with no check of the ID before it, so that the tests reach the
// check of the entry alone.
func AuditRefusedRestoreForTest(r *http.Request, h *Handler, p identity.Principal, backupID string, err error) {
	h.auditRefusedRestore(r, p, backupID, err)
}

// CheckConsoleSignInForTest is checkConsoleSignIn.
func CheckConsoleSignInForTest(signIn *SignIn, c consolesignin.Condition) error {
	return checkConsoleSignIn(signIn, c)
}

// ConsoleSignInOff is what a server with no console sign-in names for a
// condition: the status and the error code of the answer of a password check,
// the cause in its audit reason, and the value of the record of a fresh step
// that the server did not ask for.
type ConsoleSignInOff struct {
	Code   string
	Cause  consolesignin.Condition
	Skip   any
	Status int
}

// ConsoleSignInOffForTest returns what a server with no console sign-in
// names for the condition c.
func ConsoleSignInOffForTest(c consolesignin.Condition) ConsoleSignInOff {
	answer := consoleSignInOffError(c)

	return ConsoleSignInOff{
		Code: answer.code, Cause: consoleSignInOffCause(c), Skip: freshStepSkipped(c).New, Status: answer.status,
	}
}

// CheckSignInFreshnessForTest runs the fresh step check of h on r as the
// console session caller. The session checker never gives the session of a
// principal that is not a person, so a test reaches that guard of the handler
// only through this function.
func CheckSignInFreshnessForTest(h *Handler, r *http.Request, caller *sessionauth.Caller) error {
	return h.checkSignInFreshness(r.WithContext(context.WithValue(r.Context(), sessionKey{}, *caller)))
}

// WithSessionForTest returns r as a request of the console session caller.
func WithSessionForTest(r *http.Request, caller *sessionauth.Caller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), sessionKey{}, *caller))
}

// LimitStepForTest returns the verdict v of a step under the window d, as the
// fresh step check of the handler limits it.
func LimitStepForTest(d time.Duration, v sessionauth.StepVerdict) sessionauth.StepVerdict {
	w, ok := newFreshWindow(d)
	if !ok {
		return sessionauth.StepRefused
	}

	return w.limit(v)
}

// SetProviderAdminForTest sets the service of the stored sign-in providers of
// h. Call it before h serves a request.
func SetProviderAdminForTest(h *Handler, admin *session.ProviderAdmin) {
	var cfg SignIn

	cfg.Admin = admin
	h.signIn.admin, h.signIn.methods = admin, cfg.StepMethod
}

// OwnershipEntriesForTest calls ownershipEntries, the read of the text of when.
func OwnershipEntriesForTest(raw json.RawMessage) ([]gate.OwnershipEntry, error) {
	return ownershipEntries(raw)
}

// RefusalReasonForTest calls refusalReason, the reason of the failure entry
// of a refused change.
func RefusalReasonForTest(err error) string { return refusalReason(err) }

// SetMFAForTest replaces the MFA policy of h. Call it before h serves a
// request.
func SetMFAForTest(h *Handler, policy mfa.PolicySource) { h.signIn.mfa = policy }

// SetSecondFactorForTest sets the gate of the second factor of h. Call it before
// h serves a request.
func SetSecondFactorForTest(h *Handler, svc SecondFactorService) { h.signIn.secondFactor = svc }

// RemoveSecondFactorForTest removes the gate of the second factor of h. Call
// it before h serves a request.
func RemoveSecondFactorForTest(h *Handler) { h.signIn.secondFactor = nil }

// CompleteSignInForTest gives the Assertion a and the return path returnPath
// directly to the end of a sign-in through the provider that a names. The start
// and the callback of a sign-in, which check the path too, do not run.
func CompleteSignInForTest(
	h *Handler, w http.ResponseWriter, r *http.Request, a session.Assertion, returnPath string,
) error {
	provider, _, err := h.signIn.provider(r.Context(), a.ProviderID)
	if err != nil {
		return err
	}

	h.completeSignIn(w, r, &provider, &signInOutcome{
		unit: nil,
		err:  nil, returnPath: returnPath, peer: netip.Addr{}, assertion: a,
	})

	return nil
}
