// Package signinsvc is the sign-in service. After a sign-in method returns an
// Assertion, or an error, the service does the same steps in the same order
// for every method, so that no HTTP adapter has its own copy of them:
//
//  1. It checks the Assertion.
//  2. It checks that the provider of the route is the provider of the
//     Assertion, and that the kind of the method is the kind of the provider.
//     For a provider of the configuration, it then writes the record of what
//     identifies the people of the provider, or compares it with the record.
//  3. It finds or makes the principal, and runs the service classification
//     rules in the same transaction as the write. A service principal gets no
//     session. The source of a new principal comes from the kind of the method,
//     never from a second value.
//  4. For a method that reports the person as disabled, it disables the
//     principal that exists, and refuses the sign-in.
//  5. It applies the group claims, when a group applier exists.
//  6. It starts the session with the kind of the method, the factors and the
//     time.
//
// An error at a step refuses the sign-in and changes nothing of the later
// steps. Each refusal writes one audit entry with the real reason, the
// provider ID and the kind of the method. The entry never holds a password,
// a ticket, a code or an assertion.
//
// The local password reads its own records and has its own entry,
// CompleteLocal. It checks the Assertion and starts the session with the
// generation that the check of the password read.
//
// A password method (LDAP) has its own entry, CompletePassword. It counts the
// failures of the typed name and of the person that the method found, stops a
// locked attempt before the password reaches the directory, and then does the
// steps above.
package signinsvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// ErrMissingDependency reports a Config without a required port.
var ErrMissingDependency = errors.New("sign-in service needs a dependency")

// ErrRemovalAlertUnrecorded reports that the removal alert and the audit
// entry of its failure could not be written, so the sign-in was refused.
var ErrRemovalAlertUnrecorded = errors.New("the removal alert and its audit entry could not be written")

// ErrNoMembershipSource reports a provider whose method kind changes no
// membership: the group values of its sign-in are not applied.
var ErrNoMembershipSource = errors.New("the sign-in provider has no membership source")

// Reasons of a refused sign-in, in the audit entry. No reason holds a
// password, a ticket, a code, a token, a state or a cookie value.
const (
	ReasonAssertion          = "sign-in assertion is not valid"
	ReasonProviderMismatch   = "assertion names another provider than the route"
	ReasonProviderBinding    = "sign-in provider does not match its record"
	ReasonProviderChanged    = "sign-in provider changed during the sign-in"
	ReasonMethodMismatch     = "assertion method is not the method of the provider"
	ReasonNoSource           = "sign-in method has no principal source"
	ReasonProviderKind       = "sign-in provider has no method kind that the service accepts"
	ReasonNoPrincipal        = "no principal"
	ReasonDisabled           = "principal is disabled"
	ReasonNotTarget          = "principal cannot sign in through an identity provider"
	ReasonTargetLookup       = "temporary administrator read failed"
	ReasonSubject            = "subject is not valid"
	ReasonSubjectLength      = "subject over 255 bytes"
	ReasonOpenIDAnswer       = "ID token was refused"
	ReasonAnswer             = "identity provider answer failed a check"
	ReasonProviderError      = "identity provider answered an error"
	ReasonDirectoryRejected  = "directory refused the sign-in"
	ReasonUnavailable        = "identity provider is not available"
	ReasonDirectoryAddress   = "address of the directory is outside the allowed ranges"
	ReasonDirectoryPlain     = "connection to the directory has no TLS and egress.allowPlainConnections does not allow it"
	ReasonReplay             = "sign-in value was used before"
	ReasonBinding            = "callback does not match the sign-in request"
	ReasonInput              = "sign-in input is not valid"
	ReasonNoAssertion        = "request carries no sign-in assertion"
	ReasonGroupsMissing      = "sign-in answer has no groups"
	ReasonProviderOff        = "sign-in provider is off"
	ReasonMethodFailed       = "sign-in method failed for a reason that the service does not know"
	ReasonSubjectDisabled    = "identity provider reports the person as disabled"
	ReasonDisableNoPrincipal = "identity provider reports a person with no principal as disabled"
	ReasonDisableNotTarget   = "identity provider reports a principal as disabled that it cannot manage"
	ReasonDisableFailed      = "identity provider reports the person as disabled, and the disable failed"
	ReasonLocalPrincipalGone = "principal of the local user was not found"
	ReasonDisableLastAdmin   = "identity provider reports the last administrator as disabled, and the server keeps the person"
	ReasonSecondFactor       = "password needs a second factor and built-in MFA asked for none"
	ReasonGenerationChanged  = "session generation changed during the sign-in"
	// ReasonSubjectMissing is a code of the catalog: an administrator finds a
	// provider that sends no sub claim by it.
	ReasonSubjectMissing = errcode.SignInSubjectMissing
	// ReasonUntrustedProxy is a code of the catalog: an administrator finds a
	// request that did not come through the proxy of the provider by it.
	ReasonUntrustedProxy = errcode.SignInUntrustedProxy
)

// Answer tells an HTTP adapter which answer a refusal gets.
type Answer int

const (
	// AnswerFailed is the answer of a method or an Assertion that failed:
	// the sign-in failed and the person starts again.
	AnswerFailed Answer = iota + 1
	// AnswerRefused is the answer of a sign-in that the server refuses for
	// a reason about the principal. The reason is safe to show.
	AnswerRefused
)

// RefusedError is the error of a refused sign-in. The service wrote the audit
// entry before it returned the RefusedError, unless IsUnrecorded says no. Reason is safe to show: it holds no
// secret.
type RefusedError struct {
	// Reason is the real reason, as the audit entry records it.
	Reason string
	// Answer is the answer that the adapter gives.
	Answer Answer
	cause  error
	// unrecorded is true when the failure budget of the address was spent, so
	// the service wrote no entry.
	unrecorded bool
}

// Error implements error.
func (r *RefusedError) Error() string {
	if r.cause == nil {
		return "sign-in refused: " + r.Reason
	}

	return "sign-in refused: " + r.Reason + ": " + r.cause.Error()
}

