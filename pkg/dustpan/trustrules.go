package dustpan

import (
	"context"
	"crypto/x509"
	"fmt"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/trustrules"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/trustkeys"
	"opendustpan.org/opendustpan/internal/trustrulesvc"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// trustRuleSettings holds the settings of the trust rules: the store, and
// the egress settings of the reads of the keys of an issuer.
type trustRuleSettings struct {
	store trustrule.Store
	cas   *x509.CertPool
	// loopback lets a read of keys reach the loopback interface, for the
	// tests of the server with a fake issuer on the local host.
	loopback bool
}

// WithTrustRules sets the store of the workload trust rules. With it, the
// server serves the trust rules under
// /api/dustpan/v1/namespaces/{namespace}/trust-rules. Without it, the server
// serves no route of the trust rules. The namespace store must keep the
// principals.
func WithTrustRules(st trustrule.Store) Option {
	return func(o *settings) { o.trustRules.store = st }
}

// WithTrustRuleKeysLoopbackForTests lets the reads of the keys of an issuer
// reach the loopback interface, so that a test can run a fake issuer on the
// local host. A server in production does not set it: no flag or
// environment variable reaches it.
func WithTrustRuleKeysLoopbackForTests() Option {
	return func(o *settings) { o.trustRules.loopback = true }
}

// WithTrustRuleKeysRootCAs sets the root certificates that the reads of the
// keys of an issuer trust. Nil, the default, uses the roots of the system.
func WithTrustRuleKeysRootCAs(pool *x509.CertPool) Option {
	return func(o *settings) { o.trustRules.cas = pool }
}

// trustRuleEgress returns the egress rules of the reads of the keys of an
// issuer.
func trustRuleEgress(cfg *settings) egress.Rules {
	return egress.Rules{Allow: nil, LoopbackForTests: cfg.trustRules.loopback}
}

// trustWriteAuthorizer records the namespace refusal even for a caller
// outside HTTP. The handler records principal and reach refusals separately.
type trustWriteAuthorizer struct {
	identity.Authorizer

	recorder *refusal.Recorder
}

func (a trustWriteAuthorizer) Authorize(
	ctx context.Context, caller identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == identity.ActionNamespaceManageTrustRules {
		return a.recorder.Authorize(ctx, nil, caller, action, obj)
	}

	return a.Authorizer.Authorize(ctx, caller, action, obj)
}

// newTrustRuleService builds the trust rule service. When the server has an
// issuer, the service asks it whether an issuer URL is one that this
// installation signs for itself, so a rule never trusts the issuer of the
// server.
func newTrustRuleService(
	svc services, cfg *settings, policies *session.Policies, onFailure func(),
) (*trustrulesvc.Service, error) {
	principals, ok := cfg.namespaceStore.(trustrulesvc.Principals)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no principals for the trust rules: %w", ErrMissingOption)
	}

	// A nil *issuersvc.Service must not become a non-nil interface.
	var own trustrulesvc.OwnIssuer
	if svc.issuer != nil {
		own = svc.issuer
	}

	// The reach compare of a rule is the one of a token: the service of the
	// access tokens. A nil *accesstoken.Service must not become a non-nil
	// interface, and a store that keeps no tokens refuses every create.
	var reach trustrulesvc.Reach
	if svc.tokens != nil {
		reach = svc.tokens
	}

	rules := trustRuleEgress(cfg)

	// A nil store or a nil *session.Policies must not become a non-nil
	// interface. A store that keeps no bundles refuses each bundle write.
	var bundles trustrule.BundleStore
	if b, isBundles := cfg.trustRules.store.(trustrule.BundleStore); isBundles {
		bundles = b
	}

	var sessionPolicy trustrulesvc.SessionPolicy
	if policies != nil {
		sessionPolicy = policies
	}

	if cfg.authorizer == nil {
		return nil, fmt.Errorf("%w: trust rule authorizer", trustrule.ErrMissingDependency)
	}

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}
	recorder, err := refusal.New(cfg.authorizer, entries, svc.namespaces, cfg.logger, onFailure)
	if err != nil {
		return nil, fmt.Errorf("trust write recorder: %w", err)
	}
	authz := trustWriteAuthorizer{
		Authorizer: cfg.authorizer, recorder: recorder.WithLimiter(cfg.denialLimiter).WithSurface("trustrules"),
	}

	ruleSvc, err := trustrulesvc.NewService(trustrulesvc.Config{
		Bundles: bundles, Sessions: sessionPolicy,
		Store: cfg.trustRules.store, Namespaces: svc.namespaces, Principals: principals, Authorizer: authz,
		Reach:            reach,
		InstallationURLs: []string{cfg.publicURL}, OwnIssuer: own,
		CheckURL: func(raw string) error { return rules.CheckURL(raw, egress.HTTPSOnly) },
		Now:      cfg.now,
	}, trustrulesvc.WithFreshPolicy(freshPolicyOf(cfg)), trustRuleSignInCheck(cfg))
	if err != nil {
		return nil, fmt.Errorf("trust rule service: %w", err)
	}

	return ruleSvc, nil
}

// trustRuleSignInCheck gives the trust rule service the session check of the
// server, which holds the rule of built-in MFA. It reads the check at each
// write, because the server can set it after it builds the service. A server
// with no console sign-in has no session, so the step is refused.
func trustRuleSignInCheck(cfg *settings) trustrulesvc.Option {
	return trustrulesvc.WithSignInCheck(
		func(ctx context.Context, in sessionauth.SignIn, window time.Duration) error {
			if cfg.sessionCookies == nil {
				return trustrulesvc.ErrFreshRequired
			}

			return cfg.sessionCookies.CheckSignIn(ctx, in, window)
		},
	)
}

