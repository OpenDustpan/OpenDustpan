//go:build e2e

package e2e

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	registryapi "opendustpan.org/opendustpan/internal/api/registry"
	registryservice "opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// coverageRegistryService answers nothing. It exists only to build a Handler
// for its route table.
type coverageRegistryService struct{}

func (coverageRegistryService) ServableReleases(
	context.Context, namespace.Name, string, namespace.ID,
) ([]registry.Release, error) {
	return nil, registry.ErrNotFound
}

func (coverageRegistryService) ServableRelease(
	context.Context, namespace.Name, string, string, namespace.ID,
) (registry.Release, error) {
	return registry.Release{}, registry.ErrNotFound
}

func (coverageRegistryService) SigningKey(context.Context, registry.Release) (registry.TrustedKey, error) {
	return registry.TrustedKey{}, registry.ErrKeyNotFound
}

func (coverageRegistryService) OpenFile(
	context.Context, namespace.Name, string, string, string,
) (int64, io.ReadCloser, error) {
	return 0, nil, registry.ErrNotFound
}

func (coverageRegistryService) IndexedModuleReleases(
	context.Context, registry.Address, namespace.ID,
) ([]registry.Release, error) {
	return nil, registry.ErrNotFound
}

func (coverageRegistryService) ModuleRelease(
	context.Context, registry.Address, string, namespace.ID,
) (registry.Release, error) {
	return registry.Release{}, registry.ErrNotFound
}

func (coverageRegistryService) OpenModuleFile(
	context.Context, registry.Address, string, string,
) (int64, io.ReadCloser, error) {
	return 0, nil, registry.ErrNotFound
}

// coverageRegistryRoutes returns the route table of the registry API. The
// service is an empty shell: it exists only to build a Handler.
func coverageRegistryRoutes(tb testing.TB) []RouteRef {
	tb.Helper()

	store := struct{ registry.Store }{nil}
	keys := struct{ registry.KeyStore }{nil}
	verifier := struct {
		registry.SignatureVerifier
		registry.KeyInspector
	}{nil, nil}

	svc, err := registryservice.New(registryservice.Config{
		Store:                       store,
		Keys:                        keys,
		Verifier:                    verifier,
		Inspector:                   verifier,
		Blobs:                       struct{ blob.Store }{nil},
		Namespaces:                  coverageRegistryNamespaces{},
		Authorizer:                  coverageAuthorizer{},
		Audit:                       coverageAuditStore{},
		ServerAudit:                 coverageAuditStore{},
		DenialLimiter:               nil,
		Logger:                      slog.New(slog.DiscardHandler),
		OnAuditFailure:              func() {},
		Now:                         nil,
		MaxArchiveBytes:             0,
		MaxReleaseBytes:             0,
		MaxModuleArchiveBytes:       0,
		MaxPluginSpools:             0,
		MaxPluginSpoolsPerPrincipal: 0,
		PluginURLs:                  nil,
		Grants:                      nil,
		GrantNames:                  nil,
		Principals:                  nil,
		TempAdmins:                  nil,
	})
	if err != nil {
		tb.Fatalf("registry service: %v", err)
	}

	handler, err := registryapi.NewHandler(registryapi.Config{
		AddressGate:    nil,
		Service:        svc,
		Authenticator:  coverageAuthenticator{},
		Authorizer:     coverageAuthorizer{},
		Audit:          coverageAuditStore{},
		Namespaces:     coverageRegistryNamespaces{},
		NamespaceIDs:   coverageRegistryNamespaces{},
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		Idempotency:    nil,
		Grants:         nil,
		Logger:         slog.New(slog.DiscardHandler),
	})
	if err != nil {
		tb.Fatalf("registry handler: %v", err)
	}

	routes := handler.Routes()
	out := make([]RouteRef, 0, len(routes))

	for _, route := range routes {
		out = append(out, RouteRef{Method: route.Method, Path: route.Path})
	}

	return out
}