// Unwrap returns the error of the method, or nil.
func (r *RefusedError) Unwrap() error { return r.cause }

// IsUnrecorded reports whether err is a refusal with no audit entry of its own,
// because the failure budget of the address was spent. The caller records it
// through a limiter.
func IsUnrecorded(err error) bool {
	var refused *RefusedError

	return errors.As(err, &refused) && refused.unrecorded
}

// Provider is what the service needs to know about the provider of a route.
type Provider struct {
	// ID is the provider ID of the route.
	ID string
	// Kind is the kind of the method of the provider. The Assertion must
	// carry the same kind.
	Kind session.MethodKind
	// AutoCreate makes a principal at the first sign-in of a person.
	AutoCreate bool
	// Stored is what the method used of a provider that the API keeps, or nil for
	// a provider of the configuration. The service compares it with the stored
	// provider before it reaches the person, and the store compares it again in the
	// write that changes the memberships and in the write that creates the session.
	Stored *session.ProviderConfig
	// AddressSetting names the setting of the address ranges that a connection
	// to the directory may reach. The audit entry of a refused address names it.
	// It is empty for a provider that is not a directory.
	AddressSetting string
}

// Request is a sign-in that a method completed. The adapter copies the
// fields. It never passes the HTTP request.
type Request struct {
	// MethodErr is the error of the method, or nil.
	MethodErr error
	// Entry carries the source address, the user agent, the request ID and
	// the channel of the request. The service fills the other fields.
	Entry audit.Entry
	// Peer is the address of the TCP connection of a sign-in with the trusted
	// header of a proxy, never the address of a forwarded header. The audit
	// entry of a refusal shows it. The zero Addr is a sign-in of another
	// method.
	Peer netip.Addr
	// Provider is the provider of the route.
	Provider Provider
	// Assertion is the Assertion of the method. For ErrSubjectDisabled it
	// holds only the provider ID, the subject and the method.
	Assertion session.Assertion
	// verifiedPerson is the person of the passkey that the server checked, for
	// the entry of a refusal. It is empty for every other method.
	verifiedPerson string
	// spend uses one unit of the failure budget of the address for a refusal. A
	// refusal with a spent budget gets no entry of its own. Nil records each
	// refusal: the caller then has its own budget in front of the service.
	spend func(ctx context.Context) bool
}

// LocalRequest is a sign-in that the local password completed. The
// Assertion comes from the records of the local user. Generation and
// ChangeRequired come from the same read of the record.
type LocalRequest struct {
	// Entry is as in Request.
	Entry audit.Entry
	// PrincipalID is the principal of the record of the local user. The
	// Assertion must name it.
	PrincipalID string
	// UserID is the ID of the local user. The Assertion must name it as its
	// subject.
	UserID string
	// Assertion is the Assertion of the check of the password.
	Assertion session.Assertion
	// Generation is the session generation that the read of the record
	// returned. The session must carry it.
	Generation uint64
	// Counts are the failure counts of the password, for the end of a sign-in
	// with a second factor.
	Counts []authgate.PasswordCount
	// ChangeRequired reports that the person must change the password.
	ChangeRequired bool
	// SecondFactorRequired reports a password next to an SSO provider: it
	// never gives a session alone.
	SecondFactorRequired bool
}

// Result is a started session, or a pending sign-in that needs a second
// factor.
type Result struct {
	// Pending is the pending sign-in. When its field Needed is true, the
	// Result holds no session, and the adapter sets the pending cookie.
	Pending mfasvc.PendingSignIn
	// Session is the new session.
	Session session.Session
	// Secret is the secret of the session cookie.
	Secret session.Secret
	// Method is the kind of the method that signed the person in.
	Method session.MethodKind
	// ChangeRequired reports that the person must change the password. Only
	// the local password sets it.
	ChangeRequired bool
	// BreakGlass reports a session of a break-glass account. The adapter
	// limits the cookie of such a session to the break-glass limit.
	BreakGlass bool
	// AuthTimeKnown reports that the method proved the time of the
	// authentication, the AuthTime of the session. Only then can the access
	// cookie carry an SSO fact.
	AuthTimeKnown bool
}

// Bindings keeps the record of what identifies the people of each provider.
type Bindings interface {
	// Bind records the issuer or the directory of the provider id when it has
	// no record, and compares it with the record when it has one. It returns an
	// error that matches session.ErrIssuerChanged for another record,
	// session.ErrBindingLost or session.ErrProviderHasPeople when the record is
	// gone and people signed in before, and session.ErrProviderNotFound for a
	// provider that is not in the configuration.
	Bind(ctx context.Context, id string) error
	// CheckStored compares used, the provider that the sign-in read, with the
	// stored provider of now. It is
	// session.ProviderSessionStore.CheckStoredProvider.
	CheckStored(ctx context.Context, used *session.ProviderConfig) error
}

// ProviderReads are the reads of the transaction of a membership change that compare a
// stored provider. The reads of a principal.MemberCheck implement them.
type ProviderReads interface {
	// CheckStoredProvider is session.ProviderSessionStore.CheckStoredProvider in the
	// transaction.
	CheckStoredProvider(ctx context.Context, used *session.ProviderConfig) error
}

// StoredCheck returns the check that a membership change runs in its transaction for
// a sign-in that read the stored provider used, or nil for a provider of the
// configuration. It fails closed for reads that cannot compare a provider.
func StoredCheck(used *session.ProviderConfig) principal.MemberCheck {
	if used == nil {
		return nil
	}

	return func(ctx context.Context, r principal.GroupReads) error {
		reads, ok := r.(ProviderReads)
		if !ok {
			return fmt.Errorf("%w: reads of the stored providers", ErrMissingDependency)
		}

		return reads.CheckStoredProvider(ctx, used)
	}
}

// Principals finds or makes the principal of a sign-in.
type Principals interface {
	// SignInPrincipal is principal.Service.SignInPrincipal.
	SignInPrincipal(ctx context.Context, e audit.Entry, in principal.SignInInput) (principal.Principal, bool, error)
	// NewSignInPerson is principal.Service.NewSignInPerson.
	NewSignInPerson(in principal.SignInInput) (principal.Principal, error)
}

