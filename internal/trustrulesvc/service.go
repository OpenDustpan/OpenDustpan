// Package trustrulesvc is the service of the workload trust rules of package
// trustrule. It adds the ID, the time, the fence and the audit entry to the
// calls of the Store, and it checks, for each new rule, that the caller can
// act as the principal of the rule and that the issuer is not an issuer of
// this installation.
package trustrulesvc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// Audit actions of the trust rule changes. They are audit values only, never
// authorization actions: the routes declare namespace:manage-trust-rules.
const (
	ActionCreate = "trust-rule:create"
	ActionDelete = "trust-rule:delete"
	// ActionUpdate is the audit action of a rule update. It is an audit
	// value only, never an authorization action: the routes declare
	// namespace:manage-trust-rules.
	ActionUpdate = "trust-rule:update"
	// ActionBundleSave is the audit action of a bundle save.
	ActionBundleSave = "trust-bundle:save"
	// ActionBundleRotate is the audit action of a bundle rotation.
	ActionBundleRotate = "trust-bundle:rotate"
	// ActionBundleDelete is the audit action of a bundle version delete.
	ActionBundleDelete = "trust-bundle:delete"
)

// ErrSignInRequired reports a write by a caller that authenticated with a
// stored access token. A rule lets a workload get new tokens for its
// principal, and a bundle decides which CAs the server trusts, so a token
// that could change them would outlive its own expiry and its revoke.
var ErrSignInRequired = errors.New("sign in to change a trust rule or bundle: an access token cannot")

// ErrStaleToken reports a bundle or rule write from a console session whose
// sign-in is too old. The caller must sign in again.
var ErrStaleToken = errors.New("the sign-in of this console session is too old for this change")

// ErrFreshRequired reports a bundle or rule write with no console session,
// for example with an access token only. The caller needs a fresh
// authentication inside the freshness window.
var ErrFreshRequired = errors.New(
	"a change needs a console session with a recent sign-in; sign in to the console again",
)

// ErrManageTokensDenied marks the refusal of a create whose caller does not
// hold principal:manage-tokens on the principal of the rule. The error that
// carries it also wraps identity.ErrDenied. A denial of the reach check does
// not carry it, so the audit entry of a refused create names the right cause.
var ErrManageTokensDenied = errors.New("the caller does not hold principal:manage-tokens on the principal")

// ErrAccessUnchecked marks the refusal of a create whose access check could
// not run. The error that carries it also wraps the error of the authorizer.
// A denial carries ErrManageTokensDenied instead, so the audit entry names
// the right cause.
var ErrAccessUnchecked = errors.New("the access check could not run")

// ErrReachUnchecked marks the refusal of a create whose reach check could
// not run. The error that carries it also wraps the error of the reach
// check, or identity.ErrDenied when the server has no reach port. A refusal
// that names the missing actions of the principal carries no mark.
var ErrReachUnchecked = errors.New("the reach check could not run")

// ErrFreshUnchecked marks the refusal of a write whose fresh step check could
// not run, for example because the session policy or the MFA policy cannot be
// read. The error that carries it also wraps the error of the check.
var ErrFreshUnchecked = errors.New("the check of the fresh step could not run")

