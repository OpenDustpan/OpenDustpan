// Package issuersvc is the OIDC issuer of the namespaces: the signing keys and
// their rotation, the discovery document and the JWKS, the settings, the copy
// check for a namespace with an issuerURL, and the one signer of the server
// (profile.Issuer).
//
// It is security code. A private key is sealed under the data key of the
// namespace scope "issuer", and only the signer opens it, in the memory of
// the instance, for at most one minute. Every sign checks the fence of the
// namespace, the state of the key, the audience and the lifetime itself.
package issuersvc

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/profile"
)

// ErrMissingDependency reports a Config without a required port.
var ErrMissingDependency = errors.New("missing dependency")

// scopeID is the ID of the secret scope of the signing keys of a namespace.
const scopeID = "issuer"

// keyCacheTime is how long the signer keeps an opened private key in memory.
const keyCacheTime = time.Minute

// Notifier appends the notices of the issuer. notify.Outbox meets it.
type Notifier interface {
	Append(ctx context.Context, fence namespace.Fence, ns []notify.Notification) error
}

// Config holds the dependencies of a Service. Notifier and HTTP are optional.
type Config struct {
	Store      profile.IssuerStore
	Namespaces namespace.Store
	Sealer     profile.Sealer
	Authorizer identity.Authorizer
	// Notifier receives issuer.key-next, issuer.key-revoked and
	// issuer.key-copy-missing. Nil sends no notice.
	Notifier Notifier
	// Fetcher makes the requests of the copy check. It must apply the egress
	// rules. Nil makes each copy check fail closed.
	Fetcher Fetcher
	// IssuerBaseURL and PublicURL give the issuer host. The issuer base URL
	// wins; when it is empty the public URL is used. Both empty: the server
	// issues no token.
	IssuerBaseURL string
	PublicURL     string
	Now           func() time.Time
	Log           *slog.Logger
}

// Service implements the use cases of the issuer, and profile.Issuer.
type Service struct {
	store      profile.IssuerStore
	namespaces namespace.Store
	sealer     profile.Sealer
	authz      identity.Authorizer
	notifier   Notifier
	fetcher    Fetcher
	issuerBase string
	publicURL  string
	now        func() time.Time
	log        *slog.Logger
	// freshGuard says if a change of the issuer settings needs a fresh
	// authentication. Its check returns profile.ErrFreshRequired, so a
	// refusal of the guard means that the change needs the check of the
	// caller.
	freshGuard freshstep.Guard
	// housekeeper is the service principal of the scheduled rotation and
	// copy check, and housekeeping takes the entry of its denial. With no
	// housekeeper, each scheduled run is refused.
	housekeeper  identity.Principal
	housekeeping audit.Store

	mu    sync.Mutex
	cache map[cacheKey]cachedKey
}

// options holds the values that the options of NewService set.
type options struct {
	freshPolicy  freshstep.Policy
	housekeeper  identity.Principal
	housekeeping audit.Store
}

// Option changes a Service that NewService makes.
type Option func(*options)

// WithFreshPolicy sets the policy that says if a change of the issuer
// settings needs a fresh authentication. With no policy, or a nil policy,
// each change needs the step.
func WithFreshPolicy(p freshstep.Policy) Option {
	return func(o *options) { o.freshPolicy = p }
}

// WithHousekeeping sets the service principal p that runs the scheduled
// rotation and copy check (RotateAll), and the audit store entries that
// takes the entry of a denial. A Service without it refuses each scheduled
// run: no schedule acts without a principal that holds a stored grant.
func WithHousekeeping(p identity.Principal, entries audit.Store) Option {
	return func(o *options) {
		o.housekeeper = p
		o.housekeeping = entries
	}
}

// refuseFresh is the check of the fresh step guard. The check of the caller
// needs the old and the next settings, so the guard only says that a step is
// needed.
func refuseFresh(context.Context, string) error {
	return profile.ErrFreshRequired
}

// optionsOf runs opts and returns their values.
func optionsOf(opts []Option) options {
	var noPrincipal identity.Principal

	o := options{freshPolicy: nil, housekeeper: noPrincipal, housekeeping: nil}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	return o
}

// newFreshGuard returns the fresh step guard of their policy.
// A nil policy requires a step (fail closed).
func newFreshGuard(o options) (freshstep.Guard, error) {
	policy := o.freshPolicy
	if policy == nil {
		policy = freshstep.PolicyFunc(nil)
	}

	guard, err := freshstep.NewGuard(policy, refuseFresh)
	if err != nil {
		return freshstep.Guard{}, fmt.Errorf("%w: fresh step guard: %w", ErrMissingDependency, err)
	}

	return guard, nil
}

var _ profile.Issuer = (*Service)(nil)

type cacheKey struct {
	ns namespace.Name
	id profile.KeyID
}

// cachedKey is a private key that the signer opened. sealed is the hash of
// the sealed bytes that it came from, so a changed row never uses a stale key.
type cachedKey struct {
	at     time.Time
	key    *rsa.PrivateKey
	sealed [sha256.Size]byte
}