// Disabler disables a principal. It is the record store of package
// principal.
type Disabler interface {
	// DisablePrincipal sets the disable time of the principal id and appends
	// e in the same transaction.
	DisablePrincipal(ctx context.Context, id string, e audit.Entry) error
}

// Generations bumps the session generation of a principal, so that each
// session of the person ends.
type Generations interface {
	// BumpGeneration is session.PrincipalStateStore.BumpGeneration.
	BumpGeneration(
		ctx context.Context, id string, cause session.BumpCause, expected uint64, e audit.Entry,
	) (uint64, error)
}

// Sessions starts sessions and reads the clock.
type Sessions interface {
	// Start is session.Sessions.Start.
	Start(ctx context.Context, e audit.Entry, in session.Start) (session.Session, session.Secret, error)
	// Now returns the time of the clock of the service.
	Now() time.Time
}

// Audit writes the entries of the installation.
type Audit interface {
	// AppendServer writes e in the scope of the installation.
	AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// SecondFactor decides whether a correct password needs a second factor.
// *mfasvc.Gate meets it.
type SecondFactor interface {
	// Begin makes the pending sign-in of the password f when it needs a
	// second factor. An error means no session.
	Begin(ctx context.Context, base audit.Entry, f *mfasvc.FirstFactor) (mfasvc.PendingSignIn, error)
}

// Removals records the members that a group claim sync removed, for the
// removal alert. Nil records nothing.
type Removals interface {
	// Record stores one removal of each group in groupIDs for source, and
	// alerts the administrators when the removals reach a limit. An error
	// does not refuse the sign-in: the service records the failed alert and
	// goes on. It refuses only when that record fails too.
	Record(ctx context.Context, source principal.RemovalSource, groupIDs []string) error
}

// Config holds the ports of a Service. Groups may be nil: the service then
// applies no group claim, and the audit entry of the session says so.
type Config struct {
	// Bindings is asked before a provider of the configuration makes, finds or
	// disables a person.
	Bindings   Bindings
	Principals Principals
	// Accounts runs the service classification rules on each sign-in through an
	// identity provider.
	Accounts    Accounts
	Disabler    Disabler
	Generations Generations
	Sessions    Sessions
	Audit       Audit
	// TempAdmins tells the temporary administrators among the principals. The
	// service refuses a sign-in and a disable for one.
	TempAdmins principal.TempAdmins
	// Groups applies the group claims of an Assertion. Nil means that no
	// mapping exists, so no sign-in joins a group.
	Groups principal.GroupClaimApplier
	// Removals records the removals of a group claim sync for the removal
	// alert. Nil records nothing.
	Removals Removals
	// States reads the state of a person for the passkey sign-in. Nil means
	// that the passkey sign-in refuses every request.
	States States
	// SecondFactor stands between a correct password and the session. It needs
	// States. Nil means that the server has no built-in MFA.
	SecondFactor SecondFactor
	// NextToSSO reports whether the password sign-in is set to on next to an
	// SSO provider. Nil means that it is not.
	NextToSSO func(ctx context.Context) (bool, error)
	// Locks counts the failed attempts of a password method. Nil, or a nil
	// NameKeys, means that CompletePassword refuses every request.
	Locks authgate.NameLockCounter
	// NameKeys reads the key of the digests of the counts of Locks.
	NameKeys NameKeys
	Logger   *slog.Logger
	// OnAuditFailure is called when an audit entry cannot be written. Nil
	// means no call.
	OnAuditFailure func()
}

// Service is the sign-in service.
type Service struct {
	cfg Config
}

// New returns a Service. It returns ErrMissingDependency when cfg lacks a
// required port.
func New(cfg Config) (*Service, error) {
	switch {
	case cfg.Bindings == nil:
		return nil, fmt.Errorf("%w: provider bindings", ErrMissingDependency)
	case cfg.Principals == nil:
		return nil, fmt.Errorf("%w: principals", ErrMissingDependency)
	case cfg.Accounts == nil:
		return nil, fmt.Errorf("%w: accounts", ErrMissingDependency)
	case cfg.Disabler == nil:
		return nil, fmt.Errorf("%w: disabler", ErrMissingDependency)
	case cfg.Generations == nil:
		return nil, fmt.Errorf("%w: generations", ErrMissingDependency)
	case cfg.Sessions == nil:
		return nil, fmt.Errorf("%w: sessions", ErrMissingDependency)
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: audit log", ErrMissingDependency)
	case cfg.TempAdmins == nil:
		return nil, fmt.Errorf("%w: temporary administrators", ErrMissingDependency)
	case cfg.SecondFactor != nil && cfg.States == nil:
		return nil, fmt.Errorf("%w: person states of the second factor", ErrMissingDependency)
	case cfg.Logger == nil:
		return nil, fmt.Errorf("%w: logger", ErrMissingDependency)
	}

	return &Service{cfg: cfg}, nil
}

// SourceOf returns the principal source of a person that the first sign-in
// of the method kind makes. It is the only place that derives a source.
// A kind with no source, an empty kind and an unknown kind return false:
// the sign-in is refused. It never defaults to a source.
func SourceOf(kind session.MethodKind) (principal.Source, bool) {
	if kind == session.MethodOIDC {
		return principal.SourceOIDC, true
	}

	if kind == session.MethodOAuth {
		return principal.SourceOAuth, true
	}

	if kind == session.MethodLDAP {
		return principal.SourceLDAP, true
	}

	if kind == session.MethodCAS {
		return principal.SourceCAS, true
	}

	if kind == session.MethodHeader {
		return principal.SourceHeader, true
	}

	// SAML gets its source with the first adapter of the method. The local methods make no principal here. An
	// empty or unknown kind has no source.
	return "", false
}

// membershipSourceOf returns the source of the memberships that the group
// values of a sign-in of the method kind change: ldap for an LDAP
// directory, and claim for each other method that sends group values. It is
// the only place that derives a membership source. A local method, an empty
// kind and an unknown kind return false: no membership changes.
func membershipSourceOf(kind session.MethodKind) (principal.MembershipSource, bool) {
	if kind == session.MethodLDAP {
		return principal.MembershipSourceLDAP, true
	}

	if slices.Contains([]session.MethodKind{
		session.MethodOIDC, session.MethodOAuth, session.MethodSAML, session.MethodCAS, session.MethodHeader,
	}, kind) {
		return principal.MembershipSourceClaim, true
	}

	// A local method sends no group values. An empty or unknown kind is no
	// method.
	return "", false
}

// IsRefusal reports whether err is a *RefusedError.
func IsRefusal(err error) bool {
	var refused *RefusedError

	return errors.As(err, &refused)
}

// Complete finishes a sign-in of a method port: it does the steps of the
// package comment and starts the session. It returns a *RefusedError for a
// sign-in that it refuses, after it wrote the audit entry. The refusal wraps
// session.ErrProviderDisabled or session.ErrProviderNotFound when a stored provider
// went off between the lookup and the start. It returns another error when a store
// fails.
func (s *Service) Complete(ctx context.Context, req *Request) (Result, error) {
	return s.finishMethod(ctx, req, nil)
}

// CompleteLocal finishes a sign-in of the local password. The Assertion
// comes from the records of the local user, not from a method port. The
// service checks it, checks that it names the person of the record, and
// starts the session with the generation of the record. It returns a
// *RefusedError for a sign-in that it refuses, after it wrote the audit
// entry.
func (s *Service) CompleteLocal(ctx context.Context, req *LocalRequest) (Result, error) {
	var none Result

	a := &req.Assertion
	ref := &Request{
		verifiedPerson: "",
		spend:          nil,
		Peer:           netip.Addr{},
		MethodErr:      nil,
		Entry:          req.Entry,
		Assertion:      req.Assertion,
		Provider: Provider{
			AddressSetting: "",
			ID:             session.LocalProviderID,
			Kind:           session.MethodLocalPassword,
			AutoCreate:     false,
			Stored:         nil,
		},
	}

	// Defense in depth: the service of the local users builds the Assertion
	// from the record of the check. This check stays so that a change of that
	// service cannot start a session from an Assertion that fails the limits
	// of a sign-in.
	if err := session.CheckAssertion(*a, s.cfg.Sessions.Now()); err != nil {
		return none, s.refuse(
			ctx,
			ref,
			&refusal{reason: ReasonAssertion, answer: AnswerFailed, idpSubject: "", cause: err},
		)
	}

	if reason := checkLocal(req); reason != "" {
		return none, s.refuse(ctx, ref, &refusal{reason: reason, answer: AnswerFailed, idpSubject: "", cause: nil})
	}

	e := entryOf(&req.Entry, principal.LocalSubjectPrefix+req.UserID, "")
	e.Changes = startChanges(a)

	if req.ChangeRequired {
		e.Changes = append(e.Changes, change("changeRequired", "true"))
	}

	pending, err := s.secondFactor(ctx, e, &mfasvc.FirstFactor{
		AuthTime: a.AuthTime, PersonID: a.PrincipalID, Provider: session.LocalProviderID,
		Generation: req.Generation, Counts: req.Counts, Stored: nil,
		SSOProviderExists: req.SecondFactorRequired, LocalPasswordSet: req.SecondFactorRequired,
	})
	if err != nil || pending.Needed {
		return pendingResult(ref, pending), err
	}

	// Defense in depth: the service of the local users refuses this password
	// while built-in MFA is off, and the gate asks for the factor while it is
	// on. This check stays so that a change of the setting between the two
	// reads never gives a session for the password alone.
	if req.SecondFactorRequired {
		return none, s.refuse(ctx, ref, &refusal{
			reason: ReasonSecondFactor, answer: AnswerFailed, idpSubject: "", cause: nil,
		})
	}

	out := s.startSession(ctx, e, &session.Start{
		AuthTime: a.AuthTime, PrincipalID: a.PrincipalID, Provider: session.LocalProviderID,
		SourceIP: e.SourceIP, UserAgent: e.UserAgent, Generation: req.Generation, Stored: nil, Reason: "", Alert: nil,
	})

	if errors.Is(out.err, session.ErrGenerationChanged) {
		// A reset, a password change or a disable after the check of the
		// password changed the generation.
		return none, s.refuse(ctx, ref, &refusal{
			reason: ReasonGenerationChanged, answer: AnswerFailed, idpSubject: "", cause: out.err,
		})
	}

	res, err := s.started(ctx, ref, "", &out)
	res.ChangeRequired = err == nil && req.ChangeRequired

	return res, err
}

// admit does the first two steps of a sign-in of a method port: it checks the
// provider of the route, the Assertion, and the route against the Assertion.
// It returns the principal source of the method kind, or the refusal.
func (s *Service) admit(ctx context.Context, req *Request) (principal.Source, *refusal) {
	if reason := checkProviderKind(&req.Provider); reason != "" {
		return "", &refusal{reason: reason, answer: AnswerFailed, idpSubject: "", cause: nil}
	}

	a := &req.Assertion

	// Step 1.
	if err := session.CheckAssertion(*a, s.cfg.Sessions.Now()); err != nil {
		s.cfg.Logger.WarnContext(ctx, "sign-in refused", slog.String("provider", req.Provider.ID),
			slog.String("error", err.Error()))

		return "", &refusal{reason: ReasonAssertion, answer: AnswerFailed, idpSubject: "", cause: err}
	}

	// Step 2.
	if reason := checkRoute(&req.Provider, a); reason != "" {
		return "", &refusal{reason: reason, answer: AnswerFailed, idpSubject: "", cause: nil}
	}

	source, ok := SourceOf(a.Method)
	if !ok {
		return "", &refusal{reason: ReasonNoSource, answer: AnswerFailed, idpSubject: "", cause: nil}
	}

	// Refuse before the subject reaches the audit entry: the entry keeps the
	// composed subject. The refusal names the provider only.
	if len(session.SubjectPrefix(req.Provider.ID)+a.Subject) > session.MaxAssertionSubject {
		return "", &refusal{reason: ReasonSubjectLength, answer: AnswerRefused, idpSubject: "", cause: nil}
	}

	return source, nil
}

// bindProvider makes sure that the provider matches its record before the
// sign-in reaches a person, and refuses the sign-in when the record names another
// issuer or directory. A provider of the configuration gets its record when it has
// none. A failed read or write returns the error, so the sign-in stops.
//
// Defense in depth: the start of the server does the same check for a provider of
// the configuration, and the write that creates the session compares a stored
// provider again. This check does not rely on them. A restore can remove or
// replace a record while the server runs, and a rebind can move a stored provider
// after the method read it. The person of the old directory must then not be
// found, made or disabled.
func (s *Service) bindProvider(ctx context.Context, req *Request) error {
	err := s.checkBinding(ctx, &req.Provider)
	if err == nil {
		return nil
	}

	r := bindingRefusal(err)
	if r == nil {
		return fmt.Errorf("check the record of the sign-in provider: %w", err)
	}

	s.cfg.Logger.WarnContext(ctx, "sign-in refused: the sign-in provider does not match its record",
		slog.String("provider", req.Provider.ID), slog.String("error", err.Error()))

	return s.refuse(ctx, req, r)
}

// checkBinding compares the provider p with its record.
func (s *Service) checkBinding(ctx context.Context, p *Provider) error {
	if p.Stored == nil {
		return s.cfg.Bindings.Bind(ctx, p.ID)
	}

	// Defense in depth: the adapter sets both from one provider. This check stays
	// so that the check of one provider never lets a person of another one in.
	if p.Stored.ID != p.ID {
		return fmt.Errorf("%w: the sign-in of %q used %q", session.ErrIssuerChanged, p.ID, p.Stored.ID)
	}

	return s.cfg.Bindings.CheckStored(ctx, p.Stored)
}

// bindingRefusal returns the refusal of a sign-in whose provider does not match
// its record or changed after the method read it, and nil for another error.
func bindingRefusal(err error) *refusal {
	reason := ReasonProviderBinding

	switch {
	case errors.Is(err, session.ErrProviderChanged):
		reason = ReasonProviderChanged
	case errors.Is(err, session.ErrProviderDisabled):
		reason = ReasonProviderOff
	case errors.Is(err, session.ErrIssuerChanged), errors.Is(err, session.ErrBindingLost),
		errors.Is(err, session.ErrProviderHasPeople), errors.Is(err, session.ErrProviderNotFound),
		errors.Is(err, session.ErrDirectoryInUse):
	default:
		return nil
	}

	return &refusal{reason: reason, answer: AnswerFailed, idpSubject: "", cause: err}
}

// isTarget reports whether the principal p is the person of the subject that
// an identity provider may sign in or disable: a person of exactly this
// subject, in no namespace, not a break-glass account and not a temporary
// administrator. A failed read of the temporary administrators returns
// false and the error, and the caller fails closed.
func (s *Service) isTarget(ctx context.Context, p *principal.Principal, subject string) (bool, error) {
	if p.Subject != subject || p.Kind != principal.KindPerson || p.Namespace != "" || p.BreakGlass {
		return false, nil
	}

	// Defense in depth: SignInPrincipal refuses a temporary administrator too.
	// This check does not rely on it, so that a faulty lookup can never start
	// a session for, or disable, a temporary administrator.
	temp, err := s.cfg.TempAdmins.IsTempAdmin(ctx, p.ID)
	if err != nil {
		// The read failed: fail closed. The caller refuses, and the refusal
		// names the failed read.
		return false, err
	}

	return !temp, nil
}

// checkLocal returns the reason for which the Assertion of req is not the
// Assertion of the local password of the person of the record, or "".
func checkLocal(req *LocalRequest) string {
	a := &req.Assertion

	switch {
	case a.ProviderID != session.LocalProviderID:
		return ReasonProviderMismatch
	case a.Method != session.MethodLocalPassword:
		return ReasonMethodMismatch
	case req.PrincipalID == "" || a.PrincipalID != req.PrincipalID || a.Subject != req.UserID:
		// The Assertion must name the person of the record.
		return ReasonAssertion
	case req.Generation == 0:
		// Defense in depth: the record of the password never gives the generation 0. A start with 0
		// takes the generation of now and does not compare, so a change of the
		// credentials after the check would be missed. This check stays so that a
		// faulty reader cannot start such a session. It does not rely on it.
		return ReasonGenerationChanged
	default:
		return ""
	}
}

// secondFactor asks the gate whether the password f needs a second factor.
func (s *Service) secondFactor(
	ctx context.Context, e audit.Entry, f *mfasvc.FirstFactor,
) (mfasvc.PendingSignIn, error) {
	var none mfasvc.PendingSignIn

	if s.cfg.SecondFactor == nil {
		return none, nil
	}

	p, err := s.cfg.SecondFactor.Begin(ctx, e, f)
	if err != nil {
		// The gate wrote the audit entry.
		return none, fmt.Errorf("begin the second factor: %w", err)
	}

	return p, nil
}

// directorySecondFactor is secondFactor for the password of a directory. The
// directory knows no session generation, so it reads the one of the person.
func (s *Service) directorySecondFactor(
	ctx context.Context, e audit.Entry, f *mfasvc.FirstFactor,
) (mfasvc.PendingSignIn, error) {
	var none mfasvc.PendingSignIn

	if s.cfg.SecondFactor == nil {
		return none, nil
	}

	state, err := s.cfg.States.PrincipalState(ctx, f.PersonID)
	if err != nil {
		return none, s.stateUnavailable(ctx, e, f.PersonID, err)
	}

	f.Generation = state.Generation

	if s.cfg.NextToSSO != nil {
		next, ssoErr := s.cfg.NextToSSO(ctx)
		if ssoErr != nil {
			// Fail closed: while built-in MFA is on, the password then needs
			// a second factor.
			s.cfg.Logger.WarnContext(ctx, "the facts about the SSO providers cannot be read: "+
				"the sign-in asks for a second factor while built-in MFA is on",
				slog.String("cause", causeType(ssoErr)))

			next = true
		}

		f.SSOProviderExists, f.LocalPasswordSet = next, next
	}

	return s.secondFactor(ctx, e, f)
}

// stateUnavailable writes the entry of a password whose person cannot be read,
// and returns an error that wraps mfa.ErrUnavailable. The sign-in fails closed.
func (s *Service) stateUnavailable(ctx context.Context, e audit.Entry, person string, cause error) error {
	e.At, e.Namespace, e.Kind = s.cfg.Sessions.Now(), audit.ServerScope, audit.KindSecurity
	e.Action, e.Outcome, e.Object = mfasvc.ActionSecondFactorRefused, audit.OutcomeDenied, principal.Ref(person)
	e.Changes = []audit.Change{change("cause", "the state of the person cannot be read")}

	// A client that goes away cannot stop the entry of its own refusal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denyTimeout)
	defer cancel()

	if _, err := s.cfg.Audit.AppendServer(ctx, e); err != nil {
		if s.cfg.OnAuditFailure != nil {
			s.cfg.OnAuditFailure()
		}

		s.cfg.Logger.ErrorContext(ctx, "the entry of a refused sign-in was not written",
			slog.String("cause", causeType(err)))
	}

	return fmt.Errorf("%w: read the state of the person of a password: %w", mfa.ErrUnavailable, cause)
}

// pendingResult returns the Result of a pending sign-in: it has no session.
func pendingResult(req *Request, p mfasvc.PendingSignIn) Result {
	var out Result

	out.Pending = p
	out.Method = req.Provider.Kind

	return out
}

// startResult is what the store answered to the start of a session.
type startResult struct {
	err    error
	sess   session.Session
	secret session.Secret
}

// startSession starts the session in with the audit entry e.
func (s *Service) startSession(ctx context.Context, e audit.Entry, in *session.Start) startResult {
	sess, secret, err := s.cfg.Sessions.Start(ctx, e, *in)

	return startResult{err: err, sess: sess, secret: secret}
}

// finishMethod is Complete with the failure counts of a password method.
func (s *Service) finishMethod(ctx context.Context, req *Request, counts []authgate.PasswordCount) (Result, error) {
	var none Result

	if req.MethodErr != nil && checkProviderKind(&req.Provider) == "" {
		return none, s.methodFailed(ctx, req)
	}

	// Steps 1 and 2.
	source, r := s.admit(ctx, req)
	if r != nil {
		return none, s.refuse(ctx, req, r)
	}

	if err := s.bindProvider(ctx, req); err != nil {
		return none, err
	}

	a := &req.Assertion
	subject := session.SubjectPrefix(req.Provider.ID) + a.Subject

	// Step 3.
	e := entryOf(&req.Entry, subject, a.Subject)

	p, r, err := s.signInAccount(ctx, req, &e, source)
	if r != nil {
		return none, s.refuse(ctx, req, r)
	}

	if err != nil {
		return none, err
	}

	// Defense in depth: signInAccount refuses each account that is not a
	// person, and SignInPrincipal returns only a person of this subject,
	// and refuses a temporary administrator. This check does not rely on it, so
	// that a faulty lookup can never start a session for another person, for a
	// principal of another kind or for a temporary administrator.
	target, targetErr := s.isTarget(ctx, &p, subject)
	if targetErr != nil {
		s.cfg.Logger.WarnContext(ctx, "sign-in refused: the read of the temporary administrators failed",
			slog.String("provider", req.Provider.ID), slog.String("cause", causeType(targetErr)))

		return none, s.refuse(ctx, req, &refusal{
			reason: ReasonTargetLookup, answer: AnswerFailed, idpSubject: a.Subject, cause: targetErr,
		})
	}

	if !target {
		return none, s.refuse(ctx, req, &refusal{
			reason: ReasonNotTarget, answer: AnswerRefused, idpSubject: a.Subject, cause: nil,
		})
	}

	return s.startOrPend(ctx, req, e, p.ID, counts)
}

// startOrPend applies the groups of the sign-in and starts the session of the
// person, or starts a pending sign-in when a directory password needs a second
// factor.
func (s *Service) startOrPend(
	ctx context.Context, req *Request, e audit.Entry, person string, counts []authgate.PasswordCount,
) (Result, error) {
	var none Result

	a := &req.Assertion

	// Step 5.
	note, err := s.applyGroups(ctx, e, &req.Provider, a, person)
	if err != nil {
		return none, s.groupsFailed(ctx, req, a.Subject, err)
	}

	// Step 6.
	e.Changes = startChanges(a)
	if note != "" {
		e.Changes = append(e.Changes, change("groups", note))
	}

	at := authTime(a, s.cfg.Sessions.Now())

	if req.Provider.Kind == session.MethodLDAP {
		pending, beginErr := s.directorySecondFactor(ctx, e, &mfasvc.FirstFactor{
			AuthTime: at, PersonID: person, Provider: req.Provider.ID, Generation: 0, Stored: req.Provider.Stored,
			Counts: counts, SSOProviderExists: false, LocalPasswordSet: false,
		})
		if beginErr != nil || pending.Needed {
			return pendingResult(req, pending), beginErr
		}
	}

	out := s.startSession(ctx, e, &session.Start{
		AuthTime:    at,
		PrincipalID: person,
		Provider:    req.Provider.ID,
		SourceIP:    e.SourceIP,
		UserAgent:   e.UserAgent,
		Generation:  0,
		Stored:      req.Provider.Stored,
		Reason:      "",
		Alert:       nil,
	})

	return s.started(ctx, req, a.Subject, &out)
}

// started turns the result of the start of a session into the Result or the
// refusal.
func (s *Service) started(ctx context.Context, req *Request, idpSubject string, out *startResult) (Result, error) {
	var none Result

	unbound := bindingRefusal(out.err)

	switch {
	case out.err == nil:
		return Result{
			Pending: mfasvc.PendingSignIn{ExpiresAt: time.Time{}, Cookie: "", Needed: false},
			Session: out.sess, Secret: out.secret, Method: req.Assertion.Method, ChangeRequired: false,
			BreakGlass: false, AuthTimeKnown: req.Assertion.AuthTimeKnown,
		}, nil
	case errors.Is(out.err, session.ErrRequestBinding):
		return none, s.refuse(
			ctx,
			req,
			&refusal{reason: ReasonBinding, answer: AnswerFailed, idpSubject: "", cause: session.ErrRequestBinding},
		)
	case unbound != nil:
		// A disable, a delete, a change or a rebind committed after the first check of
		// this sign-in, or a restore replaced the record.
		unbound.idpSubject = idpSubject

		return none, s.refuse(ctx, req, unbound)
	case errors.Is(out.err, session.ErrPrincipalDisabled):
		return none, s.refuse(ctx, req, &refusal{
			reason: ReasonDisabled, answer: AnswerRefused, idpSubject: idpSubject, cause: nil,
		})
	case errors.Is(out.err, session.ErrPrincipalNotFound):
		reason := ReasonNotTarget
		if req.Provider.ID == session.LocalProviderID {
			// The local password has no identity provider.
			reason = ReasonLocalPrincipalGone
		}

		return none, s.refuse(ctx, req, &refusal{
			reason: reason, answer: AnswerRefused, idpSubject: idpSubject, cause: nil,
		})
	default:
		return none, fmt.Errorf("start the session: %w", out.err)
	}
}

// applyGroups applies the group claims of the Assertion a to the principal
// principalID. It returns a note for the audit entry of the session. With no
// applier, or without groups in the Assertion, it changes no membership. A
// refused add is not an error.
func (s *Service) applyGroups(
	ctx context.Context, e audit.Entry, p *Provider, a *session.Assertion, principalID string,
) (string, error) {
	if !a.GroupsPresent {
		return "", nil
	}

	if s.cfg.Groups == nil {
		return noGroupMapping, nil
	}

	// Defense in depth: checkProviderKind refuses a provider whose kind is not
	// a method port before the session starts. This check stays so that a new
	// caller of applyGroups cannot change memberships with no source.
	source, ok := membershipSourceOf(p.Kind)
	if !ok {
		return "", fmt.Errorf("%w: kind %q of provider %q", ErrNoMembershipSource, p.Kind, p.ID)
	}

	// The membership entries are server-scope change entries, like the entry
	// of a refused sign-in. The caller's base entry holds no time or scope.
	e.At = s.cfg.Sessions.Now()
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Object = "principal:" + principalID
	e.Outcome = audit.OutcomeSuccess

	// Defense in depth: Complete compared a stored provider before it reached the
	// person, and the write of the session compares it again. The check in the
	// transaction of the memberships does not rely on them: after a rebind, the old
	// directory must change no membership, because a personal token of the person
	// uses the membership with no session.
	res, err := s.cfg.Groups.ApplyGroupClaims(ctx, e, principal.GroupClaims{
		PrincipalID: principalID, Source: source, SourceID: p.ID, Groups: a.Groups, Present: true,
		SourceCheck: StoredCheck(p.Stored),
	})
	if err != nil {
		return "", fmt.Errorf("apply the group claims of a sign-in: %w", err)
	}

	removed := slices.Concat(res.Removed, res.Suspended)

	if s.cfg.Removals != nil && len(removed) > 0 {
		source := principal.RemovalSource{Kind: principal.RemovalSourceIdentityProvider, ID: p.ID}

		if err := s.cfg.Removals.Record(ctx, source, removed); err != nil {
			if alertErr := s.removalAlertFailed(ctx, e, source, principalID, err); alertErr != nil {
				return "", alertErr
			}
		}
	}

	if res.NoMapping {
		return noGroupMapping, nil
	}

	return fmt.Sprintf("added %d, removed %d, suspended %d, refused %d, unmapped %d",
		len(res.Added), len(res.Removed), len(res.Suspended), len(res.Refused), len(res.Unmapped)), nil
}

// removalAlertFailed records an alert of the removals that could not be
// written. The sign-in goes on when the entry of its failure is written. It
// returns ErrRemovalAlertUnrecorded when that entry fails too.
func (s *Service) removalAlertFailed(
	ctx context.Context, e audit.Entry, source principal.RemovalSource, principalID string, alertErr error,
) error {
	s.cfg.Logger.ErrorContext(ctx, "the removal alert was not written",
		slog.String("code", errcode.PrincipalRemovalAlertFailed),
		slog.String("source_kind", string(source.Kind)),
		slog.String("source_id", source.ID),
		slog.String("error", alertErr.Error()))

	if err := s.recordRemovalAlertFailure(ctx, e, source, principalID); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "the audit entry of the failed removal alert was not written",
			slog.String("source_kind", string(source.Kind)), slog.String("source_id", source.ID),
			slog.String("error", err.Error()))

		if s.cfg.OnAuditFailure != nil {
			s.cfg.OnAuditFailure()
		}

		return fmt.Errorf("%w: %w", ErrRemovalAlertUnrecorded, err)
	}

	return nil
}

