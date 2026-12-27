package dustpan

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	registryapi "opendustpan.org/opendustpan/internal/api/registry"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/registry/pgpverify"
)

// WithRegistry sets the stores of the private registry: the releases and the
// trusted signing keys. With them, and with a blob store, the server serves the
// registry API under /api/dustpan/v1/namespaces/{namespace}/registry. With a
// public URL too, it serves the provider registry protocol of OpenTofu under
// /v1/providers/ and the module registry protocol under /v1/modules/, and
// advertises them as providers.v1 and modules.v1 in service discovery. These
// protocols need the session key ring and the store of WithIssuerStore, which
// finds the namespace of an address that holds a namespace ID. Without one of
// them the server does not start.
// Without them the server serves no registry route.
func WithRegistry(releases registry.Store, keys registry.KeyStore) Option {
	return func(o *settings) {
		if o.registry == nil {
			o.registry = &registrySettings{releases: nil, keys: nil}
		}

		o.registry.releases, o.registry.keys = releases, keys
	}
}

// registrySettings holds the options of the private registry.
type registrySettings struct {
	releases registry.Store
	keys     registry.KeyStore
}

// checkPluginSpools refuses a negative bound of the plugin spools.
func checkPluginSpools(cfg *settings) error {
	// Defense in depth: the start check of the binary and service.New refuse a
	// negative bound too. This check stays so that a program that embeds the
	// server gets an error that names the option, also with no registry store.
	if cfg.maxPluginSpools < 0 {
		return fmt.Errorf("%w: WithMaxPluginSpools needs 0 or more, got %d", ErrInvalidOption, cfg.maxPluginSpools)
	}

	if cfg.maxPluginSpoolsPerPrincipal < 0 {
		return fmt.Errorf(
			"%w: WithMaxPluginSpoolsPerPrincipal needs 0 or more, got %d",
			ErrInvalidOption,
			cfg.maxPluginSpoolsPerPrincipal,
		)
	}

	return nil
}

// newRegistryService builds the registry service, or returns nil when no
// registry store is set. onFailure counts a refused publish whose audit entry
// could not be written. grants selects the log of a refusal and names the grants
// in the entries of the signed plugin URLs.
func newRegistryService(
	cfg *settings, grants grantHolders, ring *sessionkeysvc.Ring, onFailure func(),
) (*service.Service, error) {
	if err := checkPluginSpools(cfg); err != nil {
		return nil, err
	}

	if cfg.registry == nil || cfg.registry.releases == nil || cfg.registry.keys == nil {
		return nil, nil //nolint:nilnil // No registry: no registry store is set.
	}

	if cfg.blobStore == nil {
		return nil, fmt.Errorf("the registry needs a blob store: %w", ErrMissingOption)
	}

	verifier := pgpverify.Verifier{Now: nil}

	signer, err := pluginSignerOf(cfg, ring)
	if err != nil {
		return nil, err
	}

	entries, ok := cfg.namespaceStore.(audit.Store)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no audit entries: %w", ErrMissingOption)
	}

	// Defense in depth: service.New refuses a config with no installation audit
	// store, and NewServer checks the store at the start. This check stays so
	// that the registry is never built over a store that cannot keep the entries
	// of the installation scope, with an error that names the option. It does
	// not rely on service.New or on the start check.
	serverEntries, ok := cfg.namespaceStore.(audit.ServerStore)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no installation audit entries: %w", ErrMissingOption)
	}

	// A nil *access.Authorizer must not become a non-nil interface.
	var namer service.GrantNamer
	if grants.access != nil {
		namer = grants.access.Authorizer()
	}

	config := service.Config{
		Store:                       cfg.registry.releases,
		Keys:                        cfg.registry.keys,
		Verifier:                    verifier,
		Inspector:                   verifier,
		Blobs:                       cfg.blobStore,
		Namespaces:                  cfg.namespaceStore,
		Authorizer:                  cfg.authorizer,
		Grants:                      grants,
		GrantNames:                  namer,
		Audit:                       entries,
		ServerAudit:                 serverEntries,
		DenialLimiter:               cfg.denialLimiter,
		Logger:                      cfg.logger,
		OnAuditFailure:              onFailure,
		Now:                         cfg.now,
		MaxArchiveBytes:             0,
		MaxReleaseBytes:             0,
		MaxModuleArchiveBytes:       0,
		MaxPluginSpools:             cfg.maxPluginSpools,
		MaxPluginSpoolsPerPrincipal: cfg.maxPluginSpoolsPerPrincipal,
		PluginURLs:                  signer,
		// bindPluginIssuers sets these two.
		Principals: nil,
		TempAdmins: nil,
	}
	bindPluginIssuers(cfg, &config)

	svc, err := service.New(config)
	if err != nil {
		return nil, fmt.Errorf("registry service: %w", err)
	}

	return svc, nil
}

// grantHolders tells whether a caller holds a grant that applies to a
// namespace. A server that keeps no grants gives no holder for any caller.
type grantHolders struct{ access *access.Service }