// NewService returns a Service. It returns ErrMissingDependency when a
// required port is missing.
func NewService(cfg Config, opts ...Option) (*Service, error) {
	if cfg.Store == nil || cfg.Namespaces == nil || cfg.Sealer == nil || cfg.Authorizer == nil {
		return nil, fmt.Errorf("%w: store, namespaces, sealer and authorizer", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	// Defense in depth: NewServer checks the issuer base URL too. This check
	// stays so that a caller of the service cannot give it a value that the
	// server would refuse at start. The value becomes the iss of each
	// namespace with no issuerURL, and a cloud trusts that address for good.
	if err := profile.CheckIssuerBaseURL(cfg.IssuerBaseURL); err != nil {
		return nil, fmt.Errorf("issuer base URL: %w", err)
	}

	publicURL, err := checkPublicURL(cfg.PublicURL)
	if err != nil {
		return nil, err
	}

	o := optionsOf(opts)

	guard, err := newFreshGuard(o)
	if err != nil {
		return nil, err
	}

	s := &Service{
		store: cfg.Store, namespaces: cfg.Namespaces, sealer: cfg.Sealer, authz: cfg.Authorizer,
		notifier: cfg.Notifier, fetcher: cfg.Fetcher, issuerBase: cfg.IssuerBaseURL,
		publicURL: publicURL, now: now, log: log, freshGuard: guard,
		housekeeper: o.housekeeper, housekeeping: o.housekeeping,
		mu: sync.Mutex{}, cache: map[cacheKey]cachedKey{},
	}

	return s, nil
}

// checkPublicURL trims raw as the server does for its public URL and checks
// that it is an absolute http or https URL with a host, no user information,
// no query and no fragment. It returns the value without a trailing slash. An
// empty value is valid: the issuer then has no host of its own.
func checkPublicURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", nil
	}

	u, err := url.Parse(trimmed)
	if err != nil || !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(trimmed, "#") {
		return "", fmt.Errorf("%w: public URL: use an absolute http or https URL with a host, "+
			"no user information, no query and no fragment", profile.ErrInvalid)
	}

	return trimmed, nil
}

// OwnsIssuer reports whether iss is an issuer of this installation: the
// public URL or a URL under it, the issuer base URL or a URL under it, or the
// issuerURL of any namespace. It is the one check for all of them. A token
// with such an iss is a token that this installation signs, so it must never
// authenticate to this installation as a workload: a trust rule for it is
// refused when it is made, and again when a token is exchanged, because a
// namespace can set an issuerURL after a rule exists.
//
// The comparison ignores the case of the scheme and the host, a trailing dot
// of the host, the default port, user information and a trailing slash. It
// fails closed: when the list of the issuerURLs cannot be read, the error
// comes back and the caller must refuse.
func (s *Service) OwnsIssuer(ctx context.Context, iss string) (bool, error) {
	if s.ownsHost(iss) {
		return true, nil
	}

	urls, err := s.store.IssuerURLs(ctx)
	if err != nil {
		return false, fmt.Errorf("read the issuer URLs of the namespaces: %w", err)
	}

	for _, u := range urls {
		if profile.SameIssuer(u, iss) {
			return true, nil
		}
	}

	return false, nil
}

// ownsHost reports whether iss is at or under the public URL or the issuer
// base URL.
func (s *Service) ownsHost(iss string) bool {
	for _, base := range s.ownURLs() {
		if profile.IssuerAtOrUnder(base, iss) {
			return true
		}
	}

	return false
}

// ownURLs returns the URLs that name this server: the public URL and the issuer
// base URL. An audience at one of their hosts is refused.
func (s *Service) ownURLs() []string {
	return []string{s.publicURL, s.issuerBase}
}

// host returns the issuer host: the issuer base URL, else the public URL.
func (s *Service) host() (string, error) {
	switch {
	case s.issuerBase != "":
		return s.issuerBase, nil
	case s.publicURL != "":
		return s.publicURL, nil
	default:
		return "", fmt.Errorf("%w", profile.ErrIssuerNotConfigured)
	}
}

// issuerURL returns the issuer URL of namespace ns with settings set: its
// issuerURL, else the host and the path with the stable ID.
func (s *Service) issuerURL(ns *namespace.Namespace, set *profile.IssuerSettings) (string, error) {
	if set.IssuerURL != "" {
		return set.IssuerURL, nil
	}

	host, err := s.host()
	if err != nil {
		return "", err
	}

	return host + "/oidc/" + ns.ID.String(), nil
}

// Actor is the caller of a use case.
type Actor = profile.Actor

func (s *Service) require(ctx context.Context, a *Actor, ns namespace.Name, action identity.Action) error {
	if err := s.authz.Authorize(ctx, a.Principal, action, identity.NamespaceObject(ns)); err != nil {
		return fmt.Errorf("authorize %s: %w", action, err)
	}

	return nil
}