// recordRemovalAlertFailure writes the audit entry of an alert of the
// removals that could not be written.
func (s *Service) recordRemovalAlertFailure(
	ctx context.Context, e audit.Entry, source principal.RemovalSource, principalID string,
) error {
	// Only the request context of the sign-in entry carries over. Its
	// changes and its token do not describe the failed alert.
	entry := audit.Entry{
		At: s.cfg.Sessions.Now(), Namespace: audit.ServerScope, Subject: string(source.Kind) + ":" + source.ID,
		IDPSubject: "", TokenID: "", Action: principal.AuditActionMassRemovalAlert,
		Object: principal.Ref(principalID), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: e.SourceIP, UserAgent: e.UserAgent, Channel: e.Channel,
		Kind: audit.KindSecurity, Outcome: audit.OutcomeFailure, RequestID: e.RequestID, ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: errcode.PrincipalRemovalAlertFailed,
		Origin: nil,
	}

	_, err := s.cfg.Audit.AppendServer(ctx, entry)

	return err
}

// noGroupMapping is the note that an entry holds for an Assertion with
// groups when no applier exists.
const noGroupMapping = "not applied: no group mapping exists"

// groupsFailed returns the error of a sign-in whose group values were not
// applied. A provider with no membership source, and a stored provider that
// changed during the sign-in, are a refused sign-in: it writes the audit entry
// and returns the *RefusedError. Any other error is returned as it is.
func (s *Service) groupsFailed(ctx context.Context, req *Request, idpSubject string, err error) error {
	if errors.Is(err, ErrNoMembershipSource) {
		return s.refuse(ctx, req, &refusal{
			reason: ReasonProviderKind, answer: AnswerFailed, idpSubject: idpSubject, cause: err,
		})
	}

	if r := bindingRefusal(err); r != nil {
		r.idpSubject = idpSubject

		return s.refuse(ctx, req, r)
	}

	return err
}