// HoldsGrantIn implements refusal.GrantHolders.
func (g grantHolders) HoldsGrantIn(ctx context.Context, p identity.Principal, ns namespace.Name) (bool, error) {
	if g.access == nil {
		return false, nil
	}

	held, err := g.access.Authorizer().HoldsGrantIn(ctx, p, ns)
	if err != nil {
		return false, fmt.Errorf("read the grants of the caller: %w", err)
	}

	return held, nil
}

// newRegistryHandler builds the registry API, or returns nil when no registry
// store is set.
func newRegistryHandler(
	svc services, cfg *settings, ring *sessionkeysvc.Ring, onFailure func(),
) (http.Handler, error) {
	grants := grantHolders{access: svc.access}

	regSvc, err := newRegistryService(cfg, grants, ring, onFailure)
	if err != nil || regSvc == nil {
		return nil, err
	}

	entries, ok := cfg.namespaceStore.(audit.Store)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no audit entries: %w", ErrMissingOption)
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return nil, err
	}

	handler, err := registryapi.NewHandler(registryapi.Config{
		AddressGate: routeAddressGate(cfg),
		Service:     regSvc, Authenticator: cfg.authenticator, Authorizer: cfg.authorizer,
		Grants: grants,
		Audit:  entries, Namespaces: svc.namespaces, NamespaceIDs: cfg.issuerStore,
		OnAuditFailure: onFailure, DenialLimiter: cfg.denialLimiter, Sessions: cfg.sessionCookies,
		Idempotency: idem, Logger: cfg.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("registry api: %w", err)
	}

	return handler, nil
}

// errRegistryURL reports a public URL that the registry cannot take a host from.
var errRegistryURL = errors.New("the public URL has no host")

// errRegistryNoSessionKeys reports a registry store with no session key ring:
// the file URLs need a purpose key of the ring.
var errRegistryNoSessionKeys = errors.New("the registry protocol needs the session key ring of the store")

// newRegistryProtocol returns the settings of the provider registry protocol of
// OpenTofu for the TFE-compatible adapter. It returns the zero value, which
// serves no registry route, when no registry store is set or no public URL is
// set: the host check compares each request with the host of the public URL, so
// without one every request would fail. The file URLs are signed with a
// purpose key of ring, so each instance of the installation verifies them.
func newRegistryProtocol(
	cfg *settings, grants grantHolders, publicURL string, ring *sessionkeysvc.Ring, onFailure func(),
) (*tfe.RegistryConfig, error) {
	regSvc, err := newRegistryService(cfg, grants, nil, onFailure)
	if err != nil || regSvc == nil || publicURL == "" {
		return nil, err
	}

	u, err := url.Parse(publicURL)
	if err != nil || u.Host == "" {
		return nil, errRegistryURL
	}

	// Fail closed: with no ring the server cannot sign a file URL that each
	// instance verifies, so it does not start.
	if ring == nil {
		return nil, fmt.Errorf("%w: %w", errRegistryNoSessionKeys, ErrMissingOption)
	}

	// Fail closed: without the store that finds a namespace by its ID, an
	// address with an ID cannot be served, so the server does not start.
	if cfg.issuerStore == nil {
		return nil, fmt.Errorf(
			"the registry needs the issuer store to find a namespace by its ID: %w",
			ErrMissingOption,
		)
	}

	port := "443"
	if u.Scheme == "http" {
		port = "80"
	}

	return &tfe.RegistryConfig{
		Service:     regSvc,
		Namespaces:  cfg.issuerStore,
		Grants:      grants,
		Host:        strings.ToLower(u.Host),
		DefaultPort: port,
		URLKeys:     ring.PurposeKeys(),
		Now:         cfg.now,
	}, nil
}

// bindPluginIssuers sets the readers of the records of the principals that a
// plugin download URL is bound to. pluginSignerOf returns no signer when the
// store keeps no principals. A store that keeps no temporary administrators
// gives no reader of them: there is no end to check.
func bindPluginIssuers(cfg *settings, config *service.Config) {
	principals, ok := cfg.namespaceStore.(principal.Store)
	if !ok {
		return
	}

	config.Principals = principals

	if tempAdmins, keeps := cfg.namespaceStore.(service.TempAdminReader); keeps {
		config.TempAdmins = tempAdmins
	}
}

// pluginSignerOf returns the signer of the plugin download URLs over the
// purpose keys of ring. With no ring it returns no signer: the lookup and the
// signed download then answer 503. A ring whose versions retire before a URL
// ends stops the start.
//
// A URL is bound to the ID of the principal record of its issuer. A store with
// no principals has no such ID, so it gets no signer either.
func pluginSignerOf(cfg *settings, ring *sessionkeysvc.Ring) (*pluginurl.Signer, error) {
	var none *pluginurl.Signer

	if _, ok := cfg.namespaceStore.(principal.Store); !ok || ring == nil {
		return none, nil
	}

	now := cfg.now
	if now == nil {
		now = time.Now
	}

	signer, err := pluginurl.NewSigner(ring.PurposeKeys(), now)
	if err != nil {
		return nil, fmt.Errorf("plugin download URLs: %w", err)
	}

	return signer, nil
}
