package pulumi

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// pluginDownloadsPath is the path of the signed plugin download route of the
// tool-neutral API. The signed URL is this path, the token and, from the
// Pulumi CLI, the archive name.
const pluginDownloadsPath = "/api/dustpan/v1/plugin-downloads/"

// registrySourcePrivate is the only source of a package that the server
// serves: a plugin that a namespace published.
const registrySourcePrivate = "private"

// maxVersionBytes bounds the version of a lookup.
const maxVersionBytes = 64

// pluginNameRE is the allowlist of a plugin name: lowercase letters, digits
// and single dashes, at most 64 characters.
var pluginNameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// RegistryLookup resolves a plugin version and signs the download URL of its
// archives. The registry service implements it.
type RegistryLookup interface {
	// ResolvePluginPackage returns the selected version and its signed URL.
	// It returns registry.ErrNotFound for each request that names nothing the
	// caller may read, service.ErrNoSigner when the server has no session key
	// ring, and an error that wraps pluginurl.ErrUnavailable when the ring
	// cannot sign now.
	ResolvePluginPackage(
		ctx context.Context, c *service.Caller, req service.PluginPackageRequest,
	) (service.PluginPackage, error)
}

// packageMetadata is the answer of the registry lookup, in the shape that the
// Pulumi CLI reads.
//
// Contract: never remove or rename these fields.
type packageMetadata struct {
	Name                       string `json:"name"`
	Publisher                  string `json:"publisher"`
	Source                     string `json:"source"`
	Version                    string `json:"version"`
	IsFeatured                 bool   `json:"isFeatured"`
	PackageStatus              string `json:"packageStatus"`
	ReadmeURL                  string `json:"readmeURL"`
	SchemaURL                  string `json:"schemaURL"`
	PluginDownloadURL          string `json:"pluginDownloadURL"`
	PluginDownloadURLExpiresAt string `json:"pluginDownloadURLExpiresAt"`
	CreatedAt                  string `json:"createdAt"`
	Visibility                 string `json:"visibility"`
}

// registryRoutes returns the registry lookup route of the Pulumi CLI. With no
// registry lookup the server serves no route.
func (h *Handler) registryRoutes() []Route {
	if h.registry == nil {
		return nil
	}

	return []Route{
		{
			Method: http.MethodGet,
			Path:   "/api/registry/packages/{source}/{publisher}/{name}/versions/{version}",
			// Each signed-in principal passes the gate caller:read. The registry
			// service then authorizes registry:read on the namespace of the
			// publisher before it signs a URL, and answers 404 without it.
			Scope:   ScopeAuthorized,
			Actions: []identity.Action{identity.ActionCallerRead},
			Resolve: resolveCurrentUser,
			Serve:   h.registryPackage,
			Lease:   nil,
		},
	}
}

// packageRequestOf checks the path of a registry lookup with its allowlists.
// It reports false for a source other than "private", a publisher that is not
// a namespace name, a plugin name outside its rule and a version that is not
// "latest" or a version with no build part.
func packageRequestOf(r *http.Request) (service.PluginPackageRequest, bool) {
	req := service.PluginPackageRequest{
		Namespace: namespace.Name(r.PathValue("publisher")), Name: r.PathValue("name"),
		Version: r.PathValue("version"),
	}

	if r.PathValue("source") != registrySourcePrivate {
		return req, false
	}

	if _, err := namespace.ParseName(req.Namespace.String()); err != nil {
		return req, false
	}

	// The registry serves an address in its safe subset only: lowercase
	// letters, digits and single dashes in the namespace and in the name.
	addr := registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""}
	if addr.Validate() != nil || len(req.Name) > maxVersionBytes || !pluginNameRE.MatchString(req.Name) {
		return req, false
	}

	if len(req.Version) > maxVersionBytes ||
		(req.Version != service.LatestVersion && registry.ValidateVersion(req.Version) != nil) {
		return req, false
	}

	return req, true
}

// registryPackage serves
// GET /api/registry/packages/{source}/{publisher}/{name}/versions/{version}.
func (h *Handler) registryPackage(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	// Defense in depth: the route authenticates the request before the handler
	// runs. This check stays so that a route that lost its check cannot sign a
	// URL for nobody. It does not rely on the route or on the service.
	if p.Subject == "" {
		h.writeFailure(ctx, w, coded(http.StatusUnauthorized, "unauthorized", errcode.AuthUnauthenticated))

		return
	}

	w.Header().Set("Cache-Control", "no-store")

	req, ok := packageRequestOf(r)
	if !ok {
		// The answer is the answer of an unknown plugin, so it tells nothing
		// about what exists. The text holds no value of the request.
		h.writeFailure(ctx, w, coded(http.StatusNotFound, "plugin not found", errcode.RegistryNotFound))

		return
	}

	pkg, err := h.registry.ResolvePluginPackage(ctx, registryCaller(r, p), req)
	if err != nil {
		h.writeFailure(ctx, w, registryFailure(req, err))

		return
	}

	base := strings.TrimSuffix(h.baseURL.BaseURL(r), "/")

	h.writeJSON(ctx, w, http.StatusOK, packageMetadata{
		Name: pkg.Name, Publisher: pkg.Namespace.String(), Source: registrySourcePrivate, Version: pkg.Version,
		IsFeatured: false, PackageStatus: "ga", ReadmeURL: "", SchemaURL: "",
		PluginDownloadURL:          base + pluginDownloadsPath + pkg.URL.Token,
		PluginDownloadURLExpiresAt: pkg.URL.ExpiresAt.UTC().Format(time.RFC3339),
		CreatedAt:                  pkg.PublishedAt.UTC().Format(time.RFC3339),
		Visibility:                 "private",
	})
}

// registryFailure returns the answer of a refused lookup. The text names only
// values that passed their allowlists.
func registryFailure(req service.PluginPackageRequest, err error) failure {
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return coded(http.StatusNotFound,
			"plugin "+req.Namespace.String()+"/"+req.Name+" version "+req.Version+" not found",
			errcode.RegistryNotFound)
	case errors.Is(err, service.ErrNoSigner), errors.Is(err, pluginurl.ErrUnavailable):
		return coded(http.StatusServiceUnavailable,
			"the server cannot sign a plugin download URL now: try again later", errcode.SecretKeyNotConfigured)
	default:
		return coded(http.StatusInternalServerError, "internal error", errcode.ServerInternal)
	}
}

// registryCaller returns the caller of the registry service: the principal
// and the facts of the request for the audit entries.
func registryCaller(r *http.Request, p identity.Principal) *service.Caller {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	kind := string(p.Kind)

	switch p.Kind {
	case identity.KindPerson, identity.KindService, identity.KindWorkload, identity.KindAgent:
	default:
		kind = ""
	}

	by := audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "", IDPSubject: "", TokenID: "", Action: "", Object: "",
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: facts.SourceIP(),
		UserAgent: facts.UserAgent(), Channel: facts.Channel(),
		Kind: audit.KindToolOperation, Outcome: audit.OutcomeSuccess, RequestID: facts.RequestID(),
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: kind,
		JobID: p.JobID, Origin: nil,
	}

	return &service.Caller{Principal: p, By: by}
}