// checkProviderKind returns the reason for which the provider of the route
// cannot complete a sign-in, or "" for a provider that can. Defense in depth:
// the adapter builds the provider from its method. This check stays so that
// an adapter that passes an empty ID or a kind that is not a method port
// cannot start a session.
func checkProviderKind(p *Provider) string {
	if !session.ValidProviderID(p.ID) || session.ReservedProviderID(p.ID) {
		return ReasonProviderKind
	}

	// The local methods are not method ports, and an empty or unknown kind is
	// not a method.
	if !slices.Contains(methodPortKinds(), p.Kind) {
		return ReasonProviderKind
	}

	return ""
}

// methodPortKinds returns the kinds of the methods that implement a method
// port.
func methodPortKinds() []session.MethodKind {
	return []session.MethodKind{
		session.MethodOIDC, session.MethodOAuth, session.MethodSAML, session.MethodCAS, session.MethodLDAP,
		session.MethodHeader,
	}
}

// checkRoute returns the reason for which the Assertion a does not belong to
// the provider p of the route, or "". The Assertion must name the provider of
// the route, and the kind of the method of the provider. Defense in depth:
// the method names its own provider ID, and CheckAssertion checks the form of
// the ID. This check stays so that a method of one provider can never sign a
// person in as the subject of another provider.
func checkRoute(p *Provider, a *session.Assertion) string {
	switch {
	case a.ProviderID != p.ID:
		return ReasonProviderMismatch
	case a.Method != p.Kind:
		return ReasonMethodMismatch
	default:
		return ""
	}
}