// coverageRegistryNamespaces holds no namespace.
type coverageRegistryNamespaces struct{}

func (coverageRegistryNamespaces) NamespaceByID(context.Context, namespace.ID) (namespace.Namespace, error) {
	return namespace.Namespace{}, namespace.ErrNotFound
}

func (coverageRegistryNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, namespace.ErrNotFound
}

// Get answers the namespace read of the refusal recorder. It finds no namespace.
func (coverageRegistryNamespaces) Get(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, namespace.ErrNotFound
}

// registryAllowEntries covers the routes of the registry API. No CLI calls
// them: a CI job or a client of the API does. The steps of TestRegistryTofuInit
// call each of them, and OpenTofu then installs what they published.
func registryAllowEntries() []AllowEntry {
	const limitsTest = "TestRegistryEffectiveLimits"
	const limitsWhy = "Client route: no CLI calls it. TestRegistryEffectiveLimits checks the bounds against refused publishes."
	const (
		base = "/api/dustpan/v1/namespaces/{namespace}/registry"
		test = "TestRegistryTofuInit"
		why  = "Client route: no CLI calls it. The steps of TestRegistryTofuInit call it, and OpenTofu installs what it published."

		moduleTest = "TestRegistryModuleTofuInit"
		moduleWhy  = "Client route: no CLI calls it. The steps of TestRegistryModuleTofuInit call it, and OpenTofu downloads what it published."

		protocol    = "/v1/providers/{namespace}/{type}"
		protocolWhy = "OpenTofu calls it on init, but only on the registry host. The steps of TestRegistryTofuInit run the real CLI against it."
	)

	return []AllowEntry{
		{Method: http.MethodPost, Path: base + "/uploads", CoveringTest: test, Reason: why},
		{Method: http.MethodPut, Path: base + "/providers/{name}/versions/{version}", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base + "/limits", CoveringTest: limitsTest, Reason: limitsWhy},
		{Method: http.MethodGet, Path: base + "/providers", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base + "/providers/{name}/versions", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base + "/providers/{name}/versions/{version}", CoveringTest: test, Reason: why},
		{
			Method:       http.MethodPut,
			Path:         base + "/modules/{name}/{system}/versions/{version}",
			CoveringTest: moduleTest,
			Reason:       moduleWhy,
		},
		{Method: http.MethodGet, Path: base + "/modules", CoveringTest: moduleTest, Reason: moduleWhy},
		{
			Method:       http.MethodGet,
			Path:         base + "/modules/{name}/{system}/versions",
			CoveringTest: moduleTest,
			Reason:       moduleWhy,
		},
		{
			Method:       http.MethodGet,
			Path:         base + "/modules/{name}/{system}/versions/{version}",
			CoveringTest: moduleTest,
			Reason:       moduleWhy,
		},
		{Method: http.MethodPost, Path: base + "/keys", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base + "/keys", CoveringTest: test, Reason: why},
		{Method: http.MethodDelete, Path: base + "/keys/{fingerprint}", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: protocol + "/versions", CoveringTest: test, Reason: protocolWhy},
		{
			Method:       http.MethodGet,
			Path:         protocol + "/{version}/download/{os}/{arch}",
			CoveringTest: test,
			Reason:       protocolWhy,
		},
		{Method: http.MethodGet, Path: protocol + "/{version}/files/{sha256}", CoveringTest: test, Reason: protocolWhy},
	}
}