// Namespaces gives the namespace of a read, and the namespace of a write
// with its current fence. *namespace.Service meets it.
type Namespaces interface {
	// Get returns the namespace called name, or namespace.ErrNotFound.
	Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
	// WritableHere returns the namespace called name when this installation
	// may write to it. It returns namespace.ErrNotFound for an unknown
	// namespace.
	WritableHere(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Principals reads the principal records. principal.Store meets it.
type Principals interface {
	// GetPrincipal returns the principal with the ID id, or
	// principal.ErrNotFound when no such principal exists or it was deleted.
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// Reach compares the reach of a caller with the reach of the principal of a
// new rule, as the create and the rotate paths of a token do.
// *accesstoken.Service meets it.
type Reach interface {
	// CheckReach returns an error that wraps identity.ErrDenied when the
	// caller holds principal:manage-tokens on the installation only and does
	// not hold every action of the reach of the principal, or when the reach
	// of the caller, without the paths through the principal, does not cover
	// the reach of each protected group of the principal. The second check
	// applies to a holder of the action on the principal alone too.
	CheckReach(ctx context.Context, caller identity.Principal, principalID string) error
	// RuleIssueCheck returns the check that the store runs again in the
	// write transaction of a rule, under the lock of the grant writes.
	RuleIssueCheck(ctx context.Context, caller identity.Principal, principalID string) accesstoken.IssueCheck
}

// Config holds the dependencies of a Service. Store, Namespaces, Principals
// and Authorizer are required. Bundles is the store of the trust bundles of
// each namespace; nil means the server keeps no bundle, and each bundle
// write is refused. Sessions gives the session policy of the installation:
// nil means the default window of session.DefaultFreshAuth.
type Config struct {
	Store      trustrule.Store
	Bundles    trustrule.BundleStore
	Namespaces Namespaces
	Principals Principals
	Sessions   SessionPolicy
	// Authorizer decides principal:manage-tokens on the principal of a new
	// rule.
	Authorizer identity.Authorizer
	// Reach compares the reach of the caller with the reach of the
	// principal of a new rule. A rule lets a workload get the tokens of
	// its principal, so the right to make a rule is the right to make its
	// tokens. Nil refuses every create: without the port the Service
	// cannot compare the reaches.
	Reach Reach
	// InstallationURLs are the base URLs of the issuers of this
	// installation, for example its public URL. A rule refuses an issuer at
	// or under each of them.
	InstallationURLs []string
	// OwnIssuer is the check of the issuers that this installation signs for
	// itself: its public URL, its issuer base URL and the issuerURL of each
	// namespace. Nil means that the installation has no issuer, and only
	// InstallationURLs apply.
	OwnIssuer OwnIssuer
	// CheckURL checks the issuer of a discovery rule against the egress
	// rules of the server. Nil means the egress rules with no allowed
	// range.
	CheckURL func(raw string) error
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// OwnIssuer decides whether an issuer is an issuer of this installation.
// *issuersvc.Service meets it. An error means that the answer is unknown, and
// the caller refuses.
type OwnIssuer interface {
	OwnsIssuer(ctx context.Context, issuer string) (bool, error)
}

// SessionPolicy gives the session policy of the installation.
// *session.Policies meets it.
type SessionPolicy interface {
	Policy(ctx context.Context) (session.Policy, error)
}

// Service implements the use cases of the trust rules.
type Service struct {
	store      trustrule.Store
	bundles    trustrule.BundleStore
	sessions   SessionPolicy
	namespaces Namespaces
	principals Principals
	authz      identity.Authorizer
	reach      Reach
	ownIssuer  OwnIssuer
	ownURLs    []*url.URL
	checkURL   func(raw string) error
	now        func() time.Time
	// freshGuard says if a write needs a fresh authentication, and runs
	// checkFresh when it does.
	freshGuard freshstep.Guard
	// signInCheck says if a sign-in gives a fresh step. Nil lets the age of
	// the sign-in decide.
	signInCheck SignInCheck
}

// SignInCheck returns nil when the sign-in in gives a fresh step under window,
// and sessionauth.ErrSignInStale when its age is over window. Any other error
// refuses the step.
type SignInCheck func(ctx context.Context, in sessionauth.SignIn, window time.Duration) error

// options holds the values that the options of NewService set.
type options struct {
	freshPolicy freshstep.Policy
	signInCheck SignInCheck
}

// Option changes a Service that NewService makes.
type Option func(*options)

// WithFreshPolicy sets the policy that says if a write needs a fresh
// authentication. With no policy, or a nil policy, a write needs one.
func WithFreshPolicy(p freshstep.Policy) Option {
	return func(o *options) { o.freshPolicy = p }
}

// WithSignInCheck sets the check of the sign-in of a write: the session check
// of the server, which holds the rule of built-in MFA. With no check, or a nil
// check, the age of the sign-in decides.
func WithSignInCheck(check SignInCheck) Option {
	return func(o *options) { o.signInCheck = check }
}

// optionsOf runs opts. It skips a nil option.
func optionsOf(opts []Option) options {
	o := options{freshPolicy: nil, signInCheck: nil}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	return o
}

// newFreshGuard returns the fresh step guard of policy with the check check. A
// nil policy requires a step (fail closed).
func newFreshGuard(
	policy freshstep.Policy, check func(ctx context.Context, subject string) error,
) (freshstep.Guard, error) {
	if policy == nil {
		policy = freshstep.PolicyFunc(nil)
	}

	guard, err := freshstep.NewGuard(policy, check)
	if err != nil {
		return freshstep.Guard{}, fmt.Errorf("%w: fresh step guard: %w", trustrule.ErrMissingDependency, err)
	}

	return guard, nil
}

// NewService returns a Service. It returns trustrule.ErrMissingDependency
// when a required port is missing, and trustrule.ErrInvalid for an
// installation URL that does not parse as an absolute URL.
func NewService(cfg Config, opts ...Option) (*Service, error) {
	switch {
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: trust rule store", trustrule.ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespaces", trustrule.ErrMissingDependency)
	case cfg.Principals == nil:
		return nil, fmt.Errorf("%w: principals", trustrule.ErrMissingDependency)
	case cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: authorizer", trustrule.ErrMissingDependency)
	}

	own, err := parseInstallationURLs(cfg.InstallationURLs)
	if err != nil {
		return nil, err
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	checkURL := cfg.CheckURL
	if checkURL == nil {
		checkURL = func(raw string) error { return egress.CheckURL(raw, egress.HTTPSOnly) }
	}

	s := &Service{
		store: cfg.Store, bundles: cfg.Bundles, sessions: cfg.Sessions, namespaces: cfg.Namespaces,
		principals: cfg.Principals, authz: cfg.Authorizer,
		reach: cfg.Reach, ownIssuer: cfg.OwnIssuer, ownURLs: own, checkURL: checkURL, now: now,
		freshGuard: freshstep.Guard{}, signInCheck: nil,
	}

	o := optionsOf(opts)
	s.signInCheck = o.signInCheck

	guard, err := newFreshGuard(o.freshPolicy, s.checkFresh)
	if err != nil {
		return nil, err
	}

	s.freshGuard = guard

	return s, nil
}

// parseInstallationURLs parses the base URLs of the installation. It skips an
// empty value, and returns trustrule.ErrInvalid for a value that is not an
// absolute URL.
func parseInstallationURLs(raws []string) ([]*url.URL, error) {
	own := make([]*url.URL, 0, len(raws))

	for _, raw := range raws {
		if raw == "" {
			continue
		}

		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("%w: the installation URL %q is not an absolute URL", trustrule.ErrInvalid, raw)
		}

		own = append(own, u)
	}

	return own, nil
}

// Input names the fields of a new rule. The service sorts the conditions by
// their claim names.
type Input struct {
	Name            string
	SpiffeIDPattern string
	Bundle          string
	Issuer          string
	Audience        string
	Keys            trustrule.KeySource
	StaticKeys      string
	PrincipalID     string
	Conditions      []trustrule.Condition
}

// Create makes a rule in the namespace ns for the caller, with the audit
// entry template e: the caller fills where the request came from, and the
// service fills the time, the action, the object and the changes. A create
// needs a fresh authentication inside the freshness window: an access token
// only gives ErrFreshRequired, and a console session with an old sign-in
// gives ErrStaleToken. It returns:
//   - ErrSignInRequired for a caller that authenticated with a stored access
//     token or with a token of a trust rule.
//   - identity.ErrDenied when the caller does not hold
//     namespace:manage-trust-rules on ns, before any read. Any other error of
//     the authorizer refuses the create too, and is returned.
//   - trustrule.ErrInvalid for a rule that fails validation, or for a
//     discovery rule whose issuer the egress rules refuse.
//   - trustrule.ErrIssuerRefused for an issuer of this installation.
//   - trustrule.ErrPrincipal for a principal that is unknown, deleted,
//     disabled, a person, or not a principal of ns.
//   - trustrule.ErrCrossNamespace, with trustrule.ErrPrincipal, for a
//     principal of another namespace.
//   - identity.ErrDenied when the caller does not hold principal:manage-tokens
//     on the principal, and when the caller holds it on the installation only
//     and the reach of the principal is not inside the reach of the caller.
//   - the errors of the namespace read and of Store.Create.
func (s *Service) Create(
	ctx context.Context, caller identity.Principal, e audit.Entry, ns namespace.Name, in Input,
) (trustrule.Rule, error) {
	if err := s.requireWriter(ctx, caller, e.JobID, ns); err != nil {
		return trustrule.Rule{}, err
	}

	r := trustrule.Rule{
		CreatedAt: s.now().UTC().Truncate(time.Millisecond), ID: trustrule.NewID(), Namespace: ns, Name: in.Name,
		Issuer: in.Issuer, Audience: in.Audience, Keys: in.Keys, StaticKeys: in.StaticKeys, Revision: 1,
		SpiffeIDPattern: in.SpiffeIDPattern, Bundle: in.Bundle,
		PrincipalID: in.PrincipalID, CreatedBy: caller.Subject, Conditions: trustrule.SortConditions(in.Conditions),
	}

	// Defense in depth: the handler and the store check the rule too, among
	// them the * in a SPIFFE ID. This check stays so that no other caller
	// can create a rule for the mTLS exchange that names more than one SPIFFE
	// ID.
	if err := r.Validate(); err != nil {
		return trustrule.Rule{}, err
	}

	if err := s.CheckOwnIssuer(ctx, r.Issuer); err != nil {
		return trustrule.Rule{}, err
	}

	if r.Keys == trustrule.KeySourceDiscovery {
		if err := s.checkURL(r.Issuer); err != nil {
			return trustrule.Rule{}, fmt.Errorf("%w: the issuer %q: %w", trustrule.ErrInvalid, r.Issuer, err)
		}
	}

	if err := s.authorizeCreate(ctx, caller, r.PrincipalID); err != nil {
		return trustrule.Rule{}, err
	}

	if principalErr := s.checkPrincipal(ctx, r.PrincipalID, ns); principalErr != nil {
		return trustrule.Rule{}, principalErr
	}

	n, err := s.namespaces.WritableHere(ctx, ns)
	if err != nil {
		return trustrule.Rule{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	check := s.issueCheck(ctx, caller, r.PrincipalID)
	w := trustrule.Write{Fence: n.Fence(), Entry: s.createEntry(e, &r), Check: check}
	if createErr := s.store.Create(ctx, r, w); createErr != nil {
		return trustrule.Rule{}, fmt.Errorf("create trust rule: %w", createErr)
	}

	return r, nil
}

// CheckIssuer returns trustrule.ErrIssuerRefused when issuer is an issuer of
// this installation: it is one of the installation URLs, or a URL under one
// of them, compared with the scheme and the host in lower case. So a token
// that this installation signs never becomes an access token of it. An
// issuer that is not a URL is no URL of this installation.
func (s *Service) CheckIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err == nil && s.ownsURL(u) {
		return fmt.Errorf("%w: %q", trustrule.ErrIssuerRefused, issuer)
	}

	return nil
}

// CheckOwnIssuer returns trustrule.ErrIssuerRefused when issuer is an issuer of
// this installation, by CheckIssuer or by the OwnIssuer of the config. When the
// OwnIssuer cannot answer, the issuer is refused: the check fails closed. A
// later exchange of a token calls it again, because a namespace can set an
// issuerURL after a rule exists.
//
// Defense in depth: the static check of CheckIssuer and the check of the
// issuer service stay both, so a missing issuer service never lets an issuer
// of the public URL through, and the lookup of the issuerURLs never depends on
// the form of the public URL.
func (s *Service) CheckOwnIssuer(ctx context.Context, issuer string) error {
	if err := s.CheckIssuer(issuer); err != nil {
		return err
	}

	if s.ownIssuer == nil {
		return nil
	}

	owns, err := s.ownIssuer.OwnsIssuer(ctx, issuer)
	if err != nil {
		return fmt.Errorf("%w: %q: the server cannot tell whether it signs for this issuer: %w",
			trustrule.ErrIssuerRefused, issuer, err)
	}

	if owns {
		return fmt.Errorf("%w: %q", trustrule.ErrIssuerRefused, issuer)
	}

	return nil
}

// Get returns the rule id of ns. An unknown namespace gives
// namespace.ErrNotFound.
func (s *Service) Get(ctx context.Context, ns namespace.Name, id trustrule.ID) (trustrule.Rule, error) {
	if _, err := s.namespaces.Get(ctx, ns); err != nil {
		return trustrule.Rule{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	r, err := s.store.Get(ctx, ns, id)
	if err != nil {
		return trustrule.Rule{}, fmt.Errorf("get trust rule: %w", err)
	}

	return r, nil
}

// List returns the rules of ns, ordered by name, then ID. An unknown
// namespace gives namespace.ErrNotFound, not an empty list.
func (s *Service) List(ctx context.Context, ns namespace.Name) ([]trustrule.Rule, error) {
	if _, err := s.namespaces.Get(ctx, ns); err != nil {
		return nil, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	rules, err := s.store.List(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("list trust rules: %w", err)
	}

	return rules, nil
}

// Delete removes the rule id of ns, with the audit entry template e. A
// delete only takes access away, so it needs no check on the principal of
// the rule. Like every rule change, it needs a fresh authentication: an
// access token only is refused before the store is reached. It returns
// identity.ErrDenied when the caller does not hold
// namespace:manage-trust-rules on ns. Any other error of the authorizer
// refuses the delete too. Both refusals come before any read.
func (s *Service) Delete(
	ctx context.Context, caller identity.Principal, e audit.Entry, ns namespace.Name, id trustrule.ID,
) error {
	if err := s.requireWriter(ctx, caller, e.JobID, ns); err != nil {
		return err
	}

	if err := id.Validate(); err != nil {
		return trustrule.ErrNotFound
	}

	n, err := s.namespaces.WritableHere(ctx, ns)
	if err != nil {
		return fmt.Errorf("read namespace %s: %w", ns, err)
	}

	if err := s.store.Delete(ctx, ns, id, n.Fence(), s.entry(e, ns, id, ActionDelete)); err != nil {
		return fmt.Errorf("delete trust rule: %w", err)
	}

	return nil
}

// checkPrincipal returns trustrule.ErrPrincipal when the principal id cannot
// be the principal of a rule of ns, and also trustrule.ErrCrossNamespace when
// the principal is a principal of another namespace.
//
// Defense in depth: the store checks the principal again in the transaction
// of the create. This check stays so that a disabled principal, which the
// store does not refuse, never gets a rule, and so that a refused principal
// costs no write.
func (s *Service) checkPrincipal(ctx context.Context, id string, ns namespace.Name) error {
	p, err := s.principals.GetPrincipal(ctx, id)
	if errors.Is(err, principal.ErrNotFound) {
		return fmt.Errorf("%w: no principal %q", trustrule.ErrPrincipal, id)
	}

	if err != nil {
		return fmt.Errorf("read principal %q: %w", id, err)
	}

	switch {
	case principal.IsHousekeepingPrincipal(p.ID, p.Subject, p.Source):
		// Defense in depth: a housekeeping principal belongs to no namespace,
		// so the namespace case below refuses it too, and the exchange
		// refuses it again. This case stays so that a changed row of a
		// restore never gets a rule.
		return fmt.Errorf("%w: principal %q: %w", trustrule.ErrPrincipal, id, principal.ErrHousekeepingPrincipal)
	case p.Kind != principal.KindService:
		return fmt.Errorf("%w: principal %q is a %s, not a service principal", trustrule.ErrPrincipal, id, p.Kind)
	case p.Namespace != ns:
		// A principal of another namespace names that namespace, so the
		// refusal carries the cross-namespace mark too: the caller asked
		// for a write outside the namespace of the path. A principal of
		// the installation (no namespace) is input that a rule of the
		// namespace cannot name, not a write of another namespace.
		if p.Namespace != "" {
			return fmt.Errorf("%w: %w: principal %q is a principal of the namespace %q, not of %q",
				trustrule.ErrPrincipal, trustrule.ErrCrossNamespace, id, p.Namespace, ns)
		}

		return fmt.Errorf("%w: principal %q is not a principal of the namespace %q", trustrule.ErrPrincipal, id, ns)
	case !p.DisabledAt.IsZero():
		return fmt.Errorf("%w: principal %q is disabled", trustrule.ErrPrincipal, id)
	default:
		return nil
	}
}

// authorizeCreate checks that caller may make a rule for the principal
// principalID: it holds principal:manage-tokens on the principal, and, when
// it holds that action on the installation only, the reach of the principal
// is inside its own reach. The right to make a rule is the right to make its
// tokens, so a create runs the same checks as a create of a token. The checks
// come before the read of the principal, so a caller that fails one never
// learns whether the ID names a principal, or its kind.
//
// A denial of the action returns ErrManageTokensDenied, and a check that
// cannot run returns ErrAccessUnchecked. The refusal of the reach check
// returns unwrapped, so that the adapter answers its text, as the token route
// does; a reach check that cannot run returns ErrReachUnchecked.
func (s *Service) authorizeCreate(ctx context.Context, caller identity.Principal, principalID string) error {
	obj, err := identity.ParsePrincipalObject(principalID)
	if err != nil {
		return fmt.Errorf("%w: %w", trustrule.ErrPrincipal, err)
	}

	if authzErr := s.authz.Authorize(ctx, caller, identity.ActionPrincipalManageTokens, obj); authzErr != nil {
		if errors.Is(authzErr, identity.ErrDenied) {
			return fmt.Errorf(
				"make a trust rule for principal %q: %w: %w",
				principalID,
				ErrManageTokensDenied,
				authzErr,
			)
		}

		return fmt.Errorf(
			"make a trust rule for principal %q: %w: %w",
			principalID,
			ErrAccessUnchecked,
			authzErr,
		)
	}

	return s.checkReach(ctx, caller, principalID)
}

// checkReach asks the reach port whether the reach of the caller holds every
// action of the reach of the principal of a new rule. Without it, a caller
// that holds principal:manage-tokens on the installation only makes a rule
// for a principal that reaches past it, and gets its tokens through the
// exchange, while the token route refuses them.
//
// The refusal of the port returns unwrapped when it names at least one
// missing action, so that the adapter answers its text. A missing port, and
// every other error of the port, return ErrReachUnchecked: the check could
// not run. The missing port also wraps identity.ErrDenied.
//
// The port also checks the protected groups of the principal for each
// caller, also a holder of the action on the principal alone: the author of
// a rule can act as its principal, so a rule is a credential issue.
//
// Defense in depth: the store runs the same checks again in the write
// transaction (issueCheck), and the create and the rotate paths of a token
// run the same compare, in package accesstoken. This check stays so that a
// refused caller costs no write and gets the refusal before the namespace
// read, and so that the rule path cannot get the tokens of a principal that
// the token path refuses.
func (s *Service) checkReach(ctx context.Context, caller identity.Principal, principalID string) error {
	// Defense in depth: NewService allows a missing Reach, for an
	// installation that keeps no token service. This check stays so that a
	// Service built any other way fails closed: without the port it
	// refuses every create.
	if s.reach == nil {
		return fmt.Errorf(
			"%w: %w: the server cannot check the reach of the principal of a trust rule",
			ErrReachUnchecked,
			identity.ErrDenied,
		)
	}

	err := s.reach.CheckReach(ctx, caller, principalID)
	if err == nil {
		return nil
	}

	if refused, ok := errors.AsType[access.ReachRefusal](err); ok && len(refused.MissingActions()) > 0 {
		return err
	}

	return fmt.Errorf("%w: %w", ErrReachUnchecked, err)
}

// issueCheck returns the check that the store runs in the write transaction
// of a rule for the principal principalID: the reach port repeats its
// decision with the reads of the transaction. Without the port the check
// refuses.
//
// Defense in depth: checkReach refuses a missing port before the write too.
// This check stays so that the store refuses a rule that a later change of
// a grant or a membership makes a credential issue that the caller cannot
// make.
func (s *Service) issueCheck(
	ctx context.Context,
	caller identity.Principal,
	principalID string,
) accesstoken.IssueCheck {
	if s.reach == nil {
		return func(context.Context, access.ReachReads) error {
			return fmt.Errorf(
				"%w: %w: the server cannot check the reach of the principal of a trust rule",
				ErrReachUnchecked,
				identity.ErrDenied,
			)
		}
	}

	check := s.reach.RuleIssueCheck(ctx, caller, principalID)
	if check == nil {
		return func(context.Context, access.ReachReads) error {
			return fmt.Errorf("%w: %w: no issue check", ErrReachUnchecked, identity.ErrDenied)
		}
	}

	return func(ctx context.Context, r access.ReachReads) error {
		err := check(ctx, r)
		if err == nil {
			return nil
		}

		if refused, ok := errors.AsType[access.ReachRefusal](err); ok && len(refused.MissingActions()) > 0 {
			return err
		}

		if errors.Is(err, identity.ErrDenied) && !errors.Is(err, accesstoken.ErrReachExceeded) {
			return fmt.Errorf("%w: %w", ErrManageTokensDenied, err)
		}

		return fmt.Errorf("%w: %w", ErrReachUnchecked, err)
	}
}

// ownsURL reports whether u is at or under one of the installation URLs.
func (s *Service) ownsURL(u *url.URL) bool {
	for _, own := range s.ownURLs {
		if !strings.EqualFold(u.Scheme, own.Scheme) || !strings.EqualFold(u.Host, own.Host) {
			continue
		}

		base := strings.TrimSuffix(own.Path, "/")
		if base == "" || u.Path == base || strings.HasPrefix(u.Path, base+"/") {
			return true
		}
	}

	return false
}

// entry completes the template e for one change of the rule id in ns.
func (s *Service) entry(e audit.Entry, ns namespace.Name, id trustrule.ID, action string) audit.Entry {
	e.At = s.now().UTC()
	e.Namespace = ns
	e.Action = action
	e.Object = identity.NamespaceObject(ns).String()
	e.ObjectID = string(id)
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess

	return e
}

// bundleEntry completes the template e for one change of the bundle id in
// ns.
func (s *Service) bundleEntry(e audit.Entry, ns namespace.Name, id trustrule.BundleID, action string) audit.Entry {
	e.At = s.now().UTC()
	e.Namespace = ns
	e.Action = action
	e.Object = identity.NamespaceObject(ns).String()
	e.ObjectID = string(id)
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess

	return e
}

// requireFresh runs guard for the session in ctx. Each caller passes the one
// guard of the service, so the rule writes and the bundle writes use the same
// policy. The guard asks for no step when its policy does not require one, and
// otherwise runs checkFresh, which reads the sign-in from ctx and needs no
// subject.
//
// The HTTP handler has no fresh check of its own, so this guard is the check of
// each write. It does not rely on the handler or on the store.
func requireFresh(ctx context.Context, guard freshstep.Guard) error {
	return guard.Require(ctx, "")
}

// checkFresh is the check of the fresh step guard. It returns nil when the
// request carries a fresh authentication inside the freshness window: a
// console session that signed in recently enough. A request with no console
// session, for example one with an access token only, gives
// ErrFreshRequired, and a session with an old sign-in gives ErrStaleToken.
// While built-in MFA is on, a sign-in whose factor does not count gives a
// *sessionauth.FactorStepError. Any other error fails closed, with
// ErrFreshUnchecked.
func (s *Service) checkFresh(ctx context.Context, _ string) error {
	in, ok := sessionauth.SignInFrom(ctx)
	if !ok || !sessionauth.FromSession(ctx) {
		return ErrFreshRequired
	}

	window := session.DefaultFreshAuth

	if s.sessions != nil {
		policy, err := s.sessions.Policy(ctx)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrFreshUnchecked, err)
		}

		window = policy.FreshAuth
	}

	if s.signInCheck != nil {
		err := s.signInCheck(ctx, in, window)
		if errors.Is(err, sessionauth.ErrSignInStale) {
			return ErrStaleToken
		}

		if _, ok := errors.AsType[*sessionauth.FactorStepError](err); ok || err == nil {
			return err
		}

		return fmt.Errorf("%w: %w", ErrFreshUnchecked, err)
	}

	// A sign-in after now has a negative age and is refused like an old one.
	if sessionauth.Fresh(s.now(), in.At, window) {
		return nil
	}

	return ErrStaleToken
}

// createEntry is the entry of the create of r, with a change for each field
// that decides which tokens the rule accepts: name, issuer, audience, key
// source, principal, SPIFFE ID pattern, bundle, conditions and static keys.
// The static keys can be long, so the entry records the SHA-256 hex digest
// of the keys, never the keys.
func (s *Service) createEntry(e audit.Entry, r *trustrule.Rule) audit.Entry {
	out := s.entry(e, r.Namespace, r.ID, ActionCreate)

	out.Changes = []audit.Change{
		{Key: "name", Old: nil, New: r.Name, Layer: "", TakesEffect: ""},
		{Key: "issuer", Old: nil, New: r.Issuer, Layer: "", TakesEffect: ""},
		{Key: "audience", Old: nil, New: r.Audience, Layer: "", TakesEffect: ""},
		{Key: "keySource", Old: nil, New: string(r.Keys), Layer: "", TakesEffect: ""},
		{Key: "principal", Old: nil, New: r.PrincipalID, Layer: "", TakesEffect: ""},
		{Key: "spiffePattern", Old: nil, New: r.SpiffeIDPattern, Layer: "", TakesEffect: ""},
		{Key: "bundle", Old: nil, New: r.Bundle, Layer: "", TakesEffect: ""},
		{Key: "conditions", Old: nil, New: formatConditions(r.Conditions), Layer: "", TakesEffect: ""},
		{Key: "staticKeys", Old: nil, New: staticKeysDigest(r.StaticKeys), Layer: "", TakesEffect: ""},
	}

	return out
}

// formatConditions returns the conditions as text: the claim with the quoted
// values of each condition, in claim order. Each value is quoted, so a value
// that holds the separator ", " still reads as one value.
func formatConditions(cs []trustrule.Condition) string {
	conds := make([]string, 0, len(cs))
	for _, c := range cs {
		quoted := make([]string, 0, len(c.Values))
		for _, v := range c.Values {
			quoted = append(quoted, strconv.Quote(v))
		}

		conds = append(conds, c.Claim+" in ["+strings.Join(quoted, ", ")+"]")
	}

	return strings.Join(conds, "; ")
}

// staticKeysDigest returns the SHA-256 hex digest of the static keys, so the
// audit entry names the key set without recording its text.
func staticKeysDigest(keys string) string {
	sum := sha256.Sum256([]byte(keys))

	return hex.EncodeToString(sum[:])
}