// authTime returns the time of the authentication of a session of the
// Assertion a. A method that proves no time of the authentication, such as
// plain OAuth 2.0, starts a session whose time of the authentication is now.
func authTime(a *session.Assertion, now time.Time) time.Time {
	if a.AuthTimeKnown {
		return a.AuthTime
	}

	return now
}

// principalRefusal returns the reason for which a sign-in cannot name a
// principal, or "" for a found principal or an error of the store.
func principalRefusal(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, principal.ErrNotFound):
		return ReasonNoPrincipal
	case errors.Is(err, principal.ErrDisabled):
		return ReasonDisabled
	case errors.Is(err, principal.ErrNotSignInTarget):
		return ReasonNotTarget
	case errors.Is(err, principal.ErrTempAdminRead):
		return ReasonTargetLookup
	case errors.Is(err, principal.ErrInvalid), errors.Is(err, principal.ErrReservedSubject):
		return ReasonSubject
	default:
		return ""
	}
}

// causeType returns the Go type of the innermost error of err that is not a
// wrapper. The log holds the type only: the text of a store error can hold
// driver text.
func causeType(err error) string {
	last, leaf := "", ""

	for e := err; e != nil; {
		switch t := fmt.Sprintf("%T", e); t {
		case "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		case "*errors.errorString":
			leaf = t
		default:
			last = t
		}

		if next := errors.Unwrap(e); next != nil {
			e = next

			continue
		}

		// errors.Unwrap returned nil, so e has no single cause, and As can
		// match only e itself.
		var multi interface{ Unwrap() []error }
		if !errors.As(e, &multi) {
			return firstSet(last, leaf)
		}

		errs := multi.Unwrap()
		if len(errs) == 0 {
			return firstSet(last, leaf)
		}

		e = errs[len(errs)-1]
	}

	return firstSet(last, leaf)
}