func registryModuleProtocolEntries() []AllowEntry {
	const (
		moduleTest        = "TestRegistryModuleTofuInit"
		moduleProtocol    = "/v1/modules/{namespace}/{name}/{system}"
		moduleProtocolWhy = "OpenTofu calls it on init, but only on the registry host. The steps of TestRegistryModuleTofuInit run the real CLI against it."
	)
	return []AllowEntry{
		{
			Method:       http.MethodGet,
			Path:         moduleProtocol + "/versions",
			CoveringTest: moduleTest,
			Reason:       moduleProtocolWhy,
		},
		{
			Method:       http.MethodGet,
			Path:         moduleProtocol + "/{version}/download",
			CoveringTest: moduleTest,
			Reason:       moduleProtocolWhy,
		},
		{
			Method:       http.MethodGet,
			Path:         moduleProtocol + "/{version}/files/{sha256}",
			CoveringTest: moduleTest,
			Reason:       moduleProtocolWhy,
		},
	}
}

// registryPluginAllowEntries covers the routes of the private Pulumi plugin
// registry, and the signed plugin download. No CLI calls the first two: the
// steps of TestPulumiPlugin call each of them
// over HTTP with a personal access token, and check the stored archive bytes.
func registryPluginAllowEntries() []AllowEntry {
	const (
		base = "/api/dustpan/v1/namespaces/{namespace}/registry/plugins"
		test = "TestPulumiPlugin"
		why  = "Client route: no CLI calls it. The steps of TestPulumiPlugin call it over HTTP with a personal access token, and check the stored archive bytes."
	)

	return []AllowEntry{
		{Method: http.MethodPut, Path: base + "/{name}/versions/{version}", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base + "/{file}", CoveringTest: test, Reason: why},
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/plugin-downloads/{token}/{file}",
			CoveringTest: "TestPulumiPluginSignedURL",
			Reason: "The real Pulumi CLI calls it in TestPulumiPluginSignedURL, with the User-Agent of the Go HTTP " +
				"client, which the coverage check counts as a request of the harness. The step checks the 200 " +
				"answer and the installed plugin.",
		},
	}
}

// registryMirrorAllowEntries covers the routes of the provider network mirror.
func registryMirrorAllowEntries() []AllowEntry {
	const (
		test = "TestRegistryMirrorHTTP"
		base = "/v1/mirror/{hostname}/{namespace}/{type}"
		why  = "OpenTofu calls it for a network mirror, but its mirror path cannot hold a host with a port, and the test server has a port. The steps of TestRegistryMirrorHTTP send the requests that the CLI sends."
	)

	return []AllowEntry{
		{Method: http.MethodGet, Path: base + "/index.json", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: base + "/{file}", CoveringTest: test, Reason: why},
	}
}

// OpenTofu and Pulumi never administer releases. TestRegistryProviderLifecycle
// checks the operator calls over TLS and verifies each against the recorder.
func registryLifecycleAllowEntries() []AllowEntry {
	const (
		list = "/api/dustpan/v1/namespaces/{namespace}/registry/releases"
		item = list + "/{kind}/{name}/{version}"
		test = "TestRegistryProviderLifecycle"
		why  = "Operator route outside the OpenTofu and Pulumi protocols. The TLS test checks the state and download."
	)

	return []AllowEntry{
		{Method: http.MethodGet, Path: list, CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: item, CoveringTest: test, Reason: why},
		{Method: http.MethodPost, Path: item + "/deprecate", CoveringTest: test, Reason: why},
		{Method: http.MethodPost, Path: item + "/yank", CoveringTest: test, Reason: why},
		{Method: http.MethodPost, Path: item + "/revoke", CoveringTest: test, Reason: why},
	}
}

// CheckRegistryLifecycleCoverage requires a successful request for every
// release route covered outside the CLI matrix.
func CheckRegistryLifecycleCoverage(tb testing.TB, entries []Entry) {
	tb.Helper()

	for _, route := range registryLifecycleAllowEntries() {
		reached := false
		for i := range entries {
			e := &entries[i]
			if e.Status >= http.StatusOK && e.Status < http.StatusMultipleChoices &&
				e.Method == route.Method && matchPattern(route.Path, e.Path) {
				reached = true
				break
			}
		}
		if !reached {
			tb.Errorf("no successful request for %s %s", route.Method, route.Path)
		}
	}
}