// newTrustRuleHandler builds the trust rule API. The caller builds it only
// when the server has a trust rule store.
func newTrustRuleHandler(
	svc services, cfg *settings, onFailure func(), policies *session.Policies,
) (http.Handler, error) {
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	ruleSvc, err := newTrustRuleService(svc, cfg, policies, onFailure)
	if err != nil {
		return nil, err
	}

	// The server serves the exchange only when it keeps access tokens and
	// the trust rule store keeps the exchanges.
	var exchanger *trustrulesvc.Exchanger

	if exchanges, ok := cfg.trustRules.store.(trustrule.ExchangeStore); ok && svc.tokens != nil {
		exchanger, err = newExchanger(svc, cfg, exchanges)
		if err != nil {
			return nil, err
		}
	}

	mtls, mtlsGuard, err := newMtlsExchange(svc, cfg, exchanger)
	if err != nil {
		return nil, err
	}

	handler, err := trustrules.NewHandler(trustrules.Config{
		AddressGate:    routeAddressGate(cfg),
		MtlsExchanger:  mtls,
		MtlsGuard:      mtlsGuard,
		OnMtlsRefused:  mtlsRefusedHook(cfg.observed),
		Namespaces:     svc.namespaces,
		Rules:          ruleSvc,
		Exchanger:      exchanger,
		Authenticator:  cfg.authenticator,
		Authorizer:     cfg.authorizer,
		Audit:          neutralAudit,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
		Sessions:       cfg.sessionCookies,
		Logger:         cfg.logger,
		Now:            cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("trust rule api: %w", err)
	}

	return handler, nil
}

// newExchanger builds the token exchange over the exchange store exchanges.
// The keys of a discovery rule come through the egress rules of the trust
// rules. The exchange asks the issuer of the server, when it has one,
// whether the issuer of a rule is an issuer of this installation.
func newExchanger(svc services, cfg *settings, exchanges trustrule.ExchangeStore) (*trustrulesvc.Exchanger, error) {
	principals, ok := cfg.namespaceStore.(trustrulesvc.Principals)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no principals for the token exchange: %w", ErrMissingOption)
	}

	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	serverAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return nil, err
	}

	// A nil *issuersvc.Service must not become a non-nil interface.
	var own trustrulesvc.OwnIssuer
	if svc.issuer != nil {
		own = svc.issuer
	}

	keys := trustkeys.New(
		trustkeys.Config{TLS: cfg.tlsPolicy, Rules: trustRuleEgress(cfg), RootCAs: cfg.trustRules.cas, Now: cfg.now},
	)

	x, err := trustrulesvc.NewExchanger(trustrulesvc.ExchangeConfig{
		Rules: cfg.trustRules.store, Exchanges: exchanges, Namespaces: svc.namespaces, Principals: principals,
		Tokens: svc.tokens, Audit: neutralAudit, ServerAudit: serverAudit, Refusals: nil, Keys: keys,
		InstallationURLs: []string{cfg.publicURL}, OwnIssuer: own, Now: cfg.now, Log: cfg.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("token exchange: %w", err)
	}

	return x, nil
}

// The limits of the exchange of a client certificate. The call has an empty
// body, so the body cap is small. The limits are per client address and for
// all addresses together, in one window.
const (
	mtlsMaxBodyBytes = 1024
	mtlsKeyLimit     = 30
	mtlsGlobalLimit  = 600
	mtlsWindow       = time.Minute
	mtlsMaxKeys      = 4096
)

// newMtlsExchange builds the exchange of a client certificate and its guard.
// It returns nil for both when the server has no token exchange or its store
// keeps no trust bundles. The server has no source of revocation data, so
// the exchange refuses every certificate with the code
// mtls.revocation-unknown, until an operator source exists.
func newMtlsExchange(
	svc services, cfg *settings, exchanger *trustrulesvc.Exchanger,
) (*trustrulesvc.MtlsExchanger, *trustrulesvc.MtlsGuard, error) {
	bundles, hasBundles := cfg.trustRules.store.(trustrule.BundleStore)
	exchanges, hasExchanges := cfg.trustRules.store.(trustrule.ExchangeStore)
	principals, hasPrincipals := cfg.namespaceStore.(trustrulesvc.Principals)

	if exchanger == nil || svc.tokens == nil || !hasBundles || !hasExchanges || !hasPrincipals {
		return nil, nil, nil
	}

	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, nil, err
	}

	serverAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return nil, nil, err
	}

	x, err := trustrulesvc.NewMtlsExchanger(trustrulesvc.MtlsConfig{
		Rules: cfg.trustRules.store, Exchanges: exchanges, Bundles: bundles, Namespaces: svc.namespaces,
		Principals: principals, Tokens: svc.tokens, Audit: neutralAudit, ServerAudit: serverAudit,
		Refusals: nil, Revocation: nil, Now: cfg.now, Log: cfg.logger,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("mTLS exchange: %w", err)
	}

	guard, err := trustrulesvc.NewMtlsGuard(trustrulesvc.MtlsGuardConfig{
		MaxBodyBytes: mtlsMaxBodyBytes, Limit: mtlsKeyLimit, GlobalLimit: mtlsGlobalLimit,
		Window: mtlsWindow, MaxKeys: mtlsMaxKeys, Now: cfg.now,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("mTLS exchange guard: %w", err)
	}

	return x, guard, nil
}

// mtlsRefusedHook returns the function that counts a refused mTLS exchange
// call in the server metrics, or nil when the server has none.
func mtlsRefusedHook(observed *metrics.ServerMetrics) func(string) {
	if observed == nil {
		return nil
	}

	return observed.IncMtlsRefused
}