// firstSet returns a if it is not empty, and b otherwise.
func firstSet(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// principalRefusalOf returns the refusal for the reason of principalRefusal.
// A failed read of the temporary administrators is a failure, not a denial:
// the server could not decide. It keeps the cause, and the sign-in stays
// refused (fail closed).
func principalRefusalOf(reason, idpSubject string, err error) *refusal {
	if reason == ReasonTargetLookup {
		return &refusal{reason: reason, answer: AnswerFailed, idpSubject: idpSubject, cause: err}
	}

	return &refusal{reason: reason, answer: AnswerRefused, idpSubject: idpSubject, cause: nil}
}

// startChanges returns the changes of the audit entry of a session: the kind
// of the method and the factors that the server checked.
func startChanges(a *session.Assertion) []audit.Change {
	changes := []audit.Change{change("method", string(a.Method))}

	if len(a.Factors) > 0 {
		factors := make([]string, len(a.Factors))
		for i, f := range a.Factors {
			factors[i] = string(f)
		}

		changes = append(changes, change("factors", strings.Join(factors, ",")))
	}

	if a.Method == session.MethodPasskey {
		// A passkey sign-in needs user verification, so the passkey is the
		// possession of the key and the verification on the device.
		changes = append(changes, change("factorCount", "2"))
	}

	return changes
}

// change returns the audit change of key with the new value.
func change(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

// validText reports whether v is UTF-8 with no control, format or separator
// character and has min to max bytes.
func validText(v string, minLen, maxLen int) bool {
	return len(v) >= minLen && len(v) <= maxLen && utf8.ValidString(v) && !ident.HasHidden(v)
}
